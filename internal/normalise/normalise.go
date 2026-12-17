// Package normalise turns stored raw documents into records, document by
// document, through the mapping of the broker each came from.
package normalise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// Version is the version of the mappings. Raising it makes every stored
// document be read again, which is how a corrected mapping reaches data
// that was already stored.
const Version = 3

// emptyGraceDays is how long an account that reports nothing is still
// shown as it last was. An empty answer is what a broker sends when its
// backend is down; an account that really was emptied keeps reporting
// nothing and is believed after these days.
const emptyGraceDays = 2

// lockName is the cross-process lock that keeps two processes (the
// service, and a command run by hand) from normalising at once.
const lockName = "stonksnitch:normalise"

// permanent marks a failure that reading the same document again would
// repeat: the document is recorded as unreadable. Anything else (the
// database being away) is retried on the next run.
type permanent struct{ error }

const metaVersion = "normalise_version"

// DB is the storage the runner needs; *store.Store implements it.
type DB interface {
	Unnormalised(ctx context.Context, version, limit int) ([]store.RawRef, error)
	GetRaw(ctx context.Context, id int64) (*store.RawDocument, error)
	ApplyRecords(ctx context.Context, connection string, rawID int64, version int, recs model.Records) error
	MarkNormaliseError(ctx context.Context, rawID int64, version int, errText string) error
	Instruments(ctx context.Context, connection string) (map[string]model.Instrument, error)
	HadHoldings(ctx context.Context, connection, account string, on time.Time, days int) (bool, error)
	LockConnection(ctx context.Context, name string) (unlock func(), ok bool, err error)
	Ping(ctx context.Context) error
	Meta(ctx context.Context, key string) (string, error)
	SetMeta(ctx context.Context, key, value string) error
	ResetDerived(ctx context.Context) error
	SetRebuilding(ctx context.Context, on bool) error
}

// Runner normalises what is pending. One run at a time.
type Runner struct {
	db    DB
	kinds map[string]string // connection name -> source kind
	log   *slog.Logger
	mu    sync.Mutex
}

// New returns a runner. kinds maps each configured connection to its kind.
func New(db DB, kinds map[string]string, log *slog.Logger) *Runner {
	return &Runner{db: db, kinds: kinds, log: log}
}

// Result says what a run did.
type Result struct {
	Documents int
	Failed    int
}

const batch = 200

// Run normalises every pending document. A document that cannot be read is
// recorded and skipped; it does not stop the others.
func (r *Runner) Run(ctx context.Context) (Result, error) { return r.run(ctx, false) }

func (r *Runner) run(ctx context.Context, reset bool) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	unlock, ok, err := r.db.LockConnection(ctx, lockName)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		r.log.Info("another process is normalising; leaving it to that one")
		return Result{}, nil
	}
	defer unlock()
	if reset {
		if err := r.reset(ctx); err != nil {
			return Result{}, err
		}
		r.log.Info("derived data emptied; reading every stored document again")
	}
	if err := r.ensureVersion(ctx); err != nil {
		return Result{}, err
	}
	// Whatever happens below, readers are told when the data is whole
	// again; if the run stops early the flag stays and the next run
	// clears it.
	defer func() {
		if ctx.Err() == nil {
			_ = r.db.SetRebuilding(context.WithoutCancel(ctx), false)
		}
	}()
	var res Result
	instruments := map[string]map[string]model.Instrument{}
	for {
		refs, err := r.db.Unnormalised(ctx, Version, batch)
		if err != nil {
			return res, err
		}
		if len(refs) == 0 {
			break
		}
		for _, ref := range refs {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			err := r.one(ctx, ref, instruments)
			if err == nil {
				res.Documents++
				continue
			}
			// Only a fault of the document itself is recorded against it.
			// When the database is the problem, stop: the document stays
			// due and the next run reads it.
			var fault permanent
			if !errors.As(err, &fault) {
				if perr := r.db.Ping(ctx); perr != nil || ctx.Err() != nil {
					return res, err
				}
			}
			res.Documents++
			res.Failed++
			r.log.Error("document could not be normalised", "raw_id", ref.ID, "connection", ref.Connection, "endpoint", ref.Endpoint, "err", err)
			if merr := r.db.MarkNormaliseError(ctx, ref.ID, Version, err.Error()); merr != nil {
				return res, merr
			}
		}
	}
	if res.Documents > 0 {
		r.log.Info("normalised", "documents", res.Documents, "failed", res.Failed)
	}
	return res, nil
}

// Rebuild throws the derived data away and makes it again from every
// stored document.
func (r *Runner) Rebuild(ctx context.Context) (Result, error) { return r.run(ctx, true) }

