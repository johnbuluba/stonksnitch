// Package actual pushes each connection's value to an off-budget account
// of Actual Budget, through actual-http-api (Actual itself has no HTTP API).
//
// Every run reads the account's balance and makes it equal to the value
// with one row per day: the day's row is created the first time and
// corrected after that, so running often adds nothing.
package actual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/sink"
)

func init() { sink.Register(Actual{}) }

// Actual is the sink for Actual Budget.
type Actual struct{}

// Kind implements sink.Sink.
func (Actual) Kind() string { return "actual" }

// Check implements sink.Sink.
func (Actual) Check(cfg sink.Config) error {
	var missing []string
	for _, name := range []string{"url", "budget_sync_id"} {
		if strings.TrimSpace(cfg.Settings[name]) == "" {
			missing = append(missing, "setting "+name)
		}
	}
	if cfg.Secrets["api_key"] == "" {
		missing = append(missing, "secret api_key")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: required", strings.Join(missing, ", "))
	}
	if u, err := url.Parse(cfg.Settings["url"]); err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("setting url: %q is not a URL such as http://actual-http-api:5007", cfg.Settings["url"])
	}
	return nil
}

type account struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	OffBudget bool   `json:"offbudget"`
	Closed    bool   `json:"closed"`
}

type transaction struct {
	ID         string `json:"id,omitempty"`
	Account    string `json:"account,omitempty"`
	Date       string `json:"date,omitempty"`
	Amount     int64  `json:"amount"`
	PayeeName  string `json:"payee_name,omitempty"`
	Notes      string `json:"notes,omitempty"`
	ImportedID string `json:"imported_id,omitempty"`
	Cleared    bool   `json:"cleared,omitempty"`
}

// payee is the payee of every row the sink writes.
const payee = "stonksnitch"

type client struct {
	http   *http.Client
	base   string
	key    string
	e2e    string
	budget string
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/v1/budgets/"+url.PathEscape(c.budget)+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", c.key)
	if c.e2e != "" {
		req.Header.Set("budget-encryption-password", c.e2e)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		text := strings.TrimSpace(string(data))
		if len(text) > 300 {
			text = text[:300] + "…"
		}
		return fmt.Errorf("%s %s: actual-http-api answered %d: %s", method, path, resp.StatusCode, text)
	}
	if out == nil {
		return nil
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("%s %s: the answer is not JSON: %w", method, path, err)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("%s %s: unexpected answer: %w", method, path, err)
	}
	return nil
}

// Push implements sink.Sink.
func (a Actual) Push(ctx context.Context, cfg sink.Config, values []sink.Value) (sink.Result, error) {
	var res sink.Result
	if err := a.Check(cfg); err != nil {
		return res, err
	}
	c := &client{http: &http.Client{Timeout: 60 * time.Second}, base: strings.TrimRight(cfg.Settings["url"], "/"),
		key: cfg.Secrets["api_key"], e2e: cfg.Secrets["encryption_password"], budget: cfg.Settings["budget_sync_id"]}
	var accounts []account
	if err := c.do(ctx, http.MethodGet, "/accounts", nil, &accounts); err != nil {
		return res, err
	}
	var errs []error
	for _, v := range values {
		written, err := c.push(ctx, cfg.Name, accounts, v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", v.Connection, err))
		case written:
			res.Written++
		default:
			res.Unchanged++
		}
	}
	return res, errors.Join(errs...)
}

// target finds the account a value goes to, by id or else by name, and
// refuses one that the sink must not write to.
func target(accounts []account, to string) (account, error) {
	var found []account
	for _, a := range accounts {
		if a.ID == to {
			found = []account{a}
			break
		}
		if a.Name == to {
			found = append(found, a)
		}
	}
	switch {
	case len(found) == 0:
		return account{}, fmt.Errorf("there is no account %q in the budget", to)
	case len(found) > 1:
		return account{}, fmt.Errorf("%d accounts are called %q: use the account's id", len(found), to)
	case !found[0].OffBudget:
		// Its rows would count as spending in the budget.
		return account{}, fmt.Errorf("account %q is on budget: only off-budget accounts are written to", to)
	case found[0].Closed:
		return account{}, fmt.Errorf("account %q is closed", to)
	}
	return found[0], nil
}

// push makes the account's balance equal to the value, and says whether it
// wrote anything.
func (c *client) push(ctx context.Context, sinkName string, accounts []account, v sink.Value) (bool, error) {
	acct, err := target(accounts, v.To)
	if err != nil {
		return false, err
	}
	want := v.Amount.Round(2).Shift(2).IntPart()
	path := "/accounts/" + url.PathEscape(acct.ID)
	// The balance as of the value's day, that day's rows included: rows
	// dated later are not part of what the value is compared with.
	var balance int64
	if err := c.do(ctx, http.MethodGet, path+"/balance?"+url.Values{"cutoff_date": {v.Day}}.Encode(), nil, &balance); err != nil {
		return false, err
	}
	diff := want - balance
	if diff == 0 {
		return false, nil
	}
	id := "stonksnitch:" + sinkName + ":" + v.Connection + ":" + v.Day
	var rows []transaction
	q := url.Values{"since_date": {v.Day}, "until_date": {v.Day}}
	if err := c.do(ctx, http.MethodGet, path+"/transactions?"+q.Encode(), nil, &rows); err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.ImportedID == id {
			body := map[string]any{"transaction": map[string]any{"amount": row.Amount + diff}}
			return true, c.do(ctx, http.MethodPatch, "/transactions/"+url.PathEscape(row.ID), body, nil)
		}
	}
	row := transaction{Account: acct.ID, Date: v.Day, Amount: diff, PayeeName: payee, ImportedID: id, Cleared: true,
		Notes: fmt.Sprintf("Value of %s on %s, from stonksnitch", v.Connection, v.Day)}
	return true, c.do(ctx, http.MethodPost, path+"/transactions", map[string]any{"transaction": row}, nil)
}
