package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/api"
	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// The API is described in api/openapi.yaml. The routes, the parsing of
// parameters and the request and response types are generated from it; this
// file is the behaviour behind them, as api.StrictServerInterface.

var _ api.StrictServerInterface = (*server)(nil)

// access is what a route asks of the caller.
type access int

const (
	open access = iota
	read
	admin
)

// route is how a generated route is served: who may call it, and whether
// it needs the normalised data.
type route struct {
	level access
	data  bool
}

// routes names every route of the description. A route the generated code
// registers that is not listed here stops the program at start: nothing
// is served without a decision about who may call it. A test holds this
// table against the description's own security declarations.
var routes = map[string]route{
	"GET /api/v1/overview":                       {read, true},
	"GET /api/v1/positions":                      {read, true},
	"GET /api/v1/cash":                           {read, true},
	"GET /api/v1/value-history":                  {read, true},
	"GET /api/v1/transactions":                   {read, true},
	"GET /api/v1/holdings":                       {read, true},
	"GET /api/v1/allocation":                     {read, true},
	"GET /api/v1/changes":                        {read, true},
	"GET /api/v1/movers":                         {read, true},
	"GET /api/v1/returns":                        {read, true},
	"GET /api/v1/connections":                    {read, false},
	"GET /api/v1/health":                         {read, false},
	"GET /api/v1/sinks":                          {read, false},
	"POST /api/v1/sync":                          {admin, false},
	"POST /api/v1/connections/{name}/statements": {admin, false},
	"GET /api/v1/raw":                            {admin, false},
	"GET /api/v1/raw/{id}":                       {admin, false},
}

// guarded registers the generated routes behind their access check, and
// leaves the data routes out when there is no data to serve.
type guarded struct {
	*http.ServeMux
	s *server
}

func (g guarded) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	rt, ok := routes[pattern]
	if !ok || rt.level == open {
		panic("server: the route " + pattern + " has no access level")
	}
	if rt.data && g.s.Data == nil {
		return
	}
	g.ServeMux.HandleFunc(pattern, g.s.auth(rt.level, plainQuery(handler)))
}

// plainQuery gives the generated code the query the way this API has
// always read it: a parameter without a value counts as not given, and of
// a parameter given twice the first counts. Left alone, the generated code
// refuses the second and reads an empty date as the year 1.
func plainQuery(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, changed := r.URL.Query(), false
		for name, values := range query {
			switch {
			case len(values) == 0 || values[0] == "":
				delete(query, name)
				changed = true
			case len(values) > 1:
				query[name] = values[:1]
				changed = true
			}
		}
		if changed {
			u := *r.URL
			u.RawQuery = query.Encode()
			r2 := *r
			r2.URL = &u
			r = &r2
		}
		next(w, r)
	}
}

// register adds the routes of the description to the mux.
func (s *server) register(mux *http.ServeMux) {
	strict := api.NewStrictHandlerWithOptions(s, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: s.badParameter, ResponseErrorHandlerFunc: s.failed})
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{BaseRouter: guarded{mux, s}, ErrorHandlerFunc: s.badParameter})
}

// ---- errors

// refusal is an answer other than success that is the caller's doing.
type refusal struct {
	status  int
	message string
}

func (e *refusal) Error() string { return e.message }

func refuse(status int, format string, args ...any) error {
	return &refusal{status, fmt.Sprintf(format, args...)}
}

func badRequest(format string, args ...any) error {
	return refuse(http.StatusBadRequest, format, args...)
}

// failure is an error of ours: it is logged with what was being done, and
// the caller is told nothing of it.
type failure struct {
	what string
	err  error
}

func (e *failure) Error() string { return e.what + ": " + e.err.Error() }
func (e *failure) Unwrap() error { return e.err }

func failing(what string, err error) error { return &failure{what, err} }

// failed answers for a handler that returned an error.
func (s *server) failed(w http.ResponseWriter, r *http.Request, err error) {
	var no *refusal
	if errors.As(err, &no) {
		writeJSON(w, no.status, api.Error{Error: no.message})
		return
	}
	what := "answering a request failed"
	var f *failure
	if errors.As(err, &f) {
		what, err = f.what, f.err
	}
	s.fail(w, r, what, err)
}

