// Package ghostfolio copies each connection's history into an account of
// Ghostfolio: its trades, dividends, fees and interest as activities, and
// its cash as the account's balance.
//
// Every activity the sink writes carries, in its comment, the sink's key
// for it and a hash of what it says. A run lists the account's activities,
// adds the ones that are missing and removes its own ones that are no
// longer wanted or have changed; activities entered by hand are never
// touched. Each batch is written on its own, so a run that stops part way
// is carried on by the next.
package ghostfolio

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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

func init() { sink.Register(Ghostfolio{}) }

// Ghostfolio is the sink for Ghostfolio.
type Ghostfolio struct{}

// Kind implements sink.Sink.
func (Ghostfolio) Kind() string { return "ghostfolio" }

// Check implements sink.Sink.
func (Ghostfolio) Check(cfg sink.Config) error {
	var missing []string
	if strings.TrimSpace(cfg.Settings["url"]) == "" {
		missing = append(missing, "setting url")
	}
	if cfg.Secrets["access_token"] == "" {
		missing = append(missing, "secret access_token")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: required", strings.Join(missing, ", "))
	}
	if u, err := url.Parse(cfg.Settings["url"]); err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("setting url: %q is not a URL such as http://ghostfolio:3333", cfg.Settings["url"])
	}
	switch cfg.Settings["combine"] {
	case "", "true", "false":
	default:
		return fmt.Errorf("setting combine: %q is not true or false", cfg.Settings["combine"])
	}
	return nil
}

// combines says whether the sink adds up the bookkeeping rows (see
// planHistory). It does unless told not to: Ghostfolio works out the whole
// portfolio from its activities, and daily fees of a few cents each would
// make up most of them.
func combines(cfg sink.Config) bool { return cfg.Settings["combine"] != "false" }

// Push implements sink.Sink; the runner calls PushHistory instead.
func (Ghostfolio) Push(context.Context, sink.Config, []sink.Value) (sink.Result, error) {
	return sink.Result{}, errors.New("ghostfolio copies the history: PushHistory, not Push")
}

const (
	// prefix starts the comment of every activity the sink writes.
	prefix = "stonksnitch:"
	// batchSize is how many activities one import carries.
	batchSize = 500
	// maxShare is the share of its own activities a run may remove before
	// it refuses: more looks like stonksnitch has lost history, not like
	// the history changed.
	maxShare = 0.5
	// freeRemovals may always be removed, whatever the share.
	freeRemovals = 100
)

// namespace makes the ids of the sink's manual instruments and its tag.
var namespace = uuid.MustParse("6b6f3c1e-4f0e-5d65-9a0b-73746f6e6b73")

// activity is a Ghostfolio activity, as the import takes it and the list
// returns it.
type activity struct {
	ID         string      `json:"id,omitempty"`
	AccountID  string      `json:"accountId,omitempty"`
	Comment    string      `json:"comment"`
	Currency   string      `json:"currency"`
	DataSource string      `json:"dataSource,omitempty"`
	Date       string      `json:"date"`
	Fee        json.Number `json:"fee"`
	Quantity   json.Number `json:"quantity"`
	Symbol     string      `json:"symbol,omitempty"`
	Tags       []string    `json:"tags"`
	Type       string      `json:"type"`
	UnitPrice  json.Number `json:"unitPrice"`
}

type marketPrice struct {
	Date        string      `json:"date"`
	MarketPrice json.Number `json:"marketPrice"`
}

// assetProfile is an instrument of the sink's own making.
type assetProfile struct {
	Symbol     string        `json:"symbol"`
	DataSource string        `json:"dataSource"`
	Currency   string        `json:"currency"`
	Name       string        `json:"name"`
	MarketData []marketPrice `json:"marketData"`
}

type tag struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// copyTag marks what was done through a copy of another trader.
var copyTag = tag{ID: uuid.NewSHA1(namespace, []byte("tag:copy")).String(), Name: "Copy trading"}

