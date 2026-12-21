// Package wealthfolio copies each connection's history into an account of
// Wealthfolio (the web edition): every row as an activity, deposits and
// withdrawals included, as Wealthfolio keeps the cash from the activities.
//
// Every activity the sink writes carries the sink's key for it as its
// source record id, and in its comment that key and a hash of what it
// says. A run lists the account's activities, adds the ones that are
// missing and removes its own ones that are no longer wanted or have
// changed; activities entered by hand are never touched. Each batch is
// written on its own, so a run that stops part way is carried on by the
// next.
package wealthfolio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

func init() { sink.Register(Wealthfolio{}) }

// Wealthfolio is the sink for Wealthfolio.
type Wealthfolio struct{}

// Kind implements sink.Sink.
func (Wealthfolio) Kind() string { return "wealthfolio" }

// Check implements sink.Sink.
func (Wealthfolio) Check(cfg sink.Config) error {
	var missing []string
	if strings.TrimSpace(cfg.Settings["url"]) == "" {
		missing = append(missing, "setting url")
	}
	if cfg.Secrets["password"] == "" {
		missing = append(missing, "secret password")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: required", strings.Join(missing, ", "))
	}
	if u, err := url.Parse(cfg.Settings["url"]); err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("setting url: %q is not a URL such as http://wealthfolio:8088", cfg.Settings["url"])
	}
	return nil
}

// Push implements sink.Sink; the runner calls PushHistory instead.
func (Wealthfolio) Push(context.Context, sink.Config, []sink.Value) (sink.Result, error) {
	return sink.Result{}, errors.New("wealthfolio copies the history: PushHistory, not Push")
}

const (
	// prefix starts the comment of every activity the sink writes.
	prefix = "stonksnitch:"
	// batchSize is how many activities one import carries.
	batchSize = 1000
	// lookupBatch is how many instruments one look-up asks about, and
	// quoteBatch how many prices one write carries: both requests are
	// limited to 2 MB.
	lookupBatch = 200
	quoteBatch  = 5000
	// deleteBatch is how many activities one bulk removal carries.
	deleteBatch = 500
	// maxShare is the share of its own activities a run may remove before
	// it refuses: more looks like stonksnitch has lost history, not like
	// the history changed.
	maxShare = 0.5
	// freeRemovals may always be removed, whatever the share.
	freeRemovals = 100
)

type client struct {
	http     *http.Client
	base     string
	password string
	token    string
}

// apiError is an answer of Wealthfolio's outside the 2xx range.
type apiError struct {
	status int
	error
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	err := c.once(ctx, method, path, body, out)
	var failed apiError
	if errors.As(err, &failed) && failed.status == http.StatusUnauthorized && path != "/api/v1/auth/login" {
		// The session lasts an hour: a long first copy outlives it.
		if err := c.login(ctx); err != nil {
			return err
		}
		return c.once(ctx, method, path, body, out)
	}
	return err
}

func (c *client) once(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		text := strings.TrimSpace(string(data))
		if len(text) > 300 {
			text = text[:300] + "…"
		}
		return apiError{resp.StatusCode, fmt.Errorf("%s %s: Wealthfolio answered %d: %s", method, path, resp.StatusCode, text)}
	}
	if path == "/api/v1/auth/login" {
		for _, ck := range resp.Cookies() {
			if ck.Name == "wf_session" {
				c.token = ck.Value
			}
		}
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: unexpected answer: %w", method, path, err)
	}
	return nil
}

func (c *client) login(ctx context.Context) error {
	c.token = ""
	if err := c.once(ctx, http.MethodPost, "/api/v1/auth/login", map[string]string{"password": c.password}, nil); err != nil {
		return fmt.Errorf("logging in: %w", err)
	}
	if c.token == "" {
		return errors.New("logging in: Wealthfolio set no session")
	}
	return nil
}

type account struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Currency string `json:"currency"`
}