// badParameter answers for a parameter the generated code could not read.
func (s *server) badParameter(w http.ResponseWriter, _ *http.Request, err error) {
	name := ""
	var format *api.InvalidParamFormatError
	var many *api.TooManyValuesForParamError
	switch {
	case errors.As(err, &format):
		name = format.ParamName
	case errors.As(err, &many):
		name = many.ParamName
	}
	message := "a parameter is not valid"
	switch name {
	case "date", "from", "to":
		message = name + " must be a date like 2026-12-17"
	case "limit":
		message = "limit must be a positive number"
	case "days":
		message = "days must be 1, 7 or 30"
	case "id":
		message = "the id must be a number"
	case "":
	default:
		message = name + " is not valid"
	}
	writeJSON(w, http.StatusBadRequest, api.Error{Error: message})
}

// ---- data

// dataHeaders is what every data answer says about itself.
type dataHeaders struct {
	XStonksnitchBaseCurrency *string
	XStonksnitchRebuilding   *string
}

func (s *server) dataHeaders(ctx context.Context) dataHeaders {
	var h dataHeaders
	if base, err := s.Data.BaseCurrency(ctx); err == nil {
		h.XStonksnitchBaseCurrency = &base
	}
	if on, err := s.Data.Rebuilding(ctx); err == nil && on {
		yes := "true"
		h.XStonksnitchRebuilding = &yes
	}
	return h
}

// asCSV returns the rows as CSV when that is the format asked for, and nil
// for JSON. The columns are the rows' JSON fields in declaration order,
// which is the order the files of an export have always had.
func asCSV(format *api.Format, rows any) (io.Reader, error) {
	switch {
	case format == nil || *format == "" || *format == api.Json:
		return nil, nil
	case *format != api.Csv:
		return nil, badRequest("format must be json or csv")
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return nil, failing("encoding rows failed", err)
	}
	var decoded []map[string]any
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		return nil, failing("encoding rows failed", err)
	}
	header := columns(reflect.TypeOf(rows).Elem())
	var buf bytes.Buffer
	out := csv.NewWriter(&buf)
	_ = out.Write(header)
	for _, row := range decoded {
		record := make([]string, len(header))
		for i, name := range header {
			switch v := row[name].(type) {
			case nil:
			case string:
				record[i] = csvCell(v)
			case json.Number:
				record[i] = v.String()
			case bool:
				record[i] = strconv.FormatBool(v)
			default:
				record[i] = fmt.Sprint(v)
			}
		}
		_ = out.Write(record)
	}
	out.Flush()
	return &buf, nil
}

// columns lists a row type's JSON field names in declaration order.
func columns(t reflect.Type) []string {
	names := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return names
}

// each turns stored rows into the rows of the description; never nil, so
// that no rows is an empty list.
func each[In, Out any](rows []In, convert func(In) Out) []Out {
	out := make([]Out, 0, len(rows))
	for _, r := range rows {
		out = append(out, convert(r))
	}
	return out
}

func dayOf(d *api.Date) *time.Time {
	if d == nil || d.IsZero() {
		return nil
	}
	return &d.Time
}

func (s *server) GetOverview(ctx context.Context, req api.GetOverviewRequestObject) (api.GetOverviewResponseObject, error) {
	rows, err := s.Data.Overview(ctx, dayOf(req.Params.Date))
	if err != nil {
		return nil, failing("reading the overview failed", err)
	}
	h := api.GetOverview200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetOverview200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetOverview200JSONResponse{Headers: h, Body: each(rows, func(r store.OverviewRow) api.OverviewRow {
		return api.OverviewRow{Connection: r.Connection, Account: r.Account, AsOf: r.Day, Positions: r.Positions,
			PositionsBase: r.PositionsBase, CashBase: r.CashBase, TotalBase: r.TotalBase, Unpriced: r.Unpriced,
			BrokerCurrency: r.Currency, BrokerTotal: r.BrokerTotal, BrokerTotalBase: r.BrokerTotalBase, BaseCurrency: r.BaseCurrency,
			ComputedTotal: r.ComputedTotal, Difference: r.Difference, DifferenceRatio: r.DifferenceRatio}
	})}, nil
}