type client struct {
	http  *http.Client
	base  string
	token string
}

// A read is tried again when Ghostfolio fails it: with many activities, a
// read that waits on Ghostfolio's portfolio calculation answers 500 when
// the calculation takes longer than its job queue allows, and works once
// the calculation is done. Writes are not tried again, as they could
// double up.
var retryWait = 2 * time.Minute

const retries = 3

// serverError is an answer of Ghostfolio's in the 5xx range.
type serverError struct{ error }

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	for try := 0; ; try++ {
		err := c.once(ctx, method, path, body, out)
		var failed serverError
		if err == nil || method != http.MethodGet || try == retries || !errors.As(err, &failed) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(retryWait):
		}
	}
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
		return fmt.Errorf("%s %s: %w", method, strings.SplitN(path, "?", 2)[0], err)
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
		err := fmt.Errorf("%s %s: Ghostfolio answered %d: %s", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, text)
		if resp.StatusCode/100 == 5 {
			return serverError{err}
		}
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: unexpected answer: %w", method, path, err)
	}
	return nil
}

func (c *client) login(ctx context.Context, accessToken string) error {
	var res struct {
		AuthToken string `json:"authToken"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/auth/anonymous", map[string]string{"accessToken": accessToken}, &res); err != nil {
		return fmt.Errorf("logging in with the access token: %w", err)
	}
	if res.AuthToken == "" {
		return errors.New("logging in with the access token: no token in the answer")
	}
	c.token = res.AuthToken
	return nil
}

type account struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Currency string `json:"currency"`
}

// account finds the account an account mapping goes to, by id or else by
// name, and makes it when there is none of that name. A new account starts
// with the connection's cash: Ghostfolio dates that balance today, and shows
// the latest one, so a balance for an earlier snapshot day would not show
// until the snapshots catch up.
func (c *client) account(ctx context.Context, accounts []account, to, currency string, cash *string) (account, error) {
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
		balance := json.Number("0")
		if cash != nil {
			balance = json.Number(*cash)
		}
		var made account
		err := c.do(ctx, http.MethodPost, "/api/v1/accounts",
			map[string]any{"name": to, "currency": currency, "balance": balance, "platformId": nil}, &made)
		return made, err
	default:
		return account{}, fmt.Errorf("%d accounts are called %q: use the account's id", len(found), to)
	}
}

// listed is an activity as the list returns it. Only the id and the comment
// are read: the comment carries the hash of everything else, and the list
// shapes other fields (tags, the instrument) differently from the import.
type listed struct {
	ID           string `json:"id"`
	Comment      string `json:"comment"`
	AssetProfile struct {
		DataSource string `json:"dataSource"`
		Symbol     string `json:"symbol"`
	} `json:"assetProfile"`
}

// activities lists an account's activities, oldest first.
func (c *client) activities(ctx context.Context, accountID string) ([]listed, error) {
	var all []listed
	for skip := 0; ; {
		var page struct {
			Activities []listed `json:"activities"`
			Count      int      `json:"count"`
		}
		q := url.Values{"accounts": {accountID}, "skip": {strconv.Itoa(skip)}, "take": {"1000"},
			"sortColumn": {"date"}, "sortDirection": {"asc"}}
		if err := c.do(ctx, http.MethodGet, "/api/v1/activities?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Activities...)
		skip += len(page.Activities)
		if len(page.Activities) == 0 || skip >= page.Count {
			return all, nil
		}
	}
}

// PushHistory implements sink.HistorySink.
func (g Ghostfolio) PushHistory(ctx context.Context, cfg sink.Config, data sink.History, accounts []sink.Account) (sink.Result, error) {
	var res sink.Result
	if err := g.Check(cfg); err != nil {
		return res, err
	}
	c := &client{http: &http.Client{Timeout: 10 * time.Minute}, base: strings.TrimRight(cfg.Settings["url"], "/")}
	if err := c.login(ctx, cfg.Secrets["access_token"]); err != nil {
		return res, err
	}
	var list struct {
		Accounts []account `json:"accounts"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/accounts", nil, &list); err != nil {
		return res, err
	}
	var errs []error
	for _, a := range accounts {
		r, err := c.push(ctx, cfg, data, list.Accounts, a)
		res.Written += r.Written
		res.Unchanged += r.Unchanged
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Connection, err))
		}
	}
	return res, errors.Join(errs...)
}

