package ghostfolio

import (
	"sort"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// The sink's own instruments, one of each per connection: what the account
// pays and earns outside its holdings, and the results of closed contracts.
const (
	ownFees = "fees"
	ownCFD  = "cfd"
)

// planned is one Ghostfolio activity, before its instrument has a
// Ghostfolio symbol.
type planned struct {
	// Key names the activity within its connection, the same on every run.
	Key  string
	Type string
	// Instrument is the store's key of the instrument, or empty when Own
	// says which of the sink's own instruments the activity is on.
	Instrument, Own    string
	ISIN, Ticker, Name string
	// InstrumentCurrency is what the instrument is quoted in, when known.
	InstrumentCurrency string
	Account            string
	// Date is in UTC, as 2006-01-02T15:04:05Z.
	Date     string
	Currency string
	// Quantity, UnitPrice and Fee are in Ghostfolio's terms: the value of
	// an activity is Quantity × UnitPrice, in Currency; Fee is never
	// negative.
	Quantity, UnitPrice, Fee decimal.Decimal
	Copied                   bool
}

// plan is what a connection's history becomes, and how many rows were left
// out, by reason.
type plan struct {
	Activities []planned
	Skipped    map[string]int
}

func num(p *string) (decimal.Decimal, bool) {
	if p == nil {
		return decimal.Zero, false
	}
	d, err := decimal.NewFromString(*p)
	return d, err == nil
}

// fee is the row's fee when it is in the row's currency: Ghostfolio takes a
// fee in the activity's currency only.
func fee(r store.SinkRow) (decimal.Decimal, bool) {
	f, ok := num(r.Fee)
	if !ok || f.IsZero() {
		return decimal.Zero, true
	}
	if r.FeeCurrency != "" && r.FeeCurrency != r.Currency {
		return decimal.Zero, false
	}
	return f.Abs(), true
}

// group gathers the rows that become one activity.
type group struct {
	planned
	// money is the value of the rows, positive; for a contract, its signed
	// result.
	money decimal.Decimal
	// opened and closed say whether a contract's two rows were seen.
	opened, closed bool
	// symbol is an option's symbol, which is still held while held says
	// so.
	symbol string
}

type planner struct {
	order  []string
	groups map[string]*group
	// dividend finds the dividend a tax row belongs to.
	dividend map[string]string
	skipped  map[string]int
}

func (p *planner) get(key string, r store.SinkRow, typ string) *group {
	if g, ok := p.groups[key]; ok {
		return g
	}
	g := &group{planned: planned{Key: key, Type: typ, Instrument: r.Instrument, ISIN: r.ISIN, Ticker: r.Ticker, Name: r.Name,
		InstrumentCurrency: r.InstrumentCurrency, Account: r.Account, Date: r.Time, Currency: r.Currency, Copied: r.Copied}}
	p.groups[key] = g
	p.order = append(p.order, key)
	return g
}

// key is the activity's key: the row's own, or, for what was done through
// a copy of another trader, one per account, kind, instrument, currency
// and day, which keeps Ghostfolio's activities to a number it can handle.
func key(r store.SinkRow, kind, inst string) string {
	if r.Copied {
		return r.Account + ":copy:" + kind + ":" + inst + ":" + r.Currency + ":" + r.Time[:10]
	}
	return r.Account + ":" + r.ExternalID
}

// own sends money in or out of the account that is not a holding: a fee,
// money back, interest, a contract's dividend. They are added up per day:
// one by one, an overnight fee of a few cents says nothing.
func (p *planner) own(r store.SinkRow, which string, amount decimal.Decimal) {
	if amount.IsZero() {
		return
	}
	typ := model.Interest
	if amount.IsNegative() {
		typ = model.Fee
	}
	k := key(r, which+":"+typ, "")
	if !r.Copied {
		k = r.Account + ":day:" + which + ":" + typ + ":" + r.Currency + ":" + r.Time[:10]
	}
	g := p.get(k, r, typ)
	g.Own, g.Instrument = which, ""
	if !r.Copied {
		g.Date = r.Time[:10] + "T00:00:00Z"
	}
	g.money = g.money.Add(amount.Abs())
}

// contract adds a row of a contract (CFD) position, whose rows share the
// position's id before the colon.
func (p *planner) contract(r store.SinkRow, amount decimal.Decimal) {
	id, side, _ := strings.Cut(r.ExternalID, ":")
	g := p.get(r.Account+":cfd:"+id, r, "")
	g.Own, g.Instrument = ownCFD, ""
	g.money = g.money.Add(amount)
	if f, _ := fee(r); !f.IsZero() {
		g.money = g.money.Sub(f)
	}
	switch side {
	case "open":
		g.opened = true
	case "close":
		g.closed, g.Date, g.Currency, g.Copied = true, r.Time, r.Currency, r.Copied
	}
}

// derivative adds a trade of an option or a future that has no instrument
// to merge with: like a contract, it becomes its result once it is no
// longer held, sold or expired.
func (p *planner) derivative(r store.SinkRow, amount decimal.Decimal) {
	g := p.get(r.Account+":option:"+r.Ticker, r, "")
	g.Own, g.Instrument, g.symbol = ownCFD, "", r.Ticker
	g.money = g.money.Add(amount)
	if f, _ := fee(r); !f.IsZero() {
		g.money = g.money.Sub(f)
	}
	g.opened, g.Date, g.Currency, g.Copied = true, r.Time, r.Currency, r.Copied
}

// planHistory turns a connection's rows into Ghostfolio activities; held
// names the symbols the connection holds now. Deposits, withdrawals,
// transfers and exchanges are left to the account's cash balance; a split
// needs nothing, as the brokers adjust the positions it touches.
func planHistory(held map[string]bool, rows []store.SinkRow) plan {
	p := &planner{groups: map[string]*group{}, dividend: map[string]string{}, skipped: map[string]int{}}
	var taxes []store.SinkRow
	for _, r := range rows {
		amount, hasAmount := num(r.Amount)
		switch r.Type {
		case model.Buy, model.Sell:
			if r.AssetClass == model.CFD {
				p.contract(r, amount)
				continue
			}
			qty, _ := num(r.Quantity)
			if r.Instrument == "" && (r.AssetClass == model.Option || r.AssetClass == model.Future) && r.Ticker != "" {
				p.derivative(r, amount)
				continue
			}
			if r.Instrument == "" {
				p.skipped["trade without instrument"]++
				continue
			}
			if qty.IsZero() {
				p.skipped["trade without quantity"]++
				continue
			}
			money := amount.Abs()
			if !hasAmount {
				price, _ := num(r.Price)
				money = qty.Mul(price).Abs()
			}
			f, ok := fee(r)
			if !ok {
				// Ghostfolio takes a trade's fee in the trade's currency:
				// one in another goes on its own.
				charged, _ := num(r.Fee)
				own := r
				own.ExternalID, own.Currency = r.ExternalID+":fee", r.FeeCurrency
				p.own(own, ownFees, charged.Abs().Neg())
			}
			g := p.get(key(r, r.Type, r.Instrument), r, r.Type)
			g.Quantity = g.Quantity.Add(qty.Abs())
			g.money = g.money.Add(money)
			g.Fee = g.Fee.Add(f)
		case model.Dividend:
			if r.AssetClass == model.CFD || r.Instrument == "" {
				p.own(r, ownCFD, amount)
				continue
			}
			if amount.IsNegative() {
				p.own(r, ownFees, amount)
				continue
			}
			k := key(r, model.Dividend, r.Instrument)
			g := p.get(k, r, model.Dividend)
			g.money = g.money.Add(amount)
			tk := taxKey(r)
			if _, seen := p.dividend[tk]; !seen {
				p.dividend[tk] = k
			}
		case model.WHT:
			taxes = append(taxes, r)
		case model.Fee, model.Interest:
			p.own(r, ownFees, amount)
		default:
			// In the cash balance, or no money moved.
		}
	}
	for _, r := range taxes {
		amount, _ := num(r.Amount)
		if k, ok := p.dividend[taxKey(r)]; ok {
			g := p.groups[k]
			g.Fee = g.Fee.Add(amount.Abs())
			continue
		}
		p.own(r, ownFees, amount)
	}

	// A closed contract becomes its result; those made through a copy are
	// added up per account, currency and day of closing.
	var keys []string
	for _, k := range p.order {
		g := p.groups[k]
		if g.Own != ownCFD || g.Type != "" {
			keys = append(keys, k)
			continue
		}
		switch {
		case g.symbol != "" && held[g.symbol]:
			p.skipped["open option"]++
			continue
		case g.symbol != "":
			// An option no longer held is over: its result is final.
		case !g.closed:
			p.skipped["open CFD"]++
			continue
		case !g.opened:
			p.skipped["CFD closed without its opening"]++
			continue
		}
		if !g.Copied {
			g.Type = "result"
			keys = append(keys, k)
			continue
		}
		dk := g.Account + ":copy:cfd:" + g.Currency + ":" + g.Date[:10]
		d, ok := p.groups[dk]
		if !ok {
			d = &group{planned: g.planned}
			d.Key, d.Type = dk, "result"
			p.groups[dk] = d
			keys = append(keys, dk)
		} else if g.Date < d.Date {
			d.Date = g.Date
		}
		d.money = d.money.Add(g.money)
	}

	out := plan{Skipped: p.skipped}
	for _, k := range keys {
		g := p.groups[k]
		a := g.planned
		switch a.Type {
		case "result":
			if g.money.IsZero() {
				continue
			}
			a.Type = model.Interest
			if g.money.IsNegative() {
				a.Type = model.Fee
			}
			g.money = g.money.Abs()
			fallthrough
		case model.Fee, model.Interest:
			if a.Type == model.Fee {
				a.Quantity, a.UnitPrice, a.Fee = decimal.Zero, decimal.Zero, g.money
			} else {
				a.Quantity, a.UnitPrice, a.Fee = decimal.NewFromInt(1), g.money, decimal.Zero
			}
		case model.Dividend:
			a.Quantity, a.UnitPrice = decimal.NewFromInt(1), g.money
		default:
			a.UnitPrice = g.money.DivRound(a.Quantity, 10)
		}
		a.Quantity, a.UnitPrice, a.Fee = a.Quantity.Round(10), a.UnitPrice.Round(10), a.Fee.Round(10)
		out.Activities = append(out.Activities, a)
	}
	sort.SliceStable(out.Activities, func(i, j int) bool {
		x, y := out.Activities[i], out.Activities[j]
		if x.Date != y.Date {
			return x.Date < y.Date
		}
		return x.Key < y.Key
	})
	return out
}

// taxKey matches a tax row to its dividend: same account, instrument, day
// and copy.
func taxKey(r store.SinkRow) string {
	copied := "own"
	if r.Copied {
		copied = "copy"
	}
	return r.Account + "|" + r.Instrument + "|" + r.Time[:10] + "|" + r.Currency + "|" + copied
}

// heldOf is the set of symbols a history says are held now.
func heldOf(h store.SinkHistory) map[string]bool {
	held := make(map[string]bool, len(h.Held))
	for _, s := range h.Held {
		held[s] = true
	}
	return held
}
