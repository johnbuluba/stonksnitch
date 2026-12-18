// Package ibkr reads Interactive Brokers accounts through the Flex Web
// Service: an Activity Flex Query the account owner defines once, fetched
// with a read-only token.
package ibkr

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata" // statement dates are New York's; the image has no zone files

	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

const (
	kind        = "ibkr"
	defaultBase = "https://ndcdyn.interactivebrokers.com/AccountManagement/FlexWebService"
	endpoint    = "flex"
	flexDate    = "20060102"

	// maxWindowDays is the longest period one Flex request may cover.
	maxWindowDays = 365
	// overlapDays are re-read on every sync: IBKR books corrections late.
	overlapDays = 7

	// IBKR allows about ten requests a minute per token.
	generatingWait  = 10 * time.Second
	generatingTries = 12
	throttledWait   = 10 * time.Second
	throttledTries  = 6
)

// Replaced in tests.
var (
	now   = time.Now
	sleep = source.Sleep
)

var newYork = mustZone("America/New_York")

func mustZone(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

func init() { source.Register(ibkr{}) }

type ibkr struct{}

func (ibkr) Kind() string { return kind }
func (ibkr) Name() string { return "Interactive Brokers" }

func (ibkr) Schema() source.Schema {
	return source.Schema{
		Settings: []source.Field{
			{Name: "query_id", Required: true, Help: "ID of the Activity Flex Query"},
			{Name: "opened_on", Help: "YYYY-MM-DD the account was opened; the history is read from there"},
			{Name: "base_url", Help: "Flex Web Service address, for testing"},
		},
		Secrets: []source.Field{{Name: "token", Required: true, Help: "Flex Web Service token"}},
	}
}

// window is an inclusive range of days.
type window struct{ from, to time.Time }

// windows splits what has to be read into requests of at most a year.
func windows(since time.Time, openedOn string, yesterday time.Time) ([]window, error) {
	var from time.Time
	switch {
	case !since.IsZero():
		from = dateOf(since.UTC()).AddDate(0, 0, -overlapDays)
	case openedOn != "":
		opened, err := time.Parse(time.DateOnly, openedOn)
		if err != nil {
			return nil, source.Errorf(source.ClassConfig, "setting opened_on %q is not a date like 2021-03-01", openedOn)
		}
		from = opened
	default:
		from = yesterday.AddDate(0, 0, -(maxWindowDays - 1))
	}
	if from.After(yesterday) {
		from = yesterday
	}
	var out []window
	for !from.After(yesterday) {
		to := from.AddDate(0, 0, maxWindowDays-1)
		if to.After(yesterday) {
			to = yesterday
		}
		out = append(out, window{from, to})
		from = to.AddDate(0, 0, 1)
	}
	return out, nil
}

// backfill is what lies between the day the account was opened and the
// oldest stored statement: opened_on set after the first sync, which read
// only the last year. Newest first, so that what is stored stays without a
// hole when a request fails half-way: the next sync goes on from there.
func backfill(ctx context.Context, st source.RawStore, openedOn string) ([]window, error) {
	opened, err := time.Parse(time.DateOnly, openedOn)
	if err != nil {
		return nil, source.Errorf(source.ClassConfig, "setting opened_on %q is not a date like 2021-03-01", openedOn)
	}
	oldest, ok, err := st.EarliestStart(ctx, endpoint)
	if err != nil || !ok {
		return nil, err
	}
	var out []window
	for to := oldest.AddDate(0, 0, -1); !to.Before(opened); {
		from := to.AddDate(0, 0, -(maxWindowDays - 1))
		if from.Before(opened) {
			from = opened
		}
		out = append(out, window{from, to})
		to = from.AddDate(0, 0, -1)
	}
	return out, nil
}

func dateOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func (ibkr) Collect(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error {
	token := conn.Secrets["token"]
	redact := logging.NewRedactor(token)
	base := conn.Settings["base_url"]
	if base == "" {
		base = defaultBase
	}
	basePath := ""
	if u, err := url.Parse(base); err == nil {
		basePath = strings.TrimSuffix(u.Path, "/")
	}
	client, err := source.NewClient(kind, base, []source.Rule{
		{Method: http.MethodGet, Path: basePath + "/SendRequest"},
		{Method: http.MethodGet, Path: basePath + "/GetStatement"},
	}, redact, nil)
	if err != nil {
		return err
	}
	client.SetSleep(sleep)

	// Reports are complete up to yesterday's close in New York.
	yesterday := dateOf(now().In(newYork)).AddDate(0, 0, -1)
	wins, err := windows(since, conn.Settings["opened_on"], yesterday)
	if err != nil {
		return err
	}
	if !since.IsZero() && conn.Settings["opened_on"] != "" {
		gap, err := backfill(ctx, st, conn.Settings["opened_on"])
		if err != nil {
			return err
		}
		wins = append(gap, wins...)
	}

	f := fetcher{client: client, token: token, redact: redact}
	added := 0
	for i, w := range wins {
		// A backfill that failed part-way is retried from the start; the
		// windows it already stored are complete and are not asked for
		// again. The last window ends yesterday and is always read.
		if i < len(wins)-1 {
			stored, err := st.Has(ctx, endpoint, w.from, w.to)
			if err != nil {
				return err
			}
			if stored {
				continue
			}
		}
		statement, err := f.statement(ctx, conn.Settings["query_id"], w)
		if err != nil {
			return err
		}
		from, to := w.from, w.to
		isNew, err := st.Add(ctx, source.RawDocument{
			Endpoint: endpoint, ContentType: "application/xml",
			PeriodStart: &from, PeriodEnd: &to, Content: statement,
		})
		if err != nil {
			return err
		}
		if isNew {
			added++
		}
	}
	logging.From(ctx).Info("fetched", "endpoint", endpoint, "documents", len(wins), "new", added)
	return nil
}

type fetcher struct {
	client *source.Client
	token  string
	redact *logging.Redactor
}

// envelope is what the service answers with instead of a statement.
type envelope struct {
	Status        string `xml:"Status"`
	ReferenceCode string `xml:"ReferenceCode"`
	ErrorCode     string `xml:"ErrorCode"`
	ErrorMessage  string `xml:"ErrorMessage"`
}

// statement asks for a report of one window and waits for it.
func (f fetcher) statement(ctx context.Context, queryID string, w window) ([]byte, error) {
	body, err := f.call(ctx, "/SendRequest", url.Values{
		"t": {f.token}, "q": {queryID}, "v": {"3"},
		"fd": {w.from.Format(flexDate)}, "td": {w.to.Format(flexDate)},
	})
	if err != nil {
		return nil, err
	}
	var env envelope
	if rootName(body) != "FlexStatementResponse" || xml.Unmarshal(body, &env) != nil || env.ReferenceCode == "" {
		return nil, source.Errorf(source.ClassBadResponse, "IBKR returned something that is not a Flex answer")
	}
	body, err = f.call(ctx, "/GetStatement", url.Values{"t": {f.token}, "q": {env.ReferenceCode}, "v": {"3"}})
	if err != nil {
		return nil, err
	}
	if rootName(body) != "FlexQueryResponse" {
		return nil, source.Errorf(source.ClassBadResponse, "IBKR returned something that is not a Flex statement")
	}
	return body, nil
}

// call makes one request, waiting while IBKR says the report is still being
// generated or that requests come too fast. It returns the body of a
// success: an envelope with a reference code, or a statement.
func (f fetcher) call(ctx context.Context, path string, query url.Values) ([]byte, error) {
	generating, throttled := 0, 0
	for {
		resp, err := f.client.Do(ctx, source.Request{Method: http.MethodGet, Path: path, Query: query})
		if err != nil {
			return nil, err
		}
		if resp.Status != http.StatusOK {
			return nil, source.Errorf(source.ClassifyStatus(resp.Status), "IBKR %s: HTTP %d", path, resp.Status)
		}
		root := rootName(resp.Body)
		if root == "" {
			what := "answer"
			if path == "/GetStatement" {
				what = "statement"
			}
			return nil, source.Errorf(source.ClassBadResponse, "IBKR returned something that is not a Flex %s", what)
		}
		if root != "FlexStatementResponse" {
			return resp.Body, nil
		}
		var env envelope
		if err := xml.Unmarshal(resp.Body, &env); err != nil {
			return nil, source.Errorf(source.ClassBadResponse, "IBKR returned something that is not a Flex answer")
		}
		if env.ErrorCode == "" {
			return resp.Body, nil
		}
		switch env.ErrorCode {
		case "1019":
			if generating++; generating > generatingTries {
				return nil, f.flexError(source.ClassUnavailable, env, "the statement was still being generated after two minutes")
			}
			if err := sleep(ctx, generatingWait); err != nil {
				return nil, source.Classify(source.ClassUnavailable, err)
			}
		case "1018":
			if throttled++; throttled > throttledTries {
				return nil, f.flexError(source.ClassRateLimited, env, "IBKR kept answering that requests come too fast")
			}
			if err := sleep(ctx, throttledWait); err != nil {
				return nil, source.Classify(source.ClassUnavailable, err)
			}
		default:
			class, hint := explain(env.ErrorCode)
			return nil, f.flexError(class, env, hint)
		}
	}
}

// explain maps a Flex error code to a failure class and what to do.
func explain(code string) (source.Class, string) {
	switch code {
	case "1012":
		return source.ClassAuth, "the Flex token has expired: generate a new one in the Client Portal"
	case "1015":
		return source.ClassAuth, "the Flex token is invalid: check that it was copied whole"
	case "1013":
		return source.ClassAuth, "the Flex token is restricted to other IP addresses"
	case "1011":
		return source.ClassAuth, "the Flex Web Service is not active for this account"
	case "1025":
		return source.ClassAuth, "IBKR blocked the token for a while after too many failed attempts"
	case "1014":
		return source.ClassConfig, "unknown query id: check it under Performance & Reports → Flex Queries"
	case "1010":
		return source.ClassConfig, "this is a legacy Flex Query: create an Activity Flex Query"
	case "1001", "1004", "1005", "1006", "1007", "1008", "1009", "1021":
		return source.ClassUnavailable, "IBKR cannot produce the statement right now; the next sync tries again"
	}
	return source.ClassBadResponse, ""
}

func (f fetcher) flexError(class source.Class, env envelope, hint string) error {
	msg := "IBKR Flex error " + env.ErrorCode + ": " + f.redact.String(strings.TrimSpace(env.ErrorMessage))
	if hint != "" {
		msg += " (" + hint + ")"
	}
	return source.Classify(class, errors.New(msg))
}

// rootName returns the name of an XML document's root element, or "" when
// the bytes are not one complete, well-formed XML document: a statement cut
// off half-way has a root element too.
func rootName(body []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(body))
	root, depth, closed := "", 0, false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				if root != "" {
					return "" // a second root element
				}
				root = t.Name.Local
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 0 {
				closed = true
			}
		}
	}
	if !closed {
		return ""
	}
	return root
}