// account finds the account a mapping goes to, by id or else by name, and
// makes it when there is none of that name.
func (c *client) account(ctx context.Context, accounts []account, to, currency string) (account, error) {
	var found []account
	for _, a := range accounts {
		if a.ID == to {
			return a, nil
		}
		if a.Name == to {
			found = append(found, a)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		var made account
		err := c.do(ctx, http.MethodPost, "/api/v1/accounts", map[string]any{"name": to, "accountType": "SECURITIES",
			"currency": currency, "isDefault": false, "isActive": true, "trackingMode": "TRANSACTIONS"}, &made)
		return made, err
	default:
		return account{}, fmt.Errorf("%d accounts are called %q: use the account's id", len(found), to)
	}
}

// listed is an activity as the search returns it.
type listed struct {
	ID               string `json:"id"`
	Comment          string `json:"comment"`
	AssetID          string `json:"assetId"`
	AssetPricingMode string `json:"assetPricingMode"`
	ExchangeMic      string `json:"exchangeMic"`
	AssetQuoteCcy    string `json:"assetQuoteCcy"`
	SourceRecordID   string `json:"sourceRecordId"`
}

// misplaced reports whether an activity is on a market listing that cannot
// be its instrument, as the look-up could hand out before the sink checked
// listings.
func misplaced(x planned, l listed) bool {
	return l.AssetPricingMode == "MARKET" && l.AssetQuoteCcy != "" && !fits(x, l.ExchangeMic, l.AssetQuoteCcy)
}

// activities lists an account's activities.
func (c *client) activities(ctx context.Context, accountID string) ([]listed, error) {
	var all []listed
	for page := 0; ; page++ {
		var res struct {
			Data []listed `json:"data"`
			Meta struct {
				TotalRowCount int `json:"totalRowCount"`
			} `json:"meta"`
		}
		body := map[string]any{"page": page, "pageSize": 2000, "accountIdFilter": accountID,
			"sort": map[string]any{"id": "date", "desc": false}}
		if err := c.do(ctx, http.MethodPost, "/api/v1/activities/search", body, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Data...)
		if len(res.Data) == 0 || len(all) >= res.Meta.TotalRowCount {
			return all, nil
		}
	}
}

// PushHistory implements sink.HistorySink.
func (w Wealthfolio) PushHistory(ctx context.Context, cfg sink.Config, data sink.History, accounts []sink.Account) (sink.Result, error) {
	var res sink.Result
	if err := w.Check(cfg); err != nil {
		return res, err
	}
	c := &client{http: &http.Client{Timeout: 10 * time.Minute}, base: strings.TrimRight(cfg.Settings["url"], "/"),
		password: cfg.Secrets["password"]}
	if err := c.login(ctx); err != nil {
		return res, err
	}
	var list []account
	if err := c.do(ctx, http.MethodGet, "/api/v1/accounts", nil, &list); err != nil {
		return res, err
	}
	var errs []error
	for _, a := range accounts {
		r, err := c.push(ctx, cfg, data, list, a)
		res.Written += r.Written
		res.Unchanged += r.Unchanged
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Connection, err))
		}
	}
	return res, errors.Join(errs...)
}

