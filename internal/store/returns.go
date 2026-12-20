package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"github.com/uptrace/bun"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/returns"
)

// ReturnRow is what an account earned since its first deposit, or, with an
// empty connection and account, what all accounts with a figure earned
// together. Money paid in and taken out is deposits, withdrawals and
// transfers, each in the base currency at its own day's rate.
type ReturnRow struct {
	Connection string `json:"connection"`
	Account    string `json:"account"`
	// Since is the day of the first deposit; AsOf the day of the value.
	Since         string  `json:"since"`
	AsOf          string  `json:"as_of"`
	InvestedBase  *string `json:"invested_base"`
	WithdrawnBase *string `json:"withdrawn_base"`
	ValueBase     *string `json:"value_base"`
	// GainBase is the value plus what was taken out, less what was paid in.
	GainBase *string `json:"gain_base"`
	// AnnualReturn is the money-weighted return a year, as a fraction:
	// the one rate at which every payment and the value come out even.
	AnnualReturn *string `json:"annual_return"`
	// Note says why a figure is missing, or what the total leaves out.
	Note string `json:"note"`
}

// flowTypes are what moves money into or out of an account from outside.
var flowTypes = []string{model.Deposit, model.Withdrawal, model.Transfer}

type returnAccount struct {
	connection, account string
	flows               []returns.Flow
	invested, withdrawn decimal.Decimal
	since               time.Time
	unknownFlow         bool
	opensWithMoney      bool
	hasTransactions     bool
	asOf                time.Time
	value               *decimal.Decimal
	hasValue            bool
	// flowsKnownTo is the last day the deposits and withdrawals are known
	// for, when they come from files that cover a period (a statement);
	// zero when the broker reports them as they happen.
	flowsKnownTo time.Time
}

// flowsUnknownSince says, for an account whose deposits come from a file
// older than its value, that money paid in since counts as gain.
func (a *returnAccount) flowsUnknownSince() string {
	if a.flowsKnownTo.IsZero() || !a.flowsKnownTo.Before(a.asOf) {
		return ""
	}
	return "Deposits and withdrawals are known up to " + a.flowsKnownTo.Format(time.DateOnly) +
		", the end of the latest file they come from: any since count as gain until a newer one is imported."
}

func (a *returnAccount) name() string { return a.connection + "/" + a.account }

