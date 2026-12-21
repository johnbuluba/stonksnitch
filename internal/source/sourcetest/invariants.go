package sourcetest

import (
	"fmt"
	"os"
	"reflect"
	"sort"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

// Strict also checks that every record names its account and currency,
// every position its side and a leverage of at least 1, and every
// transaction its time.
// No normaliser checks that the broker sent them, so a mangled document
// breaks these at once; they are left out unless STONKSNITCH_FUZZ_STRICT
// is set, so that fuzzing can look further.
var Strict = os.Getenv("STONKSNITCH_FUZZ_STRICT") != ""

// Check lists what in recs breaks a rule every normaliser's records keep,
// whatever the broker: what the model's own comments promise.
func Check(recs model.Records) []string {
	var bad []string
	add := func(format string, args ...any) { bad = append(bad, fmt.Sprintf(format, args...)) }
	named := func(account string, currencies ...string) bool {
		if !Strict {
			return true
		}
		for _, c := range currencies {
			if c == "" {
				return false
			}
		}
		return account != ""
	}
	midnight := func(t time.Time) bool {
		return (!Strict || !t.IsZero()) && t.Equal(model.Day(t)) && t.Location() == time.UTC
	}
	snapshots := map[model.AccountDate]bool{}
	for _, s := range recs.Snapshots {
		if !named(s.Account) || !midnight(s.Date) {
			add("snapshot %+v: no account or not a day", s)
		}
		snapshots[model.AccountDate{Account: s.Account, Date: s.Date}] = true
	}
	held := map[model.AccountDate]bool{}
	for _, p := range recs.Positions {
		ad := model.AccountDate{Account: p.Account, Date: p.Date}
		held[ad] = true
		switch {
		case !named(p.Account, p.Currency) || !midnight(p.Date):
			add("position %q: account %q, currency %q, date %v", p.Key, p.Account, p.Currency, p.Date)
		case !snapshots[ad]:
			add("position %q: its account-day %v is not among the snapshots", p.Key, ad)
		case Strict && p.Side != "long" && p.Side != "short":
			add("position %q: side %q", p.Key, p.Side)
		case Strict && p.Leverage < 1:
			add("position %q: leverage %d", p.Key, p.Leverage)
		case p.Form != model.FormAsset && p.Form != model.FormContract:
			add("position %q: form %q", p.Key, p.Form)
		}
	}
	for _, c := range recs.Cash {
		ad := model.AccountDate{Account: c.Account, Date: c.Date}
		held[ad] = true
		switch {
		case !named(c.Account, c.Currency) || !midnight(c.Date) || c.Bucket == "":
			add("cash %+v: no account, currency, bucket or day", c)
		case !snapshots[ad]:
			add("cash %+v: its account-day is not among the snapshots", c)
		}
	}
	for _, e := range recs.Empty {
		if !snapshots[e] {
			add("empty %+v is not a snapshot", e)
		}
		if held[e] {
			add("empty %+v has positions or cash", e)
		}
	}
	for _, t := range recs.Totals {
		if !named(t.Account, t.Currency) || !midnight(t.Date) {
			add("total %+v: no account, day or currency", t)
		}
		if !t.Broker.Valid && !t.Computed.Valid {
			add("total %+v: no figure at all", t)
		}
	}
	types := map[string]bool{model.Buy: true, model.Sell: true, model.Dividend: true, model.WHT: true, model.Fee: true, model.Interest: true,
		model.Deposit: true, model.Withdrawal: true, model.FX: true, model.CorpAction: true, model.Transfer: true, model.Other: true}
	for _, x := range recs.Transactions {
		switch {
		case !named(x.Account) || x.ExternalID == "":
			add("transaction %q: account %q", x.ExternalID, x.Account)
		case Strict && x.Time.IsZero():
			add("transaction %q: no time", x.ExternalID)
		case !types[x.Type]:
			add("transaction %q: type %q", x.ExternalID, x.Type)
		case x.Amount.Valid && !named(x.Account, x.Currency):
			add("transaction %q: an amount without a currency", x.ExternalID)
		}
	}
	return bad
}

// Twice normalises doc twice and reports any difference: a normaliser must
// be a pure function of the document and Env. Unless Strict, the order of
// transactions is not compared: they are stored by their id, and the IBKR
// normaliser reads corporate actions and transfers in map order.
func Twice(n source.Normaliser, doc source.Stored, env source.Env) (model.Records, string, error) {
	a, errA := n.Normalise(doc, env)
	b, errB := n.Normalise(doc, env)
	if fmt.Sprint(errA) != fmt.Sprint(errB) {
		return a, fmt.Sprintf("errors differ: %v / %v", errA, errB), errA
	}
	if Strict && !reflect.DeepEqual(a, b) || !reflect.DeepEqual(byID(a), byID(b)) {
		return a, fmt.Sprintf("records differ:\n%+v\n%+v", a, b), errA
	}
	return a, "", errA
}

func byID(r model.Records) model.Records {
	r.Transactions = append([]model.Transaction(nil), r.Transactions...)
	sort.SliceStable(r.Transactions, func(i, j int) bool { return r.Transactions[i].ExternalID < r.Transactions[j].ExternalID })
	return r
}

// Fetched is when the documents fuzzed were fetched.
var Fetched = time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)