// push brings one Wealthfolio account up to date with one connection.
func (c *client) push(ctx context.Context, cfg sink.Config, data sink.History, accounts []account, a sink.Account) (sink.Result, error) {
	var res sink.Result
	h, err := data.SinkHistory(ctx, a.Connection)
	if err != nil {
		return res, err
	}
	acct, err := c.account(ctx, accounts, a.To, cfg.BaseCurrency)
	if err != nil {
		return res, err
	}
	p := planHistory(h.Rows)
	have, err := c.activities(ctx, acct.ID)
	if err != nil {
		return res, err
	}
	mine := prefix + a.Connection + ":"

	// What is already there, and on which of Wealthfolio's instruments. An
	// instrument on a listing that cannot be it is moved: its activities
	// are written again.
	byKey, instrumentOf := map[string]planned{}, map[string]string{}
	for _, x := range p.Activities {
		byKey[x.Key], instrumentOf[x.Key] = x, x.Instrument
	}
	moved := map[string]bool{}
	var stuck []planned
	stuckAsset := map[string]string{}
	for _, x := range have {
		y, ok := byKey[keyOf(x.Comment, mine)]
		if !ok || !strings.HasPrefix(x.Comment, mine) || y.Instrument == "" {
			continue
		}
		switch {
		case misplaced(y, x):
			moved[y.Instrument] = true
		case x.AssetPricingMode == "MANUAL" && len(lookupSymbols(y)) > 0:
			if _, seen := stuckAsset[y.Instrument]; !seen {
				stuck = append(stuck, y)
			}
			stuckAsset[y.Instrument] = x.AssetID
		}
	}
	// A share priced by hand because the look-up found no listing that fits
	// is asked about again: once a listing fits, it moves there.
	found, err := c.lookup(ctx, acct.ID, stuck)
	if err != nil {
		return res, err
	}
	for k, s := range found {
		if s.AssetID != "" && s.AssetID == stuckAsset[k] {
			delete(found, k)
			continue
		}
		moved[k] = true
	}
	assets := map[string]string{}
	wanted := make(map[string]bool, len(p.Activities))
	for _, x := range p.Activities {
		if !moved[x.Instrument] {
			wanted[comment(a.Connection, x)] = true
		}
	}
	held := map[string]bool{}
	var remove []listed
	// gone counts what is removed without coming back: an activity whose
	// key is no longer in the plan. A changed or moved one is written again.
	ours, gone := 0, 0
	for _, x := range have {
		if !strings.HasPrefix(x.Comment, mine) {
			continue
		}
		ours++
		y, ok := byKey[keyOf(x.Comment, mine)]
		if ok && x.AssetID != "" && y.Instrument != "" && !moved[y.Instrument] {
			assets[y.Instrument] = x.AssetID
		}
		if wanted[x.Comment] && !held[x.Comment] {
			held[x.Comment] = true
			continue
		}
		if !ok {
			gone++
		}
		remove = append(remove, x)
	}
	var add []planned
	for _, x := range p.Activities {
		if !held[comment(a.Connection, x)] {
			add = append(add, x)
		}
	}
	res.Unchanged = len(held)

	// Changing or moving is not losing history: the guard counts only what
	// goes for good.
	if gone > freeRemovals && float64(gone) > maxShare*float64(ours) {
		return res, fmt.Errorf("refusing to remove %d of the %d activities stonksnitch wrote to %q: that looks like lost history, "+
			"not changed history; check the connection, or delete the account in Wealthfolio to copy it afresh", gone, ours, a.To)
	}
	// The listings are found before anything is removed: what replaces
	// the removed activities must be writable.
	symbols, err := c.symbols(ctx, acct.ID, add, assets, found)
	if err != nil {
		return res, err
	}
	if len(remove) > 0 {
		// What is being removed must be gone from stonksnitch, not missing
		// while the figures are rebuilt.
		if rebuilding, err := data.Rebuilding(ctx); err != nil || rebuilding {
			if err == nil {
				err = store.ErrRebuilding
			}
			return res, err
		}
	}
	for start := 0; start < len(remove); start += deleteBatch {
		n, err := c.remove(ctx, remove[start:min(start+deleteBatch, len(remove))])
		res.Written += n
		if err != nil {
			return res, err
		}
	}

	// A batch Wealthfolio refuses does not hold up the others or the
	// prices; the run fails at the end, naming it.
	var refused []error
	for start := 0; start < len(add); start += batchSize {
		batch := add[start:min(start+batchSize, len(add))]
		rows := make([]importRow, 0, len(batch))
		for _, x := range batch {
			rows = append(rows, toImport(a.Connection, acct.ID, x, symbols))
		}
		var out importResult
		err := c.do(ctx, http.MethodPost, "/api/v1/activities/import", map[string]any{"activities": rows}, &out)
		if err == nil {
			res.Written += int(out.Summary.Imported)
			err = out.problem()
		}
		if err != nil {
			if ctx.Err() != nil {
				return res, err
			}
			refused = append(refused, fmt.Errorf("importing activities %d to %d of %d: %w", start+1, start+len(batch), len(add), err))
		}
	}
	// A contract's manual asset is priced by what a unit of it is worth.
	prices := append([]store.SinkPrice{}, h.Prices...)
	for _, p := range h.ContractPrices {
		p.Instrument = "cfd:" + p.Instrument
		prices = append(prices, p)
	}
	// Prices from the trades replace what Wealthfolio made of the same
	// activities: it prices a share handed out for nothing at 0, which
	// counts as no price.
	if err := c.prices(ctx, acct.ID, prices, fillPrices(p.Activities, prices), mine, instrumentOf); err != nil {
		refused = append(refused, fmt.Errorf("writing prices: %w", err))
	}
	return res, errors.Join(refused...)
}