// push brings one Ghostfolio account up to date with one connection.
func (c *client) push(ctx context.Context, cfg sink.Config, data sink.History, accounts []account, a sink.Account) (sink.Result, error) {
	var res sink.Result
	h, err := data.SinkHistory(ctx, a.Connection)
	if err != nil {
		return res, err
	}
	acct, err := c.account(ctx, accounts, a.To, cfg.BaseCurrency, h.Cash)
	if err != nil {
		return res, err
	}
	p := planHistory(heldOf(h), h.Rows, combines(cfg))
	have, err := c.activities(ctx, acct.ID)
	if err != nil {
		return res, err
	}
	mine := prefix + a.Connection + ":"
	symbols, err := c.symbols(ctx, p.Activities)
	if err != nil {
		return res, err
	}
	keepListings(symbols, p.Activities, have, mine)
	want, profiles := build(a.Connection, acct.ID, cfg.BaseCurrency, p.Activities, symbols, h.Prices)

	wanted := make(map[string]bool, len(want))
	for _, w := range want {
		wanted[w.Comment] = true
	}
	held := map[string]bool{}
	var remove []listed
	ours := 0
	for _, x := range have {
		if !strings.HasPrefix(x.Comment, mine) {
			continue
		}
		ours++
		if wanted[x.Comment] && !held[x.Comment] {
			held[x.Comment] = true
			continue
		}
		remove = append(remove, x)
	}
	var add []activity
	for _, w := range want {
		if !held[w.Comment] {
			add = append(add, w)
		}
	}
	res.Unchanged = len(held)

	if len(remove) > freeRemovals && float64(len(remove)) > maxShare*float64(ours) {
		return res, fmt.Errorf("refusing to remove %d of the %d activities stonksnitch wrote to %q: that looks like lost history, "+
			"not changed history; check the connection, or delete the account in Ghostfolio to copy it afresh", len(remove), ours, a.To)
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
	for _, x := range remove {
		if err := c.do(ctx, http.MethodDelete, "/api/v1/activities/"+url.PathEscape(x.ID), nil, nil); err != nil {
			return res, err
		}
		res.Written++
	}
	for start := 0; start < len(add); start += batchSize {
		batch := add[start:min(start+batchSize, len(add))]
		body := map[string]any{"activities": batch, "assetProfiles": profilesOf(batch, profiles), "tags": []tag{copyTag}}
		if err := c.do(ctx, http.MethodPost, "/api/v1/import", body, nil); err != nil {
			return res, fmt.Errorf("importing activities %d to %d of %d: %w", start+1, start+len(batch), len(add), err)
		}
		res.Written += len(batch)
	}
	if h.Cash != nil && h.Day != "" {
		balance := json.Number(*h.Cash)
		if err := c.do(ctx, http.MethodPost, "/api/v1/accounts/"+url.PathEscape(acct.ID)+"/balances",
			map[string]any{"balance": balance, "date": h.Day + "T00:00:00.000Z"}, nil); err != nil {
			return res, fmt.Errorf("setting the cash balance: %w", err)
		}
	}
	return res, nil
}

// symbol is where Ghostfolio prices an instrument.
type symbol struct{ DataSource, Symbol string }

// keepListings keeps the Yahoo listing an instrument's activities already
// have when its lookup found none this time: Ghostfolio's search asks
// Yahoo, which now and then answers with nothing, and switching to one of
// the sink's own instruments would rewrite all of the instrument's
// activities, only to switch back on the next run. A lookup that finds a
// different listing still replaces it.
func keepListings(symbols map[string]symbol, plan []planned, have []listed, mine string) {
	used := map[string]symbol{}
	for _, x := range have {
		key, ok := strings.CutPrefix(x.Comment, mine)
		if !ok || x.AssetProfile.DataSource != "YAHOO" {
			continue
		}
		if i := strings.LastIndexByte(key, '#'); i >= 0 {
			key = key[:i]
		}
		used[key] = symbol{DataSource: x.AssetProfile.DataSource, Symbol: x.AssetProfile.Symbol}
	}
	for _, a := range plan {
		if a.Instrument == "" || a.ISIN == "" {
			continue
		}
		if _, found := symbols[a.Instrument]; found {
			continue
		}
		if s, ok := used[a.Key]; ok {
			symbols[a.Instrument] = s
		}
	}
}

// symbols finds a Ghostfolio symbol for every instrument with an ISIN.
// One without, or that Ghostfolio does not know, gets one of the sink's
// own instruments.
func (c *client) symbols(ctx context.Context, plan []planned) (map[string]symbol, error) {
	out := map[string]symbol{}
	for _, a := range plan {
		if a.Instrument == "" || a.ISIN == "" {
			continue
		}
		if _, done := out[a.Instrument]; done {
			continue
		}
		s, ok, err := c.lookup(ctx, a.ISIN, a.InstrumentCurrency)
		if err != nil {
			return nil, err
		}
		if ok {
			out[a.Instrument] = s
		}
	}
	return out, nil
}

// lookups remembers what Ghostfolio said of an ISIN, for a day.
var lookups = newCache(24 * time.Hour)

type lookupItem struct {
	Currency   string `json:"currency"`
	DataSource string `json:"dataSource"`
	Symbol     string `json:"symbol"`
}

func (c *client) lookup(ctx context.Context, isin, currency string) (symbol, bool, error) {
	if s, ok, cached := lookups.get(isin + "|" + currency); cached {
		return s, ok, nil
	}
	var res struct {
		Items []lookupItem `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/symbol/lookup?"+url.Values{"query": {isin}}.Encode(), nil, &res); err != nil {
		return symbol{}, false, err
	}
	s, ok := choose(res.Items, currency)
	lookups.put(isin+"|"+currency, s, ok)
	return s, ok, nil
}

// choose picks a listing of an ISIN: Yahoo's, in the instrument's own
// currency when one is, and otherwise its home listing (no exchange
// suffix) over a foreign one.
func choose(items []lookupItem, currency string) (symbol, bool) {
	var yahoo []lookupItem
	for _, it := range items {
		if it.DataSource == "YAHOO" && it.Symbol != "" {
			yahoo = append(yahoo, it)
		}
	}
	if len(yahoo) == 0 {
		return symbol{}, false
	}
	best, score := yahoo[0], -1
	for _, it := range yahoo {
		s := 0
		if currency != "" && major(it.Currency) == major(currency) {
			s += 2
		}
		if !strings.Contains(it.Symbol, ".") {
			s++
		}
		if s > score {
			best, score = it, s
		}
	}
	return symbol{DataSource: best.DataSource, Symbol: best.Symbol}, true
}

// major is the currency of a price quoted in its minor unit (pence, cents
// of a rand, agorot).
func major(code string) string {
	switch code {
	case "GBp", "GBX":
		return "GBP"
	case "ZAc":
		return "ZAR"
	case "ILA":
		return "ILS"
	}
	return strings.ToUpper(code)
}

// build makes the activities, with their comments, and the sink's own
// instruments they are on.
func build(connection, accountID, base string, plan []planned, symbols map[string]symbol, prices []store.SinkPrice) ([]activity, map[string]assetProfile) {
	profiles := map[string]assetProfile{}
	pricesOf := map[string][]store.SinkPrice{}
	for _, p := range prices {
		pricesOf[p.Instrument] = append(pricesOf[p.Instrument], p)
	}
	names := namesOf(plan)
	out := make([]activity, 0, len(plan))
	for _, p := range plan {
		x := activity{AccountID: accountID, Currency: p.Currency, Date: p.Date, Type: p.Type, Tags: []string{},
			Fee: json.Number(p.Fee.String()), Quantity: json.Number(p.Quantity.String()), UnitPrice: json.Number(p.UnitPrice.String())}
		if p.Copied {
			x.Tags = []string{copyTag.ID}
		}
		if s, ok := symbols[p.Instrument]; ok && p.Instrument != "" {
			x.DataSource, x.Symbol = s.DataSource, s.Symbol
		} else {
			prof := own(connection, base, p, names[p.Instrument], pricesOf[p.Instrument])
			x.DataSource, x.Symbol = prof.DataSource, prof.Symbol
			profiles[prof.Symbol] = prof
		}
		x.Comment = prefix + connection + ":" + p.Key + "#" + hash(x)
		out = append(out, x)
	}
	return out, profiles
}

// namesOf names each instrument after its trades, else its ticker: other
// rows, such as a dividend, carry the broker's description as their name.
func namesOf(plan []planned) map[string]string {
	names, fromTrade := map[string]string{}, map[string]bool{}
	for _, p := range plan {
		if p.Instrument == "" || fromTrade[p.Instrument] {
			continue
		}
		switch {
		case (p.Type == model.Buy || p.Type == model.Sell) && p.Name != "":
			names[p.Instrument], fromTrade[p.Instrument] = p.Name, true
		case p.Ticker != "":
			names[p.Instrument] = p.Ticker
		case names[p.Instrument] == "":
			names[p.Instrument] = p.Name
		}
	}
	return names
}

// own is the sink's own instrument for an activity: the connection's fees
// and interest, its contracts' results, or an instrument Ghostfolio has no
// prices for, priced as the broker valued it.
func own(connection, base string, p planned, name string, prices []store.SinkPrice) assetProfile {
	switch p.Own {
	case ownFees:
		return assetProfile{Symbol: uuid.NewSHA1(namespace, []byte(connection+":fees")).String(), DataSource: "MANUAL",
			Currency: base, Name: connection + ": fees and interest", MarketData: []marketPrice{}}
	case ownCFD:
		return assetProfile{Symbol: uuid.NewSHA1(namespace, []byte(connection+":cfd")).String(), DataSource: "MANUAL",
			Currency: base, Name: connection + ": results of CFDs and options", MarketData: []marketPrice{}}
	}
	currency := p.InstrumentCurrency
	if currency == "" {
		currency = p.Currency
	}
	prof := assetProfile{Symbol: uuid.NewSHA1(namespace, []byte("instrument:"+p.Instrument)).String(), DataSource: "MANUAL",
		Currency: currency, Name: name, MarketData: []marketPrice{}}
	for _, mp := range prices {
		if mp.Currency == currency {
			prof.MarketData = append(prof.MarketData, marketPrice{Date: mp.Day + "T00:00:00.000Z", MarketPrice: json.Number(mp.Price)})
		}
	}
	return prof
}

// hash says what an activity says, without its comment and account.
func hash(x activity) string {
	x.Comment, x.AccountID, x.ID = "", "", ""
	b, _ := json.Marshal(x)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

// profilesOf lists the sink's own instruments a batch uses.
func profilesOf(batch []activity, profiles map[string]assetProfile) []assetProfile {
	seen := map[string]bool{}
	out := []assetProfile{}
	for _, x := range batch {
		if p, ok := profiles[x.Symbol]; ok && !seen[x.Symbol] {
			seen[x.Symbol] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Symbol < out[j].Symbol })
	return out
}