// reset empties the derived data and tells readers that what they see is
// incomplete until it has been made again.
func (r *Runner) reset(ctx context.Context) error {
	if err := r.db.SetRebuilding(ctx, true); err != nil {
		return err
	}
	return r.db.ResetDerived(ctx)
}

// ensureVersion empties the derived data when it was made by another
// version of the mappings.
func (r *Runner) ensureVersion(ctx context.Context) error {
	stored, err := r.db.Meta(ctx, metaVersion)
	if err != nil {
		return err
	}
	current := strconv.Itoa(Version)
	if stored == current {
		return nil
	}
	if stored != "" {
		r.log.Info("the mappings changed; rebuilding the derived data", "from", stored, "to", current)
		if err := r.reset(ctx); err != nil {
			return err
		}
	}
	return r.db.SetMeta(ctx, metaVersion, current)
}

func (r *Runner) one(ctx context.Context, ref store.RawRef, cache map[string]map[string]model.Instrument) error {
	kind, ok := r.kinds[ref.Connection]
	if !ok {
		return permanent{fmt.Errorf("connection %s is not configured any more", ref.Connection)}
	}
	src, ok := source.Get(kind)
	if !ok {
		return permanent{fmt.Errorf("unknown kind %s", kind)}
	}
	normaliser, ok := src.(source.Normaliser)
	if !ok {
		return permanent{fmt.Errorf("the %s source cannot normalise", kind)}
	}
	doc, err := r.db.GetRaw(ctx, ref.ID)
	if err != nil {
		return err
	}
	if doc == nil {
		return permanent{fmt.Errorf("the document is gone")}
	}
	known, ok := cache[ref.Connection]
	if !ok {
		if known, err = r.db.Instruments(ctx, ref.Connection); err != nil {
			return err
		}
		cache[ref.Connection] = known
	}
	env := source.Env{Instrument: func(id string) (model.Instrument, bool) { i, ok := known[id]; return i, ok }}
	// An answer that does not change is stored once; it speaks for the
	// day it was last received.
	seen := doc.LastSeenAt
	if seen.IsZero() {
		seen = doc.FetchedAt
	}
	recs, err := normalise(normaliser, source.Stored{
		ID: doc.ID, Connection: doc.Connection, Endpoint: doc.Endpoint, Content: doc.Content, Meta: doc.Meta, FetchedAt: seen,
	}, env)
	if err != nil {
		return permanent{err}
	}
	// An empty portfolio is also what a broker answers when its backend
	// is down. For an account that held something in the last days it is
	// not believed yet: that account keeps its last snapshot, the rest of
	// the document is used.
	for _, empty := range recs.Empty {
		had, err := r.db.HadHoldings(ctx, ref.Connection, empty.Account, empty.Date, emptyGraceDays)
		if err != nil {
			return err
		}
		if !had {
			continue
		}
		r.log.Warn("the broker reports an empty account that held something days ago; keeping the last snapshot for now",
			"raw_id", ref.ID, "connection", ref.Connection, "endpoint", ref.Endpoint)
		recs.Snapshots = without(recs.Snapshots, empty)
		totals := recs.Totals[:0]
		for _, t := range recs.Totals {
			if t.Account == empty.Account && t.Date.Equal(empty.Date) && t.Source == model.FromSnapshot && !t.Broker.Valid {
				continue // the sum of nothing, for the snapshot that is not used
			}
			totals = append(totals, t)
		}
		recs.Totals = totals
	}
	if err := r.db.ApplyRecords(ctx, ref.Connection, ref.ID, Version, recs); err != nil {
		return err
	}
	for _, i := range recs.Instruments {
		known[i.ExternalID] = i
	}
	if len(recs.Skipped) > 0 || recs.Unknown > 0 {
		r.log.Info("rows left out or not understood", "raw_id", ref.ID, "connection", ref.Connection, "endpoint", ref.Endpoint,
			"skipped", fmt.Sprint(recs.Skipped), "unknown", recs.Unknown)
	}
	return nil
}

func without(list []model.AccountDate, drop model.AccountDate) []model.AccountDate {
	kept := list[:0]
	for _, x := range list {
		if x.Account != drop.Account || !x.Date.Equal(drop.Date) {
			kept = append(kept, x)
		}
	}
	return kept
}

// normalise calls a mapping and turns a panic in it into an error.
func normalise(n source.Normaliser, doc source.Stored, env source.Env) (recs model.Records, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic in the mapping: %v", p)
		}
	}()
	return n.Normalise(doc, env)
}
