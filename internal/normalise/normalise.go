// Package normalise turns stored raw documents into records, document by
// document, through the mapping of the broker each came from.
package normalise

import (
	"context"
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
const Version = 1

const metaVersion = "normalise_version"

// DB is the storage the runner needs; *store.Store implements it.
type DB interface {
	Unnormalised(ctx context.Context, version, limit int) ([]store.RawRef, error)
	GetRaw(ctx context.Context, id int64) (*store.RawDocument, error)
	ApplyRecords(ctx context.Context, connection string, rawID int64, version int, recs model.Records) error
	MarkNormaliseError(ctx context.Context, rawID int64, version int, errText string) error
	Instruments(ctx context.Context, connection string) (map[string]model.Instrument, error)
	HadPositions(ctx context.Context, connection, account string, before time.Time) (bool, error)
	Meta(ctx context.Context, key string) (string, error)
	SetMeta(ctx context.Context, key, value string) error
	ResetDerived(ctx context.Context) error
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
func (r *Runner) Run(ctx context.Context) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureVersion(ctx); err != nil {
		return Result{}, err
	}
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
			res.Documents++
			if err := r.one(ctx, ref, instruments); err != nil {
				res.Failed++
				r.log.Error("document could not be normalised", "raw_id", ref.ID, "connection", ref.Connection, "endpoint", ref.Endpoint, "err", err)
				if merr := r.db.MarkNormaliseError(ctx, ref.ID, Version, err.Error()); merr != nil {
					return res, merr
				}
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
func (r *Runner) Rebuild(ctx context.Context) (Result, error) {
	r.mu.Lock()
	err := r.db.ResetDerived(ctx)
	r.mu.Unlock()
	if err != nil {
		return Result{}, err
	}
	r.log.Info("derived data emptied; reading every stored document again")
	return r.Run(ctx)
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
		if err := r.db.ResetDerived(ctx); err != nil {
			return err
		}
	}
	return r.db.SetMeta(ctx, metaVersion, current)
}

func (r *Runner) one(ctx context.Context, ref store.RawRef, cache map[string]map[string]model.Instrument) error {
	kind, ok := r.kinds[ref.Connection]
	if !ok {
		return fmt.Errorf("connection %s is not configured any more", ref.Connection)
	}
	src, ok := source.Get(kind)
	if !ok {
		return fmt.Errorf("unknown kind %s", kind)
	}
	normaliser, ok := src.(source.Normaliser)
	if !ok {
		return fmt.Errorf("the %s source cannot normalise", kind)
	}
	doc, err := r.db.GetRaw(ctx, ref.ID)
	if err != nil {
		return err
	}
	if doc == nil {
		return fmt.Errorf("the document is gone")
	}
	known, ok := cache[ref.Connection]
	if !ok {
		if known, err = r.db.Instruments(ctx, ref.Connection); err != nil {
			return err
		}
		cache[ref.Connection] = known
	}
	env := source.Env{Instrument: func(id string) (model.Instrument, bool) { i, ok := known[id]; return i, ok }}
	recs, err := normalise(normaliser, source.Stored{
		ID: doc.ID, Connection: doc.Connection, Endpoint: doc.Endpoint, Content: doc.Content, Meta: doc.Meta, FetchedAt: doc.FetchedAt,
	}, env)
	if err != nil {
		return err
	}
	// An empty portfolio is also what a broker answers when its backend
	// is down. For an account that held something before, it is not
	// believed: the last good snapshot stays.
	if recs.EmptySnapshot {
		for _, snap := range recs.Snapshots {
			had, err := r.db.HadPositions(ctx, ref.Connection, snap.Account, snap.Date)
			if err != nil {
				return err
			}
			if had {
				return fmt.Errorf("the broker reported an empty portfolio for %s, which held positions or cash before: not stored", snap.Account)
			}
		}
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

// normalise calls a mapping and turns a panic in it into an error.
func normalise(n source.Normaliser, doc source.Stored, env source.Env) (recs model.Records, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic in the mapping: %v", p)
		}
	}()
	return n.Normalise(doc, env)
}
