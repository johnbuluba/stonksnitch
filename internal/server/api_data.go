package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// Data is what the server reads of the normalised data.
type Data interface {
	Overview(ctx context.Context, asOf *time.Time) ([]store.OverviewRow, error)
	Positions(ctx context.Context, asOf *time.Time) ([]store.PositionRow, error)
	Cash(ctx context.Context, asOf *time.Time) ([]store.CashRow, error)
	ValueHistory(ctx context.Context, from, to time.Time) ([]store.ValueRow, error)
	Transactions(ctx context.Context, f store.TransactionFilter) ([]store.TransactionRow, error)
	NormaliseStats(ctx context.Context) (map[string]store.NormaliseStat, error)
	Rebuilding(ctx context.Context) (bool, error)
	Holdings(ctx context.Context) ([]store.HoldingRow, error)
	Allocation(ctx context.Context, by string) ([]store.AllocationRow, error)
	Changes(ctx context.Context) ([]store.ChangeRow, error)
	BaseCurrency(ctx context.Context) (string, error)
	BaseCurrencyHasRates(ctx context.Context) (bool, error)
	Movers(ctx context.Context, days int) ([]store.MoverRow, error)
}

// rebuildingHeader is set on data answers given while the derived data is
// being made again and is therefore incomplete.
const rebuildingHeader = "X-Stonksnitch-Rebuilding"

// baseHeader names the currency the "_base" figures of an answer are in.
const baseHeader = "X-Stonksnitch-Base-Currency"

const (
	// sessionCookie holds the token of a browser that logged in.
	sessionCookie = "stonksnitch_session"
	// defaultHistoryDays is the value-history range when none is asked for.
	defaultHistoryDays = 365
	maxTransactions    = 10000
)

func badRequest(w http.ResponseWriter, format string, args ...any) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf(format, args...)})
}

// dayParam reads an optional YYYY-MM-DD query parameter.
func dayParam(r *http.Request, name string) (*time.Time, error) {
	text := r.URL.Query().Get(name)
	if text == "" {
		return nil, nil
	}
	t, err := time.Parse(time.DateOnly, text)
	if err != nil {
		return nil, fmt.Errorf("%s must be a date like 2026-12-17", name)
	}
	return &t, nil
}

// writeRows answers with rows as JSON, or as CSV when asked. The CSV is
// made from the JSON, so the two cannot disagree: one column per JSON
// field, in the order of the row type, with empty cells for null.
func (s *server) writeRows(w http.ResponseWriter, r *http.Request, rows any) {
	if on, err := s.Data.Rebuilding(r.Context()); err == nil && on {
		w.Header().Set(rebuildingHeader, "true")
	}
	if base, err := s.Data.BaseCurrency(r.Context()); err == nil {
		w.Header().Set(baseHeader, base)
	}
	format := r.URL.Query().Get("format")
	if format == "" || format == "json" {
		writeJSON(w, http.StatusOK, rows)
		return
	}
	if format != "csv" {
		badRequest(w, "format must be json or csv")
		return
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		s.fail(w, r, "encoding rows failed", err)
		return
	}
	var decoded []map[string]any
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		s.fail(w, r, "encoding rows failed", err)
		return
	}
	header := columns(reflect.TypeOf(rows).Elem())
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	out := csv.NewWriter(w)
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