func (s *server) GetPositions(ctx context.Context, req api.GetPositionsRequestObject) (api.GetPositionsResponseObject, error) {
	rows, err := s.Data.Positions(ctx, dayOf(req.Params.Date))
	if err != nil {
		return nil, failing("reading positions failed", err)
	}
	h := api.GetPositions200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetPositions200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetPositions200JSONResponse{Headers: h, Body: each(rows, func(r store.PositionRow) api.PositionRow {
		return api.PositionRow{Connection: r.Connection, Account: r.Account, AsOf: r.Day, Symbol: r.Symbol, Isin: r.ISIN, Name: r.Name,
			AssetClass: r.AssetClass, Side: r.Side, Leverage: r.Leverage, CopiedFrom: r.CopiedFrom, Quantity: r.Quantity, Price: r.Price, PriceCurrency: r.PriceCurrency,
			Currency: r.Currency, Equity: r.Equity, Exposure: r.Exposure, Cost: r.Cost, UnrealisedPnl: r.UnrealisedPnL,
			EquityBase: r.EquityBase, ExposureBase: r.ExposureBase}
	})}, nil
}

func (s *server) GetCash(ctx context.Context, req api.GetCashRequestObject) (api.GetCashResponseObject, error) {
	by := ""
	if req.Params.By != nil {
		by = *req.Params.By
	}
	if by != "" && by != "currency" {
		return nil, badRequest("by must be currency")
	}
	rows, err := s.Data.Cash(ctx, dayOf(req.Params.Date))
	if err != nil {
		return nil, failing("reading cash failed", err)
	}
	h := api.GetCash200ResponseHeaders(s.dataHeaders(ctx))
	var body api.GetCash200JSONResponseBody
	if by == "" {
		if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
			return api.GetCash200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
		}
		err = body.FromGetCash200JSONResponseBody0(each(rows, func(r store.CashRow) api.CashRow {
			return api.CashRow{Connection: r.Connection, Account: r.Account, AsOf: r.Day, Currency: r.Currency, Bucket: r.Bucket,
				CopiedFrom: r.CopiedFrom, Amount: r.Amount, AmountBase: r.AmountBase}
		}))
	} else {
		groups := each(cashByCurrency(rows), func(g *cashGroup) currencyCash { return g.currencyCash })
		if file, err := asCSV(req.Params.Format, groups); err != nil || file != nil {
			return api.GetCash200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
		}
		err = body.FromGetCash200JSONResponseBody1(each(groups, func(g currencyCash) api.CurrencyCash {
			return api.CurrencyCash{Currency: g.Currency, Amount: g.Amount, AmountBase: g.AmountBase, Brokers: g.Brokers}
		}))
	}
	if err != nil {
		return nil, failing("encoding rows failed", err)
	}
	return api.GetCash200JSONResponse{Headers: h, Body: body}, nil
}

func (s *server) GetValueHistory(ctx context.Context, req api.GetValueHistoryRequestObject) (api.GetValueHistoryResponseObject, error) {
	end := s.Now().UTC()
	if to := dayOf(req.Params.To); to != nil {
		end = *to
	}
	start := end.AddDate(0, 0, -defaultHistoryDays)
	if from := dayOf(req.Params.From); from != nil {
		start = *from
	}
	rows, err := s.Data.ValueHistory(ctx, start, end)
	if err != nil {
		return nil, failing("reading the value history failed", err)
	}
	h := api.GetValueHistory200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetValueHistory200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetValueHistory200JSONResponse{Headers: h, Body: each(rows, func(r store.ValueRow) api.ValueRow {
		return api.ValueRow{Date: r.Day, Connection: r.Connection, Account: r.Account, TotalBase: r.TotalBase, Source: r.Source}
	})}, nil
}