// remove removes activities in one bulk request. Wealthfolio's bulk change
// is all or nothing, and removing one side of an exchange removes the
// other too, so when the request fails they go one at a time, an activity
// already gone counting as removed.
func (c *client) remove(ctx context.Context, batch []listed) (int, error) {
	ids := make([]string, 0, len(batch))
	for _, x := range batch {
		ids = append(ids, x.ID)
	}
	var out struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/activities/bulk", map[string]any{"deleteIds": ids}, &out); err == nil && len(out.Errors) == 0 {
		return len(ids), nil
	}
	for i, id := range ids {
		err := c.do(ctx, http.MethodDelete, "/api/v1/activities/"+url.PathEscape(id), nil, nil)
		var failed apiError
		if err != nil && (!errors.As(err, &failed) || failed.status != http.StatusNotFound) {
			return i, err
		}
	}
	return len(ids), nil
}

// comment is what the sink writes in an activity's comment: its key and a
// hash of what it says.
func comment(connection string, x planned) string {
	return prefix + connection + ":" + x.Key + "#" + hash(x)
}

// keyOf is the key in one of the sink's comments.
func keyOf(comment, mine string) string {
	k := strings.TrimPrefix(comment, mine)
	if i := strings.LastIndexByte(k, '#'); i >= 0 {
		k = k[:i]
	}
	return k
}