func (s *server) overview(w http.ResponseWriter, r *http.Request) {
	asOf, err := dayParam(r, "date")
	if err != nil {
		badRequest(w, "%s", err)
		return
	}
	rows, err := s.Data.Overview(r.Context(), asOf)
	if err != nil {
		s.fail(w, r, "reading the overview failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) positions(w http.ResponseWriter, r *http.Request) {
	asOf, err := dayParam(r, "date")
	if err != nil {
		badRequest(w, "%s", err)
		return
	}
	rows, err := s.Data.Positions(r.Context(), asOf)
	if err != nil {
		s.fail(w, r, "reading positions failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) cash(w http.ResponseWriter, r *http.Request) {
	asOf, err := dayParam(r, "date")
	if err != nil {
		badRequest(w, "%s", err)
		return
	}
	by := r.URL.Query().Get("by")
	if by != "" && by != "currency" {
		badRequest(w, "by must be currency")
		return
	}
	rows, err := s.Data.Cash(r.Context(), asOf)
	if err != nil {
		s.fail(w, r, "reading cash failed", err)
		return
	}
	if by == "" {
		s.writeRows(w, r, rows)
		return
	}
	out := []currencyCash{}
	for _, g := range cashByCurrency(rows) {
		out = append(out, g.currencyCash)
	}
	s.writeRows(w, r, out)
}

// currencyCash is all the cash held in one currency, in that currency.
type currencyCash struct {
	Currency   string  `json:"currency"`
	Amount     string  `json:"amount"`
	AmountBase *string `json:"amount_base"`
	Brokers    string  `json:"brokers"`
}

// cashGroup is a currency's cash with where it is.
type cashGroup struct {
	currencyCash
	total, base decimal.Decimal
	priced      bool
	names       []string                   // the brokers, sorted
	at          map[string]decimal.Decimal // by broker
	copied      decimal.Decimal            // the part inside copied portfolios
}

// cashByCurrency adds the cash balances up by currency, each in its own
// currency: the largest in the base currency first, what has no value in it last.
func cashByCurrency(rows []store.CashRow) []*cashGroup {
	groups := map[string]*cashGroup{}
	var out []*cashGroup
	for _, r := range rows {
		amount, err := decimal.NewFromString(r.Amount)
		if err != nil {
			continue
		}
		g := groups[r.Currency]
		if g == nil {
			g = &cashGroup{currencyCash: currencyCash{Currency: r.Currency}, priced: true, at: map[string]decimal.Decimal{}}
			groups[r.Currency] = g
			out = append(out, g)
		}
		g.total = g.total.Add(amount)
		if _, seen := g.at[r.Connection]; !seen {
			g.names = append(g.names, r.Connection)
		}
		g.at[r.Connection] = g.at[r.Connection].Add(amount)
		if r.CopiedFrom != "" {
			g.copied = g.copied.Add(amount)
		}
		if value, err := decimal.NewFromString(deref(r.AmountBase)); r.AmountBase != nil && err == nil {
			g.base = g.base.Add(value)
		} else {
			g.priced = false
		}
	}
	for _, g := range out {
		sort.Strings(g.names)
		g.Amount, g.Brokers = g.total.String(), strings.Join(g.names, ", ")
		if g.priced {
			text := g.base.StringFixed(2)
			g.AmountBase = &text
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.priced != b.priced {
			return a.priced
		}
		if !a.base.Equal(b.base) {
			return a.base.GreaterThan(b.base)
		}
		return a.Currency < b.Currency
	})
	return out
}

func deref(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

func (s *server) valueHistory(w http.ResponseWriter, r *http.Request) {
	from, err := dayParam(r, "from")
	if err != nil {
		badRequest(w, "%s", err)
		return
	}
	to, err := dayParam(r, "to")
	if err != nil {
		badRequest(w, "%s", err)
		return
	}
	end := s.Now().UTC()
	if to != nil {
		end = *to
	}
	start := end.AddDate(0, 0, -defaultHistoryDays)
	if from != nil {
		start = *from
	}
	rows, err := s.Data.ValueHistory(r.Context(), start, end)
	if err != nil {
		s.fail(w, r, "reading the value history failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) transactions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.TransactionFilter{Connection: q.Get("connection"), Limit: maxTransactions}
	if from, err := dayParam(r, "from"); err != nil {
		badRequest(w, "%s", err)
		return
	} else if from != nil {
		f.From = *from
	}
	if to, err := dayParam(r, "to"); err != nil {
		badRequest(w, "%s", err)
		return
	} else if to != nil {
		f.To = to.AddDate(0, 0, 1) // the whole last day
	}
	if text := q.Get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			badRequest(w, "limit must be a positive number")
			return
		}
		f.Limit = min(n, maxTransactions)
	}
	rows, err := s.Data.Transactions(r.Context(), f)
	if err != nil {
		s.fail(w, r, "reading transactions failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) holdings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Data.Holdings(r.Context())
	if err != nil {
		s.fail(w, r, "reading holdings failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) allocation(w http.ResponseWriter, r *http.Request) {
	by := r.URL.Query().Get("by")
	if by == "" {
		by = "asset_class"
	}
	if by != "asset_class" && by != "broker" && by != "currency" {
		badRequest(w, "by must be asset_class, broker or currency")
		return
	}
	rows, err := s.Data.Allocation(r.Context(), by)
	if err != nil {
		s.fail(w, r, "reading the allocation failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) movers(w http.ResponseWriter, r *http.Request) {
	days := 1
	if text := r.URL.Query().Get("days"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || (n != 1 && n != 7 && n != 30) {
			badRequest(w, "days must be 1, 7 or 30")
			return
		}
		days = n
	}
	rows, err := s.Data.Movers(r.Context(), days)
	if err != nil {
		s.fail(w, r, "reading movers failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

func (s *server) changes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Data.Changes(r.Context())
	if err != nil {
		s.fail(w, r, "reading changes failed", err)
		return
	}
	s.writeRows(w, r, rows)
}

// ---- page login

// loggedIn reports whether the browser carries a valid session.
func (s *server) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	// The cookie holds a value derived from the read token, never the
	// token: a cookie that leaks gives no access to the API.
	return s.ReadToken != "" && matches(c.Value, sessionValue(s.ReadToken))
}

// sessionValue is what the page's cookie holds for a token.
func sessionValue(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("stonksnitch page session v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// loginFailDelay slows down guessing; tests set it to zero.
var loginFailDelay = time.Second

var plainNumber = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

// csvCell keeps a spreadsheet from reading broker-supplied text as a
// formula: text that starts like one gets a leading apostrophe. Numbers,
// negative ones included, are left as they are.
func csvCell(text string) string {
	if text == "" || !strings.ContainsRune("=+-@", rune(text[0])) || plainNumber.MatchString(text) {
		return text
	}
	return "'" + text
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	token := strings.TrimSpace(r.PostFormValue("token"))
	// The read token only: the admin token has no business sitting in a
	// browser for weeks.
	if !matches(token, s.ReadToken) {
		logging.From(r.Context()).Warn("page login refused")
		select {
		case <-time.After(loginFailDelay):
		case <-r.Context().Done():
		}
		http.Redirect(w, r, "/?login=failed", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: sessionValue(token), Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", MaxAge: 30 * 24 * 3600,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// pageOverview is the money part of the status page.
type pageOverview struct {
	Rows  []pageAccount
	Total string
	// Base is the code of the currency the figures are in.
	Base string
	// Unpriced is set when some holdings are missing from the base
	// figures because their currency has no ECB rate.
	Unpriced int
	// Rebuilding is set while the figures are being made again.
	Rebuilding bool
	// Changes is how the total moved; Holdings the largest holdings, with
	// MoreHoldings counting the rest; the two allocations split everything.
	Changes      []pageChange
	Movers       []pageMover
	Holdings     []pageHolding
	MoreHoldings int
	ByClass      []pageSlice
	ByBroker     []pageSlice
	// Cash is the cash in each currency, in that currency.
	Cash []pageCash
}

// pageCash is one currency's cash: how much, what it is in the base currency, and at
// which brokers.
type pageCash struct{ Currency, Amount, Base, Where string }

// plain writes an amount of any currency with two decimals.
func plain(d decimal.Decimal) string {
	return strings.Replace(money(d.StringFixed(2)), "-", "−", 1)
}

type pageChange struct{ Label, Amount, Pct, Tone string }

type pageMover struct{ Symbol, Name, Brokers, Amount, Pct, Tone string }

// topMovers is how many gains and how many losses the page lists.
const topMovers = 3

type pageHolding struct {
	Symbol, Name, Class, Brokers, Value, Share string
	// Note warns that the brokers' descriptions were tied by a guess.
	Note  string
	Width int
}

type pageSlice struct {
	Name, Value, Share string
	Width              int
}

// topHoldings is how many holdings the page lists.
const topHoldings = 20

// percent writes a 0-to-1 share as a percentage and a bar width.
func percent(share *string) (string, int) {
	if share == nil {
		return "—", 0
	}
	d, err := decimal.NewFromString(*share)
	if err != nil {
		return "—", 0
	}
	pct := d.Mul(decimal.NewFromInt(100))
	// The width is in hundredths of a percent until scaled.
	return pct.StringFixed(1) + " %", int(d.Mul(decimal.NewFromInt(10000)).IntPart())
}

// scaled turns a share into a bar width in percent of the largest share.
func scaled(share, largest int) int {
	if largest <= 0 || share <= 0 {
		return 0
	}
	return max(1, min(100, (share*100+largest/2)/largest))
}

// signed writes an amount with its sign and says whether it is a gain.
func signed(d decimal.Decimal, suffix string, places int32) (string, string) {
	text := money(d.Abs().StringFixed(places)) + suffix
	switch {
	case d.IsPositive():
		return "+" + text, "ok"
	case d.IsNegative():
		return "−" + text, "bad"
	}
	return text, "idle"
}

// insights fills the parts of the overview beyond the account table. A part
// that cannot be read is left out; the table above it stands on its own.
func (s *server) insights(ctx context.Context, out *pageOverview) {
	log := logging.From(ctx)
	if rows, err := s.Data.Changes(ctx); err != nil {
		log.Error("status page: reading changes failed", "err", err)
	} else {
		for _, span := range []struct {
			label  string
			change func(store.ChangeRow) *string
		}{
			{"1 day", func(r store.ChangeRow) *string { return r.Change1D }},
			{"7 days", func(r store.ChangeRow) *string { return r.Change7D }},
			{"30 days", func(r store.ChangeRow) *string { return r.Change30D }},
		} {
			// Over the accounts that have a figure to compare with.
			sum, before, known := decimal.Zero, decimal.Zero, 0
			for _, r := range rows {
				c, total := span.change(r), r.TotalBase
				if c == nil || total == nil {
					continue
				}
				change, err1 := decimal.NewFromString(*c)
				now, err2 := decimal.NewFromString(*total)
				if err1 != nil || err2 != nil {
					continue
				}
				sum, before, known = sum.Add(change), before.Add(now.Sub(change)), known+1
			}
			if known == 0 {
				continue
			}
			amount, tone := signed(sum, "", 2)
			pc := pageChange{Label: span.label, Amount: amount, Tone: tone}
			if !before.IsZero() {
				pc.Pct, _ = signed(sum.Div(before).Mul(decimal.NewFromInt(100)), " %", 2)
			}
			if known < len(rows) {
				pc.Label += fmt.Sprintf(" (%d of %d accounts)", known, len(rows))
			}
			out.Changes = append(out.Changes, pc)
		}
	}
	if rows, err := s.Data.Movers(ctx, 1); err != nil {
		log.Error("status page: reading movers failed", "err", err)
	} else {
		// The rows come largest gain first: the gains from the top, the
		// losses from the bottom.
		mover := func(r store.MoverRow, sign int) (pageMover, bool) {
			if r.ValueChangeBase == nil {
				return pageMover{}, false
			}
			moved, err := decimal.NewFromString(*r.ValueChangeBase)
			if err != nil || moved.Sign() != sign {
				return pageMover{}, false
			}
			m := pageMover{Symbol: r.Symbol, Name: r.Name, Brokers: r.Brokers}
			m.Amount, m.Tone = signed(moved, "", 2)
			if r.PriceChange != nil {
				if pct, err := decimal.NewFromString(*r.PriceChange); err == nil {
					m.Pct, _ = signed(pct.Mul(decimal.NewFromInt(100)), " %", 2)
				}
			}
			return m, true
		}
		for i := 0; i < len(rows) && i < topMovers; i++ {
			if m, ok := mover(rows[i], 1); ok {
				out.Movers = append(out.Movers, m)
			}
		}
		var losses []pageMover
		for i := len(rows) - 1; i >= 0 && len(rows)-1-i < topMovers; i-- {
			if m, ok := mover(rows[i], -1); ok {
				losses = append(losses, m)
			}
		}
		slices.Reverse(losses)
		out.Movers = append(out.Movers, losses...)
	}
	if rows, err := s.Data.Holdings(ctx); err != nil {
		log.Error("status page: reading holdings failed", "err", err)
	} else {
		for i, h := range rows {
			if i == topHoldings {
				out.MoreHoldings = len(rows) - topHoldings
				break
			}
			share, width := percent(h.Share)
			row := pageHolding{Symbol: h.Symbol, Name: h.Name, Class: strings.ToLower(h.AssetClass),
				Brokers: h.Brokers, Value: figure(h.EquityBase), Share: share, Width: width}
			if h.MatchedBy == "ticker" {
				row.Note = "matched by ticker only"
			}
			out.Holdings = append(out.Holdings, row)
		}
	}
	// Bars compare the rows with each other: the largest fills the cell.
	if len(out.Holdings) > 0 {
		largest := out.Holdings[0].Width
		for i := range out.Holdings {
			out.Holdings[i].Width = scaled(out.Holdings[i].Width, largest)
		}
	}
	defer func() {
		for _, list := range []*[]pageSlice{&out.ByClass, &out.ByBroker} {
			if len(*list) == 0 {
				continue
			}
			largest := (*list)[0].Width
			for i := range *list {
				(*list)[i].Width = scaled((*list)[i].Width, largest)
			}
		}
	}()
	for by, into := range map[string]*[]pageSlice{"asset_class": &out.ByClass, "broker": &out.ByBroker} {
		rows, err := s.Data.Allocation(ctx, by)
		if err != nil {
			log.Error("status page: reading the allocation failed", "by", by, "err", err)
			continue
		}
		for _, a := range rows {
			share, width := percent(a.Share)
			*into = append(*into, pageSlice{Name: strings.ToLower(a.Bucket), Value: figure(a.ValueBase), Share: share, Width: width})
		}
	}
}

type pageAccount struct {
	Connection, Account, AsOf      string
	Positions                      int
	PositionsBase, CashBase, Total string
	Broker, Difference, DiffTone   string
}

func (s *server) pageOverview(ctx context.Context) (*pageOverview, error) {
	rows, err := s.Data.Overview(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := &pageOverview{}
	if out.Base, err = s.Data.BaseCurrency(ctx); err != nil {
		return nil, err
	}
	out.Rebuilding, _ = s.Data.Rebuilding(ctx)
	sum := decimal.Zero
	for _, r := range rows {
		a := pageAccount{Connection: r.Connection, Account: r.Account, AsOf: r.Day, Positions: r.Positions,
			PositionsBase: figure(r.PositionsBase), CashBase: figure(r.CashBase), Total: figure(r.TotalBase), Broker: "—", Difference: "—"}
		if r.TotalBase != nil {
			if total, err := decimal.NewFromString(*r.TotalBase); err == nil {
				sum = sum.Add(total)
			}
		}
		if r.BrokerTotalBase != nil {
			a.Broker = money(*r.BrokerTotalBase)
		}
		if r.DifferenceRatio != nil {
			ratio, _ := decimal.NewFromString(*r.DifferenceRatio)
			a.Difference = ratio.Mul(decimal.NewFromInt(100)).StringFixed(2) + " %"
			a.DiffTone = "ok"
			if ratio.Abs().GreaterThan(decimal.RequireFromString("0.01")) {
				a.DiffTone = "bad"
			}
		}
		out.Unpriced += r.Unpriced
		out.Rows = append(out.Rows, a)
	}
	out.Total = money(sum.StringFixed(2))
	if cash, err := s.Data.Cash(ctx, nil); err != nil {
		logging.From(ctx).Error("status page: reading cash failed", "err", err)
	} else {
		for _, g := range cashByCurrency(cash) {
			if g.total.IsZero() {
				continue
			}
			var where []string
			for _, name := range g.names {
				where = append(where, name+" "+plain(g.at[name]))
			}
			c := pageCash{Currency: g.Currency, Amount: plain(g.total), Base: figure(g.AmountBase), Where: strings.Join(where, " · ")}
			if !g.copied.IsZero() {
				c.Where += "; of which " + plain(g.copied) + " in copied portfolios"
			}
			out.Cash = append(out.Cash, c)
		}
	}
	s.insights(ctx, out)
	return out, nil
}

// figure writes a figure in the base currency, or a dash when it is not known.
func figure(text *string) string {
	if text == nil {
		return "—"
	}
	return money(*text)
}

// money writes an amount with thousands separators: 17545.51 -> 17,545.51.
func money(text string) string {
	whole, frac, _ := strings.Cut(text, ".")
	sign := ""
	if strings.HasPrefix(whole, "-") {
		sign, whole = "-", whole[1:]
	}
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if frac == "" {
		return sign + b.String()
	}
	return sign + b.String() + "." + frac
}