func (s *server) GetTransactions(ctx context.Context, req api.GetTransactionsRequestObject) (api.GetTransactionsResponseObject, error) {
	f := store.TransactionFilter{Limit: maxTransactions}
	if req.Params.Connection != nil {
		f.Connection = *req.Params.Connection
	}
	if from := dayOf(req.Params.From); from != nil {
		f.From = *from
	}
	if to := dayOf(req.Params.To); to != nil {
		f.To = to.AddDate(0, 0, 1) // the whole last day
	}
	if req.Params.Limit != nil {
		if *req.Params.Limit < 1 {
			return nil, badRequest("limit must be a positive number")
		}
		f.Limit = min(*req.Params.Limit, maxTransactions)
	}
	rows, more, err := s.Data.Transactions(ctx, f)
	if err != nil {
		return nil, failing("reading transactions failed", err)
	}
	d := s.dataHeaders(ctx)
	h := api.GetTransactions200ResponseHeaders{XStonksnitchBaseCurrency: d.XStonksnitchBaseCurrency, XStonksnitchRebuilding: d.XStonksnitchRebuilding}
	if more {
		yes := "true"
		h.XStonksnitchMore = &yes
	}
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetTransactions200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetTransactions200JSONResponse{Headers: h, Body: each(rows, func(r store.TransactionRow) api.TransactionRow {
		return api.TransactionRow{Time: r.Time, Connection: r.Connection, Account: r.Account, Id: r.ExternalID, Type: r.Type,
			BrokerType: r.BrokerType, AssetClass: r.AssetClass, Symbol: r.Symbol, Isin: r.ISIN, Name: r.Name, Quantity: r.Quantity,
			Price: r.Price, PriceCurrency: r.PriceCurrency, Currency: r.Currency, Amount: r.Amount, AmountBase: r.AmountBase, Fee: r.Fee, FeeCurrency: r.FeeCurrency,
			Copied: r.Copied}
	})}, nil
}

func (s *server) GetHoldings(ctx context.Context, req api.GetHoldingsRequestObject) (api.GetHoldingsResponseObject, error) {
	rows, err := s.Data.Holdings(ctx)
	if err != nil {
		return nil, failing("reading holdings failed", err)
	}
	h := api.GetHoldings200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetHoldings200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetHoldings200JSONResponse{Headers: h, Body: each(rows, func(r store.HoldingRow) api.HoldingRow {
		return api.HoldingRow{Symbol: r.Symbol, Name: r.Name, Isin: r.ISIN, Market: r.Market, AssetClass: r.AssetClass, Form: r.Form,
			MatchedBy: r.MatchedBy, Brokers: r.Brokers, Positions: r.Positions, Quantity: r.Quantity, EquityBase: r.EquityBase,
			ExposureBase: r.ExposureBase, UnrealisedPnlBase: r.PnLBase, Share: r.Share}
	})}, nil
}

func (s *server) GetAllocation(ctx context.Context, req api.GetAllocationRequestObject) (api.GetAllocationResponseObject, error) {
	by := "asset_class"
	if req.Params.By != nil && *req.Params.By != "" {
		by = *req.Params.By
	}
	if by != "asset_class" && by != "broker" && by != "currency" {
		return nil, badRequest("by must be asset_class, broker or currency")
	}
	rows, err := s.Data.Allocation(ctx, by)
	if err != nil {
		return nil, failing("reading the allocation failed", err)
	}
	h := api.GetAllocation200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetAllocation200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetAllocation200JSONResponse{Headers: h, Body: each(rows, func(r store.AllocationRow) api.AllocationRow {
		return api.AllocationRow{Bucket: r.Bucket, ValueBase: r.ValueBase, Share: r.Share}
	})}, nil
}

func (s *server) GetChanges(ctx context.Context, req api.GetChangesRequestObject) (api.GetChangesResponseObject, error) {
	rows, err := s.Data.Changes(ctx)
	if err != nil {
		return nil, failing("reading changes failed", err)
	}
	h := api.GetChanges200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetChanges200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetChanges200JSONResponse{Headers: h, Body: each(rows, func(r store.ChangeRow) api.ChangeRow {
		return api.ChangeRow{Connection: r.Connection, Account: r.Account, AsOf: r.Day, TotalBase: r.TotalBase,
			Change1d: r.Change1D, Pct1d: r.Pct1D, Change7d: r.Change7D, Pct7d: r.Pct7D, Change30d: r.Change30D, Pct30d: r.Pct30D}
	})}, nil
}

