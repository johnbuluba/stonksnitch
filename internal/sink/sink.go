// Package sink pushes the figures to other tools: each kind of tool is a
// module that registers itself, and the runner calls the configured sinks
// on their schedule.
package sink

import (
	"context"
	"sort"
	"sync"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/store"
)

// Value is what one connection's accounts are worth together, in the base
// currency, and the account of the tool it goes to.
type Value struct {
	Connection string
	// To is the tool's account, as the configuration names it.
	To string
	// Day is the day of the value, YYYY-MM-DD.
	Day    string
	Amount decimal.Decimal
}

// Config is what a sink module is given: its settings and secrets from the
// configuration, and the base currency of the values.
type Config struct {
	Name         string
	Settings     map[string]string
	Secrets      map[string]string
	BaseCurrency string
}

// Result says what a push did.
type Result struct {
	// Written counts the values written; Unchanged those already there.
	Written, Unchanged int
}

// Sink is one kind of tool.
type Sink interface {
	// Kind is the name used in the configuration.
	Kind() string
	// Check says what is wrong with a configuration, before anything is
	// pushed; nil when it can be used.
	Check(cfg Config) error
	// Push writes the values. It tries every value and returns an error
	// naming the ones that failed.
	Push(ctx context.Context, cfg Config, values []Value) (Result, error)
}

// Account maps a connection to the tool's account it goes to.
type Account struct {
	Connection string
	// To is the tool's account, as the configuration names it.
	To string
}

// History is what a history sink reads: a connection's history, read at
// one moment, and whether the figures are being rebuilt.
type History interface {
	SinkHistory(ctx context.Context, connection string) (store.SinkHistory, error)
	Rebuilding(ctx context.Context) (bool, error)
}

// HistorySink is a kind of sink that copies the history of the accounts,
// not only their values; the runner calls PushHistory instead of Push.
type HistorySink interface {
	Sink
	// PushHistory brings the tool's accounts up to date with the history.
	// A run may stop part way: the next one carries on from what the tool
	// holds then.
	PushHistory(ctx context.Context, cfg Config, data History, accounts []Account) (Result, error)
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Sink{}
)

// Register adds a kind of sink; modules call it from init.
func Register(s Sink) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[s.Kind()]; dup {
		panic("sink: kind registered twice: " + s.Kind())
	}
	registry[s.Kind()] = s
}

// Get returns the sink of a kind.
func Get(kind string) (Sink, bool) {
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
