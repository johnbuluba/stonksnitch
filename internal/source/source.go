// Package source defines what a broker module is, and gives every module the
// same read-only HTTP client and the same vocabulary for failures.
package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

// Field describes one setting or secret a source takes.
type Field struct {
	Name     string
	Required bool
	Help     string
}

// Schema lists the settings and secrets of a source.
type Schema struct {
	Settings []Field
	Secrets  []Field
}

// Connection is one configured login at a broker.
type Connection struct {
	Name     string
	Kind     string
	Settings map[string]string
	Secrets  map[string]string
}

// RawDocument is one broker response, exactly as received.
type RawDocument struct {
	Endpoint    string // the source's label for where it came from, e.g. "positions"
	AccountID   string
	ContentType string
	PeriodStart *time.Time
	PeriodEnd   *time.Time
	Content     []byte
	Meta        map[string]string
}

// RawStore is where a source puts what it fetched.
type RawStore interface {
	// Add stores a document and reports whether it was new.
	Add(ctx context.Context, doc RawDocument) (isNew bool, err error)
	// Has reports whether a document of that endpoint and exact period is stored.
	Has(ctx context.Context, endpoint string, periodStart, periodEnd time.Time) (bool, error)
	// EarliestStart is the first day any stored document of that endpoint
	// covers; false when none covers a period.
	EarliestStart(ctx context.Context, endpoint string) (time.Time, bool, error)
}

// Source is a broker module.
type Source interface {
	Kind() string
	// Name is the broker's name for people, e.g. "Interactive Brokers".
	Name() string
	Schema() Schema
	// Collect fetches everything since `since` (the zero time on the first
	// run) and adds it to st. It must only read from the broker.
	Collect(ctx context.Context, conn Connection, since time.Time, st RawStore) error
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Source{}
)

// Register makes a source available under its kind. It panics on a
// duplicate: that is a programming error.
func Register(s Source) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[s.Kind()]; dup {
		panic("source: kind registered twice: " + s.Kind())
	}
	registry[s.Kind()] = s
}

// Get returns the source of a kind.
func Get(kind string) (Source, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	s, ok := registry[kind]
	return s, ok
}

// Kinds lists the registered kinds, sorted.
func Kinds() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	kinds := make([]string, 0, len(registry))
	for k := range registry {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds
}

// SettingKeyExpiresOn is a setting every connection accepts: the day the key
// expires at the broker. The engine reads it; sources ignore it.
const SettingKeyExpiresOn = "key_expires_on"

// Validate checks a connection against a source's schema.
func Validate(s Source, conn Connection) error {
	schema := s.Schema()
	if err := checkFields("setting", schema.Settings, conn.Settings, SettingKeyExpiresOn); err != nil {
		return err
	}
	return checkFields("secret", schema.Secrets, conn.Secrets)
}

func checkFields(what string, fields []Field, values map[string]string, alsoAllowed ...string) error {
	known := map[string]bool{}
	for _, name := range alsoAllowed {
		known[name] = true
	}
	for _, f := range fields {
		known[f.Name] = true
		if f.Required && values[f.Name] == "" {
			return fmt.Errorf("%s %s is required", what, f.Name)
		}
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !known[name] {
			return fmt.Errorf("unknown %s %s", what, name)
		}
	}
	return nil
}

// Class says what kind of failure a sync had, so that "the key expired" can
// be told apart from "the broker is down".
type Class string

const (
	ClassAuth        Class = "auth"         // key expired, revoked, invalid or IP-restricted
	ClassRateLimited Class = "rate_limited" // still throttled after the retries
	ClassUnavailable Class = "unavailable"  // network error, 5xx, broker says try later
	ClassBadResponse Class = "bad_response" // the answer is not what the API documents
	ClassConfig      Class = "config"       // a wrong setting, e.g. an unknown query id
	ClassInternal    Class = "internal"     // everything else, database errors and panics included
)