// Returns works out the total over the accounts that have a return, first,
// then every account's return since its first deposit. An account only has a figure
// when its history starts with money paid in: one whose first deposits
// were never read would count them as gain.
func (s *Store) Returns(ctx context.Context) ([]ReturnRow, error) {
	accounts := map[[2]string]*returnAccount{}
	get := func(conn, acct string) *returnAccount {
		k := [2]string{conn, acct}
		if accounts[k] == nil {
			accounts[k] = &returnAccount{connection: conn, account: acct}
		}
		return accounts[k]
	}

	var flows []struct {
		Connection string    `bun:"connection"`
		Account    string    `bun:"account_id"`
		Day        time.Time `bun:"day"`
		In         *string   `bun:"paid_in"`
		Out        *string   `bun:"taken_out"`
		Unknown    bool      `bun:"unknown"`
	}
	day := "(x.ts AT TIME ZONE 'UTC')::date"
	base := toBase("x.amount", "x.currency", day)
	err := s.db.NewRaw(`SELECT x.connection, x.account_id, `+day+` AS day,
			sum(`+base+`) FILTER (WHERE x.amount > 0)::text AS paid_in,
			(-sum(`+base+`) FILTER (WHERE x.amount < 0))::text AS taken_out,
			bool_or(x.amount IS NULL OR `+base+` IS NULL) AS unknown
		FROM transactions x
		WHERE x.type IN (?) AND x.connection IN `+configured+`
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, bun.List(flowTypes)).Scan(ctx, &flows)
	if err != nil {
		return nil, fmt.Errorf("store: returns: flows: %w", err)
	}
	for _, f := range flows {
		a := get(f.Connection, f.Account)
		if f.Unknown {
			a.unknownFlow = true
		}
		if a.since.IsZero() {
			a.since = f.Day
		}
		if f.In != nil {
			v := decimal.RequireFromString(*f.In)
			a.invested = a.invested.Add(v)
			a.flows = append(a.flows, returns.Flow{Day: f.Day, Amount: -v.InexactFloat64()})
		}
		if f.Out != nil {
			v := decimal.RequireFromString(*f.Out)
			a.withdrawn = a.withdrawn.Add(v)
			a.flows = append(a.flows, returns.Flow{Day: f.Day, Amount: v.InexactFloat64()})
		}
	}

	// Each account's first movement of any kind, a deposit first when
	// several share the moment.
	var firsts []struct {
		Connection string `bun:"connection"`
		Account    string `bun:"account_id"`
		PaidIn     bool   `bun:"paid_in"`
	}
	err = s.db.NewRaw(`SELECT DISTINCT ON (x.connection, x.account_id) x.connection, x.account_id,
			(x.type IN (?) AND x.amount > 0) AS paid_in
		FROM transactions x WHERE x.connection IN `+configured+`
		ORDER BY x.connection, x.account_id, x.ts, (x.type IN (?) AND x.amount > 0) DESC`,
		bun.List(flowTypes), bun.List(flowTypes)).Scan(ctx, &firsts)
	if err != nil {
		return nil, fmt.Errorf("store: returns: first movements: %w", err)
	}
	for _, f := range firsts {
		a := get(f.Connection, f.Account)
		a.hasTransactions, a.opensWithMoney = true, f.PaidIn
	}

	// Deposits read from files are known as far as the latest file of that
	// kind reaches; one from a broker's live answers is known to date.
	var known []struct {
		Connection string     `bun:"connection"`
		Account    string     `bun:"account_id"`
		Live       bool       `bun:"live"`
		To         *time.Time `bun:"known_to"`
	}
	err = s.db.NewRaw(`SELECT x.connection, x.account_id, bool_or(r.period_end IS NULL) AS live,
			max((SELECT max(r2.period_end) FROM raw_documents r2
				WHERE r2.connection = r.connection AND r2.endpoint = r.endpoint)) AS known_to
		FROM transactions x JOIN raw_documents r ON r.id = x.raw_id
		WHERE x.type IN (?) AND x.connection IN `+configured+`
		GROUP BY 1, 2`, bun.List(flowTypes)).Scan(ctx, &known)
	if err != nil {
		return nil, fmt.Errorf("store: returns: flows known to: %w", err)
	}
	for _, k := range known {
		if !k.Live && k.To != nil {
			get(k.Connection, k.Account).flowsKnownTo = k.To.UTC()
		}
	}

	// The latest day's value; an account not priced that day has none.
	var values []struct {
		Connection string    `bun:"connection"`
		Account    string    `bun:"account_id"`
		Day        time.Time `bun:"day"`
		Total      *string   `bun:"total_base"`
	}
	err = s.db.NewRaw(`SELECT DISTINCT ON (connection, account_id) connection, account_id, day, total_base::text AS total_base
		FROM portfolio_daily ORDER BY connection, account_id, day DESC`).Scan(ctx, &values)
	if err != nil {
		return nil, fmt.Errorf("store: returns: values: %w", err)
	}
	for _, v := range values {
		a := get(v.Connection, v.Account)
		a.asOf, a.hasValue = v.Day, true
		if v.Total != nil {
			d := decimal.RequireFromString(*v.Total)
			a.value = &d
		}
	}

	list := make([]*returnAccount, 0, len(accounts))
	for _, a := range accounts {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].name() < list[j].name() })

	rows := make([]ReturnRow, 0, len(list)+1)
	var (
		total                      []returns.Flow
		invested, withdrawn, value decimal.Decimal
		since, asOf                time.Time
		left                       []string
		counted                    int
		unknownSince               []string
	)
	for _, a := range list {
		row, ok := a.row()
		rows = append(rows, row)
		if !ok {
			left = append(left, a.name())
			continue
		}
		counted++
		if a.flowsUnknownSince() != "" {
			unknownSince = append(unknownSince, a.name()+" after "+a.flowsKnownTo.Format(time.DateOnly))
		}
		total = append(total, a.flows...)
		total = append(total, returns.Flow{Day: a.asOf, Amount: a.value.InexactFloat64()})
		invested, withdrawn, value = invested.Add(a.invested), withdrawn.Add(a.withdrawn), value.Add(*a.value)
		if since.IsZero() || a.since.Before(since) {
			since = a.since
		}
		if a.asOf.After(asOf) {
			asOf = a.asOf
		}
	}
	if counted == 0 {
		return rows, nil
	}
	sort.SliceStable(total, func(i, j int) bool { return total[i].Day.Before(total[j].Day) })
	t := figures(since, asOf, invested, withdrawn, value, total)
	if len(left) > 0 {
		t.Note = strings.TrimSpace(t.Note + " Leaves out " + strings.Join(left, ", ") + ".")
	}
	if len(unknownSince) > 0 {
		t.Note = strings.TrimSpace(t.Note + " Deposits are not known for " + strings.Join(unknownSince, ", ") + ": any made since count as gain.")
	}
	// The total comes first, as in the other endpoints.
	return append([]ReturnRow{t}, rows...), nil
}

// row is the account's figures, and whether it has them.
func (a *returnAccount) row() (ReturnRow, bool) {
	r := ReturnRow{Connection: a.connection, Account: a.account}
	if a.hasValue {
		r.AsOf = a.asOf.Format(time.DateOnly)
		r.ValueBase = money(a.value)
	}
	missing := ""
	switch {
	case !a.hasTransactions:
		missing = "No deposits are recorded."
	case !a.opensWithMoney:
		missing = "Its history does not start with money paid in: deposits before it were not read."
	case a.unknownFlow:
		missing = "A deposit or withdrawal has no exchange rate for its day."
	case !a.hasValue:
		missing = "It has no value yet."
	case a.value == nil:
		missing = "Its latest value is not priced."
	}
	if missing != "" {
		r.Note = missing
		if len(a.flows) > 0 && !a.unknownFlow {
			r.Since = a.since.Format(time.DateOnly)
			r.InvestedBase, r.WithdrawnBase = money(&a.invested), money(&a.withdrawn)
		}
		return r, false
	}
	flows := append(append([]returns.Flow{}, a.flows...), returns.Flow{Day: a.asOf, Amount: a.value.InexactFloat64()})
	f := figures(a.since, a.asOf, a.invested, a.withdrawn, *a.value, flows)
	f.Connection, f.Account = a.connection, a.account
	if note := a.flowsUnknownSince(); note != "" {
		f.Note = strings.TrimSpace(f.Note + " " + note)
	}
	return f, true
}

// figures is the row for flows that end in a value.
func figures(since, asOf time.Time, invested, withdrawn, value decimal.Decimal, flows []returns.Flow) ReturnRow {
	gain := value.Add(withdrawn).Sub(invested)
	r := ReturnRow{Since: since.Format(time.DateOnly), AsOf: asOf.Format(time.DateOnly),
		InvestedBase: money(&invested), WithdrawnBase: money(&withdrawn), ValueBase: money(&value), GainBase: money(&gain)}
	// A yearly rate from a few months is mostly noise.
	if asOf.Sub(since) < 365*24*time.Hour {
		r.Note = "Under a year since the first deposit: no yearly return."
		return r
	}
	if rate := returns.Annual(flows); rate != nil {
		s := decimal.NewFromFloat(*rate).StringFixed(4)
		r.AnnualReturn = &s
	}
	return r
}

func money(d *decimal.Decimal) *string {
	if d == nil {
		return nil
	}
	s := d.StringFixed(2)
	return &s
}

// ConnectionValue is what a connection's accounts are worth together on
// their latest days, in the base currency.
type ConnectionValue struct {
	Connection string `bun:"connection"`
	// Day is the latest of the accounts' days.
	Day string `bun:"day"`
	// ValueBase is empty when any account is not priced on its latest day.
	ValueBase *string `bun:"value_base"`
}

// ConnectionValues returns every configured connection's latest value.
func (s *Store) ConnectionValues(ctx context.Context) ([]ConnectionValue, error) {
	rows := []ConnectionValue{}
	err := s.db.NewRaw(`WITH latest AS (
			SELECT DISTINCT ON (connection, account_id) connection, account_id, day, total_base
			FROM portfolio_daily ORDER BY connection, account_id, day DESC)
		SELECT connection, max(day)::text AS day,
			CASE WHEN bool_and(total_base IS NOT NULL) THEN sum(total_base)::numeric(20, 2)::text END AS value_base
		FROM latest GROUP BY connection ORDER BY connection`).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: connection values: %w", err)
	}
	return rows, nil
}