// hash says what an activity says. It is the planned activity's, not what
// is sent: how Wealthfolio names the instrument may change from one look-up
// to the next without the activity changing.
func hash(x planned) string {
	b, _ := json.Marshal(x)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

// importRow is an activity as Wealthfolio's import takes it.
type importRow struct {
	AccountID      string `json:"accountId"`
	Date           string `json:"date"`
	ActivityType   string `json:"activityType"`
	Subtype        string `json:"subtype,omitempty"`
	Symbol         string `json:"symbol"`
	SymbolName     string `json:"symbolName,omitempty"`
	AssetID        string `json:"assetId,omitempty"`
	ExchangeMic    string `json:"exchangeMic,omitempty"`
	QuoteCcy       string `json:"quoteCcy,omitempty"`
	InstrumentType string `json:"instrumentType,omitempty"`
	QuoteMode      string `json:"quoteMode,omitempty"`
	ISIN           string `json:"isin,omitempty"`
	Quantity       string `json:"quantity,omitempty"`
	UnitPrice      string `json:"unitPrice,omitempty"`
	Amount         string `json:"amount,omitempty"`
	Fee            string `json:"fee,omitempty"`
	Currency       string `json:"currency"`
	Comment        string `json:"comment"`
	Description    string `json:"description,omitempty"`
	IsExternal     *bool  `json:"isExternal,omitempty"`
	SourceRecordID string `json:"sourceRecordId"`
	IsDraft        bool   `json:"isDraft"`
	IsValid        bool   `json:"isValid"`
}

type importResult struct {
	Activities []struct {
		Errors map[string][]string `json:"errors"`
	} `json:"activities"`
	Summary struct {
		Imported     int     `json:"imported"`
		Skipped      int     `json:"skipped"`
		Duplicates   int     `json:"duplicates"`
		Success      bool    `json:"success"`
		ErrorMessage *string `json:"errorMessage"`
	} `json:"summary"`
}

// problem says what went wrong with an import, naming the first few rows
// Wealthfolio refused.
func (r importResult) problem() error {
	if r.Summary.Success && r.Summary.Skipped == 0 {
		return nil
	}
	var why []string
	for i, a := range r.Activities {
		for field, msgs := range a.Errors {
			why = append(why, fmt.Sprintf("row %d %s: %s", i+1, field, strings.Join(msgs, "; ")))
		}
		if len(why) >= 3 {
			break
		}
	}
	msg := ""
	if r.Summary.ErrorMessage != nil {
		msg = *r.Summary.ErrorMessage
	}
	return fmt.Errorf("Wealthfolio imported %d, skipped %d (%d as duplicates): %s %s",
		r.Summary.Imported, r.Summary.Skipped, r.Summary.Duplicates, msg, strings.Join(why, ", "))
}

// symbol is how Wealthfolio knows an instrument.
type symbol struct {
	AssetID, Symbol, Mic, QuoteCcy, Type, Mode string
}

func dec(d interface{ String() string }, zeroToo bool) string {
	s := d.String()
	if s == "0" && !zeroToo {
		return ""
	}
	return s
}

func toImport(connection, accountID string, x planned, symbols map[string]symbol) importRow {
	r := importRow{AccountID: accountID, Date: x.Date, ActivityType: x.Type, Subtype: x.Subtype, Currency: x.Currency,
		Comment: comment(connection, x), Description: x.Note, SourceRecordID: connection + ":" + x.Key, IsValid: true,
		Quantity: dec(x.Quantity, false), UnitPrice: dec(x.UnitPrice, x.Instrument != ""), Amount: dec(x.Amount, true),
		Fee: dec(x.Fee, false)}
	if x.Instrument != "" {
		r.SymbolName, r.ISIN = x.Name, x.ISIN
		s := symbols[x.Instrument]
		if s.AssetID != "" {
			r.AssetID = s.AssetID
		}
		r.Symbol, r.ExchangeMic, r.QuoteCcy, r.InstrumentType, r.QuoteMode = s.Symbol, s.Mic, s.QuoteCcy, s.Type, s.Mode
		if x.Type == transferIn || x.Type == transferOut {
			r.Amount = ""
		}
	}
	if x.External {
		t := true
		r.IsExternal = &t
	}
	return r
}

// instrumentType is Wealthfolio's kind of an instrument.
func instrumentType(class string) string {
	switch class {
	case model.Crypto:
		return "CRYPTO"
	case model.Bond:
		return "BOND"
	}
	return "EQUITY"
}

// symbols decides how Wealthfolio knows each instrument of the activities:
// an instrument already used by the sink's activities keeps its asset; one
// Wealthfolio's look-up finds on the right market is priced from the
// market; any other is priced by hand, from the broker's prices.
func (c *client) symbols(ctx context.Context, accountID string, add []planned, assets map[string]string, found map[string]symbol) (map[string]symbol, error) {
	out := map[string]symbol{}
	var ask []planned
	for _, x := range add {
		if x.Instrument == "" {
			continue
		}
		if _, done := out[x.Instrument]; done {
			continue
		}
		if id := assets[x.Instrument]; id != "" {
			out[x.Instrument] = symbol{AssetID: id}
			continue
		}
		if s, ok := found[x.Instrument]; ok {
			out[x.Instrument] = s
			continue
		}
		out[x.Instrument] = manual(x)
		ask = append(ask, x)
	}
	listed, err := c.lookup(ctx, accountID, ask)
	if err != nil {
		return nil, err
	}
	for k, s := range listed {
		out[k] = s
	}
	return out, nil
}

// lookup asks Wealthfolio's look-up for the market listing of each
// instrument, trying its ISIN, then the broker's symbol, then the ticker:
// the first listing that fits wins. An instrument with none is left out.
func (c *client) lookup(ctx context.Context, accountID string, xs []planned) (map[string]symbol, error) {
	out := map[string]symbol{}
	byKey := map[string]planned{}
	for _, x := range xs {
		byKey[x.Instrument] = x
	}
	for round := 0; ; round++ {
		type candidate struct {
			Key            string `json:"key"`
			AccountID      string `json:"accountId"`
			Symbol         string `json:"symbol"`
			Currency       string `json:"currency,omitempty"`
			ISIN           string `json:"isin,omitempty"`
			InstrumentType string `json:"instrumentType"`
			Name           string `json:"name,omitempty"`
		}
		var cands []candidate
		seen := map[string]bool{}
		for _, x := range xs {
			syms := lookupSymbols(x)
			if _, done := out[x.Instrument]; done || seen[x.Instrument] || round >= len(syms) {
				continue
			}
			seen[x.Instrument] = true
			cands = append(cands, candidate{Key: x.Instrument, AccountID: accountID, Symbol: syms[round], Currency: quoteCcy(x),
				ISIN: x.ISIN, InstrumentType: instrumentType(x.Class), Name: x.Name})
		}
		if len(cands) == 0 {
			return out, nil
		}
		for start := 0; start < len(cands); start += lookupBatch {
			var res []struct {
				Key     string `json:"key"`
				Status  string `json:"status"`
				AssetID string `json:"assetId"`
				Draft   *struct {
					InstrumentSymbol      string `json:"instrumentSymbol"`
					InstrumentExchangeMic string `json:"instrumentExchangeMic"`
					QuoteCcy              string `json:"quoteCcy"`
					InstrumentType        string `json:"instrumentType"`
				} `json:"draft"`
			}
			batch := cands[start:min(start+lookupBatch, len(cands))]
			if err := c.do(ctx, http.MethodPost, "/api/v1/activities/import/assets/preview", map[string]any{"candidates": batch}, &res); err != nil {
				return nil, fmt.Errorf("looking up instruments: %w", err)
			}
			for _, r := range res {
				d := r.Draft
				if d == nil || !fits(byKey[r.Key], d.InstrumentExchangeMic, d.QuoteCcy) {
					continue
				}
				switch {
				case r.Status == "EXISTING_ASSET" && r.AssetID != "":
					out[r.Key] = symbol{AssetID: r.AssetID}
				case r.Status == "AUTO_RESOLVED_NEW_ASSET" && d.InstrumentSymbol != "":
					out[r.Key] = symbol{Symbol: d.InstrumentSymbol, Mic: d.InstrumentExchangeMic, QuoteCcy: d.QuoteCcy,
						Type: d.InstrumentType, Mode: "MARKET"}
				}
			}
		}
	}
}

// lookupSymbols is what to ask Wealthfolio's look-up for, in order: the
// ISIN, the broker's own symbol (its exchange suffix names the market), and
// the ticker. Contracts and options are not looked up.
func lookupSymbols(x planned) []string {
	if strings.HasPrefix(x.Instrument, "cfd:") || strings.HasPrefix(x.Instrument, "ticker:") {
		return nil
	}
	var out []string
	for _, s := range []string{x.ISIN, x.BrokerSymbol, x.Ticker} {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// fits reports whether a listing the look-up found can be the instrument:
// it must be quoted in the instrument's currency, when stonksnitch knows
// it, and be on the instrument's market, when both are known. The look-up
// goes by symbol, so a European fund comes back as an American one with the
// same ticker.
func fits(x planned, mic, ccy string) bool {
	if ccy == "" {
		return false
	}
	if x.InstrumentCurrency != "" && currencyFamily(ccy) != currencyFamily(x.InstrumentCurrency) {
		return false
	}
	country, known := micCountry[strings.ToUpper(mic)]
	switch {
	case !known || x.Market == "" || x.Market == model.MarketCrypto:
		return true
	case x.Market == model.MarketEurope:
		return country != "US" && country != "CA"
	}
	return country == x.Market
}

// currencyFamily puts a currency and its minor unit together (GBp is
// pence of GBP).
func currencyFamily(c string) string {
	switch c = strings.ToUpper(c); c {
	case "GBX":
		return "GBP"
	case "ILA":
		return "ILS"
	case "ZAC":
		return "ZAR"
	}
	return c
}

// micCountry is the country of the exchanges Wealthfolio's look-up names.
var micCountry = map[string]string{
	"XNAS": "US", "XNYS": "US", "ARCX": "US", "BATS": "US", "XASE": "US", "XNMS": "US", "XNCM": "US", "XNGS": "US", "OTCM": "US",
	"XLON": "GB", "XETR": "DE", "XFRA": "DE", "XSTU": "DE", "XMUN": "DE", "XBER": "DE", "XDUS": "DE", "XHAM": "DE",
	"XPAR": "FR", "XAMS": "NL", "XBRU": "BE", "XLIS": "PT", "XMIL": "IT", "XMAD": "ES", "XHEL": "FI", "XSTO": "SE",
	"XCSE": "DK", "XOSL": "NO", "XSWX": "CH", "XDUB": "IE", "XWBO": "AT", "XHKG": "HK", "XDFM": "AE", "XADS": "AE",
	"XASX": "AU", "XTKS": "JP", "XTSE": "CA", "XSAU": "SA", "XMEX": "MX", "XHAN": "DE", "XGAT": "DE", "XSWB": "DE",
}

func quoteCcy(x planned) string {
	if x.InstrumentCurrency != "" {
		return x.InstrumentCurrency
	}
	return x.Currency
}

// manual is an instrument priced by hand: a contract, an option, or one
// Wealthfolio's look-up does not find on the right market. Its symbol is
// one no market knows, or Wealthfolio's import would put the activities on
// a market listing after all.
func manual(x planned) symbol {
	sym := x.Ticker
	if sym == "" {
		sym = x.ISIN
	}
	if sym == "" {
		sym = x.Instrument
	}
	switch {
	case strings.HasPrefix(x.Instrument, "cfd:"):
		sym += ".CFD"
	case strings.HasPrefix(x.Instrument, "ticker:"):
	case x.Market != "":
		sym += ":" + x.Market
	default:
		sym += ":MANUAL"
	}
	return symbol{Symbol: strings.ToUpper(sym), QuoteCcy: quoteCcy(x), Type: instrumentType(x.Class), Mode: "MANUAL"}
}

// prices writes the broker's prices of the instruments Wealthfolio prices
// by hand, so that their holdings are worth what the broker says between
// trades. A price already there is left as it is.
func (c *client) prices(ctx context.Context, accountID string, prices, fromTrades []store.SinkPrice, mine string, instrumentOf map[string]string) error {
	if len(prices) == 0 && len(fromTrades) == 0 {
		return nil
	}
	have, err := c.activities(ctx, accountID)
	if err != nil {
		return err
	}
	assets := map[string]string{}
	for _, x := range have {
		if x.AssetID == "" || x.AssetPricingMode != "MANUAL" || !strings.HasPrefix(x.Comment, mine) {
			continue
		}
		if in := instrumentOf[keyOf(x.Comment, mine)]; in != "" {
			assets[in] = x.AssetID
		}
	}
	type quote struct {
		Symbol   string `json:"symbol"`
		Date     string `json:"date"`
		Close    string `json:"close"`
		Currency string `json:"currency"`
	}
	// Both replace what is there: the broker's value of the day is the
	// price, over Wealthfolio's own from the day's trades and over older
	// values in other units. The trades' prices fill only days with no
	// value of the day.
	for _, set := range [][]store.SinkPrice{prices, fromTrades} {
		var quotes []quote
		for _, p := range set {
			if id := assets[p.Instrument]; id != "" && p.Price != "" && !strings.HasPrefix(p.Price, "-") && p.Price != "0" {
				quotes = append(quotes, quote{Symbol: id, Date: p.Day, Close: p.Price, Currency: p.Currency})
			}
		}
		sort.Slice(quotes, func(i, j int) bool {
			if quotes[i].Symbol != quotes[j].Symbol {
				return quotes[i].Symbol < quotes[j].Symbol
			}
			return quotes[i].Date < quotes[j].Date
		})
		for start := 0; start < len(quotes); start += quoteBatch {
			batch := quotes[start:min(start+quoteBatch, len(quotes))]
			if err := c.do(ctx, http.MethodPost, "/api/v1/market-data/quotes/import",
				map[string]any{"quotes": batch, "overwriteExisting": true}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}