// Error is an error with a failure class.
type Error struct {
	Class Class
	Err   error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// Classify attaches a class to err. A nil err stays nil.
func Classify(class Class, err error) error {
	if err == nil {
		return nil
	}
	return &Error{Class: class, Err: err}
}

// Errorf is Classify(class, fmt.Errorf(format, args...)).
func Errorf(class Class, format string, args ...any) error {
	return &Error{Class: class, Err: fmt.Errorf(format, args...)}
}

// ClassOf returns the class of the first classified error in err's chain.
// Unclassified timeouts, cancellations and network errors are
// "unavailable"; anything else is "internal". A nil err has no class.
func ClassOf(err error) Class {
	if err == nil {
		return ""
	}
	var classified *Error
	if errors.As(err, &classified) {
		return classified.Class
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &netErr) {
		return ClassUnavailable
	}
	return ClassInternal
}

// ClassifyStatus maps an HTTP status that is not a success to a class.
func ClassifyStatus(status int) Class {
	switch {
	case status == 401 || status == 403:
		return ClassAuth
	case status == 429:
		return ClassRateLimited
	case status >= 500:
		return ClassUnavailable
	default:
		return ClassBadResponse
	}
}

// Observer is told about every broker request; the metrics implement it.
type Observer interface {
	// BrokerRequest reports one attempt. Status 0 means a network error.
	BrokerRequest(kind, method string, status int, d time.Duration)
	// BrokerRetry reports a retry and why: "429", "5xx" or "network".
	BrokerRetry(kind, reason string)
}

var (
	observerMu sync.RWMutex
	observer   Observer
)

// SetObserver sets the observer of all clients; nil removes it.
func SetObserver(o Observer) {
	observerMu.Lock()
	defer observerMu.Unlock()
	observer = o
}

func currentObserver() Observer {
	observerMu.RLock()
	defer observerMu.RUnlock()
	return observer
}

// Stored is a raw document as it comes back from the store.
type Stored struct {
	ID         int64
	Connection string
	Endpoint   string
	Content    []byte
	Meta       map[string]string
	FetchedAt  time.Time
}

// Env is what a normaliser may ask about beyond the document itself.
type Env struct {
	// Instrument looks up what the broker said about an instrument id.
	Instrument func(id string) (model.Instrument, bool)
	// InstrumentBySymbol looks the same up by the broker's symbol, in
	// upper case. It may be nil.
	InstrumentBySymbol func(symbol string) (model.Instrument, bool)
}

// Importer is implemented by a source that can also read a file its broker
// lets the owner download, for what the broker's interface does not give.
type Importer interface {
	// Import checks that content is such a file and returns it as the
	// document to store; Normalise is given it back like any other.
	Import(filename string, content []byte) (RawDocument, error)
}

// Normaliser is implemented by a source that can turn its raw documents
// into records. It must be a pure function of the document and Env, so
// that replaying the stored documents gives the same records again.
type Normaliser interface {
	Normalise(doc Stored, env Env) (model.Records, error)
}

// Dec parses an amount exactly as the broker wrote it. Empty text is zero.
func Dec(text string) (decimal.Decimal, error) {
	if text == "" {
		return decimal.Zero, nil
	}
	return decimal.NewFromString(text)
}

// NullDec is Dec for a value that may be absent.
func NullDec(text string) (decimal.NullDecimal, error) {
	if text == "" {
		return decimal.NullDecimal{}, nil
	}
	d, err := decimal.NewFromString(text)
	if err != nil {
		return decimal.NullDecimal{}, err
	}
	return decimal.NewNullDecimal(d), nil
}

// DecodeJSON decodes a document keeping every number exactly as written.
func DecodeJSON(content []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()
	return dec.Decode(into)
}

// Text returns a JSON value that is a string or a number as text, and ""
// for anything else. Brokers send the same field both ways.
func Text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

// Lookup finds a key in a JSON object ignoring case: brokers spell the
// same field positionID and positionId.
func Lookup(obj map[string]any, name string) any {
	if v, ok := obj[name]; ok {
		return v
	}
	for k, v := range obj {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return nil
}

// Need parses an amount that must be there: an absent or empty value is an
// error, not zero. A position read as worth nothing because the broker
// renamed a field would make a total silently wrong.
func Need(text string) (decimal.Decimal, error) {
	if text == "" {
		return decimal.Zero, errors.New("is missing")
	}
	return decimal.NewFromString(text)
}