func (s *server) GetMovers(ctx context.Context, req api.GetMoversRequestObject) (api.GetMoversResponseObject, error) {
	days := 1
	if req.Params.Days != nil {
		days = *req.Params.Days
	}
	if days != 1 && days != 7 && days != 30 {
		return nil, badRequest("days must be 1, 7 or 30")
	}
	rows, err := s.Data.Movers(ctx, days)
	if err != nil {
		return nil, failing("reading movers failed", err)
	}
	h := api.GetMovers200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetMovers200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetMovers200JSONResponse{Headers: h, Body: each(rows, func(r store.MoverRow) api.MoverRow {
		return api.MoverRow{Symbol: r.Symbol, Name: r.Name, Isin: r.ISIN, Market: r.Market, Form: r.Form, Brokers: r.Brokers,
			Positions: r.Positions, Compared: r.Compared, EquityBase: r.EquityBase, PriceChange: r.PriceChange,
			ValueChangeBase: r.ValueChangeBase}
	})}, nil
}

func (s *server) GetReturns(ctx context.Context, req api.GetReturnsRequestObject) (api.GetReturnsResponseObject, error) {
	rows, err := s.Data.Returns(ctx)
	if err != nil {
		return nil, failing("reading returns failed", err)
	}
	h := api.GetReturns200ResponseHeaders(s.dataHeaders(ctx))
	if file, err := asCSV(req.Params.Format, rows); err != nil || file != nil {
		return api.GetReturns200TextcsvCharsetUtf8Response{Body: file, Headers: h}, err
	}
	return api.GetReturns200JSONResponse{Headers: h, Body: each(rows, func(r store.ReturnRow) api.ReturnRow {
		return api.ReturnRow{Connection: r.Connection, Account: r.Account, Since: r.Since, AsOf: r.AsOf,
			InvestedBase: r.InvestedBase, WithdrawnBase: r.WithdrawnBase, ValueBase: r.ValueBase, GainBase: r.GainBase,
			AnnualReturn: r.AnnualReturn, Note: r.Note}
	})}, nil
}

// ---- service

