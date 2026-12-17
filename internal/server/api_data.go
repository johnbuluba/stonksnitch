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
}

// rebuildingHeader is set on data answers given while the derived data is
// being made again and is therefore incomplete.
const rebuildingHeader = "X-Stonksnitch-Rebuilding"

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
	rows, err := s.Data.Cash(r.Context(), asOf)
	if err != nil {
		s.fail(w, r, "reading cash failed", err)
		return
	}
	s.writeRows(w, r, rows)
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
	// Unpriced is set when some holdings are missing from the euro
	// figures because their currency has no ECB rate.
	Unpriced int
	// Rebuilding is set while the figures are being made again.
	Rebuilding bool
}

type pageAccount struct {
	Connection, Account, AsOf    string
	Positions                    int
	PositionsEUR, CashEUR, Total string
	Broker, Difference, DiffTone string
}

func (s *server) pageOverview(ctx context.Context) (*pageOverview, error) {
	rows, err := s.Data.Overview(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := &pageOverview{}
	out.Rebuilding, _ = s.Data.Rebuilding(ctx)
	sum := decimal.Zero
	for _, r := range rows {
		a := pageAccount{Connection: r.Connection, Account: r.Account, AsOf: r.Day, Positions: r.Positions,
			PositionsEUR: euro(r.PositionsEUR), CashEUR: euro(r.CashEUR), Total: euro(r.TotalEUR), Broker: "—", Difference: "—"}
		if r.TotalEUR != nil {
			if total, err := decimal.NewFromString(*r.TotalEUR); err == nil {
				sum = sum.Add(total)
			}
		}
		if r.BrokerTotalEUR != nil {
			a.Broker = money(*r.BrokerTotalEUR)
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
	return out, nil
}

// euro writes a euro figure, or a dash when it is not known.
func euro(text *string) string {
	if text == nil {
		return "—"
	}
	return money(*text)
}

// money writes a euro amount with thousands separators: 17545.51 -> 17,545.51.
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