// stamp writes a time for the API, or nothing when there is none.
func stamp(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func day(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(time.DateOnly)
	return &s
}

// unlessEmpty leaves a text out of an answer when there is none.
func unlessEmpty(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func (s *server) GetConnections(ctx context.Context, _ api.GetConnectionsRequestObject) (api.GetConnectionsResponseObject, error) {
	statuses, err := s.Engine.Statuses(ctx)
	if err != nil {
		return nil, failing("reading the connections failed", err)
	}
	return api.GetConnections200JSONResponse(each(statuses, func(st engine.Status) api.Connection {
		c := api.Connection{
			Name: st.Name, Kind: st.Kind, KindName: st.KindName, State: describe(st).State, Problem: unlessEmpty(st.Problem),
			Running: st.Running, ErrorClass: unlessEmpty(st.ErrorClass), ConsecutiveFailures: st.ConsecutiveFailures,
			LastSuccess: stamp(st.LastOK), NextDue: stamp(st.NextDue), RawDocuments: st.RawCount, KeyExpiresOn: day(st.KeyExpiresOn),
		}
		if st.LastRun != nil {
			c.LastRun = stamp(&st.LastRun.StartedAt)
			if st.ErrorClass != "" {
				c.Error = unlessEmpty(describe(st).Detail)
			}
		}
		return c
	})), nil
}

// GetSinks lists the sinks and how their runs are going.
func (s *server) GetSinks(context.Context, api.GetSinksRequestObject) (api.GetSinksResponseObject, error) {
	return api.GetSinks200JSONResponse(each(s.sinkStatuses(), func(st sink.Status) api.Sink {
		out := api.Sink{Name: st.Name, Kind: st.Kind, State: describeSink(st).State, Problem: unlessEmpty(st.Problem),
			Error: unlessEmpty(st.Error), Note: unlessEmpty(st.Note), Written: st.Written, Unchanged: st.Unchanged}
		if !st.LastRun.IsZero() {
			out.LastRun = stamp(&st.LastRun)
		}
		if !st.LastSuccess.IsZero() {
			out.LastSuccess = stamp(&st.LastSuccess)
		}
		return out
	})), nil
}

// GetHealth says in one answer whether anything needs the owner.
func (s *server) GetHealth(ctx context.Context, _ api.GetHealthRequestObject) (api.GetHealthResponseObject, error) {
	statuses, err := s.Engine.Statuses(ctx)
	if err != nil {
		return nil, failing("reading the connections failed", err)
	}
	now := s.Now().UTC()
	problems := []api.HealthProblem{}
	add := func(connection, class, message string) {
		problems = append(problems, api.HealthProblem{Connection: connection, Class: class, Message: message})
	}
	for _, st := range statuses {
		switch {
		case st.Problem != "":
			add(st.Name, "not_configured", st.Problem)
		case st.ErrorClass != "":
			add(st.Name, st.ErrorClass, describe(st).Detail)
		}
		if st.KeyExpiresOn != nil {
			if days := keyDays(*st.KeyExpiresOn, now); days < keyWarningDays {
				msg := fmt.Sprintf("the key expires on %s", st.KeyExpiresOn.Format(time.DateOnly))
				if days < 0 {
					msg = fmt.Sprintf("the key expired on %s", st.KeyExpiresOn.Format(time.DateOnly))
				}
				add(st.Name, "key_expiring", msg)
			}
		}
	}
	for _, st := range s.sinkStatuses() {
		name := st.Name
		switch {
		case st.Problem != "":
			problems = append(problems, api.HealthProblem{Sink: &name, Class: "not_configured", Message: st.Problem})
		case !st.LastRun.IsZero() && !st.OK:
			problems = append(problems, api.HealthProblem{Sink: &name, Class: "sink_failing", Message: st.Error})
		}
	}
	if s.Data != nil {
		if rated, err := s.Data.BaseCurrencyHasRates(ctx); err == nil && !rated {
			base, _ := s.Data.BaseCurrency(ctx)
			add("", "base_currency",
				fmt.Sprintf("the ECB publishes no rate for the base currency %s: amounts in other currencies have no value", base))
		}
	}
	status := api.Ok
	if len(problems) > 0 {
		status = api.Degraded
	}
	return api.GetHealth200JSONResponse{Status: status, Problems: problems}, nil
}

// ---- admin

// StartSync starts a sync of one connection, or of every usable one.
func (s *server) StartSync(ctx context.Context, req api.StartSyncRequestObject) (api.StartSyncResponseObject, error) {
	statuses, err := s.Engine.Statuses(ctx)
	if err != nil {
		return nil, failing("reading the connections failed", err)
	}
	want := ""
	if req.Params.Connection != nil {
		want = *req.Params.Connection
	}
	names := []string{}
	found := false
	for _, st := range statuses {
		if want != "" && st.Name != want {
			continue
		}
		found = true
		switch {
		case st.Problem != "":
			if want != "" {
				return nil, refuse(http.StatusConflict, "the connection cannot be used: %s", st.Problem)
			}
		case st.Running:
			if want != "" {
				return nil, refuse(http.StatusConflict, "a sync of this connection is already running")
			}
		default:
			names = append(names, st.Name)
		}
	}
	if want != "" && !found {
		return nil, refuse(http.StatusNotFound, "unknown connection")
	}
	log := logging.From(ctx)
	for _, name := range names {
		log.Info("sync requested through the API", "connection", name)
		s.Engine.SyncInBackground(s.Background, name)
	}
	return api.StartSync202JSONResponse{Started: names}, nil
}

func (s *server) ListRaw(ctx context.Context, req api.ListRawRequestObject) (api.ListRawResponseObject, error) {
	limit := defaultRawList
	if req.Params.Limit != nil {
		if *req.Params.Limit < 1 {
			return nil, badRequest("limit must be a positive number")
		}
		limit = min(*req.Params.Limit, maxRawList)
	}
	connection, endpoint := "", ""
	if req.Params.Connection != nil {
		connection = *req.Params.Connection
	}
	if req.Params.Endpoint != nil {
		endpoint = *req.Params.Endpoint
	}
	docs, err := s.Raw.ListRaw(ctx, connection, endpoint, limit)
	if err != nil {
		return nil, failing("listing raw documents failed", err)
	}
	return api.ListRaw200JSONResponse(each(docs, func(d store.RawDocument) api.RawDocument {
		out := api.RawDocument{
			Id: d.ID, Connection: d.Connection, Endpoint: d.Endpoint, AccountId: unlessEmpty(d.AccountID), ContentType: d.ContentType,
			PeriodStart: day(d.PeriodStart), PeriodEnd: day(d.PeriodEnd), Sha256: hex.EncodeToString(d.SHA256),
			FetchedAt: d.FetchedAt.UTC().Format(time.RFC3339),
		}
		if len(d.Meta) > 0 {
			out.Meta = &d.Meta
		}
		return out
	})), nil
}

func (s *server) GetRaw(ctx context.Context, req api.GetRawRequestObject) (api.GetRawResponseObject, error) {
	doc, err := s.Raw.GetRaw(ctx, req.Id)
	if err != nil {
		return nil, failing("reading a raw document failed", err)
	}
	if doc == nil {
		return nil, refuse(http.StatusNotFound, "no such document")
	}
	// Stored bytes come from outside: a browser must not interpret them.
	nosniff, policy, attachment := "nosniff", "default-src 'none'; sandbox", "attachment"
	return api.GetRaw200AsteriskResponse{
		Body: bytes.NewReader(doc.Content), ContentType: doc.ContentType, ContentLength: int64(len(doc.Content)),
		Headers: api.GetRaw200ResponseHeaders{XContentTypeOptions: &nosniff, ContentSecurityPolicy: &policy, ContentDisposition: &attachment},
	}, nil
}

// maxUpload is the largest file an upload may be.
const maxUpload = 32 << 20

// UploadStatement takes a file downloaded from a broker (an account
// statement) as the body of the request and stores it for the connection.
func (s *server) UploadStatement(ctx context.Context, req api.UploadStatementRequestObject) (api.UploadStatementResponseObject, error) {
	content, err := io.ReadAll(http.MaxBytesReader(nil, io.NopCloser(req.Body), maxUpload))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, refuse(http.StatusRequestEntityTooLarge, "the file is larger than %d MiB", maxUpload>>20)
		}
		return nil, badRequest("the upload could not be read")
	}
	if len(content) == 0 {
		return nil, badRequest("send the file as the body of the request")
	}
	// The name is kept for the owner's own reference only.
	filename := ""
	if req.Params.Filename != nil {
		filename = path.Base(strings.ReplaceAll(*req.Params.Filename, "\\", "/"))
	}
	if filename == "." || filename == "/" {
		filename = ""
	}
	if len(filename) > 200 {
		filename = filename[:200]
	}
	id, isNew, err := s.Engine.Import(ctx, req.Name, filename, content)
	switch {
	case errors.Is(err, engine.ErrUnknownConnection):
		return nil, refuse(http.StatusNotFound, "unknown connection")
	case errors.Is(err, engine.ErrNoImport):
		return nil, badRequest("%s", err)
	case err != nil && source.ClassOf(err) == source.ClassBadResponse:
		return nil, badRequest("%s", err)
	case err != nil:
		return nil, failing("storing the file failed", err)
	}
	// It is read in the background; the page and /api/v1/connections say
	// when a document could not be read.
	stored := api.Stored{Id: id, New: isNew, Connection: req.Name}
	if isNew {
		return api.UploadStatement201JSONResponse(stored), nil
	}
	return api.UploadStatement200JSONResponse(stored), nil
}
