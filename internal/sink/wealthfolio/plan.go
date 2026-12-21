package wealthfolio

import (
	"regexp"
	"sort"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// Wealthfolio's activity types.
const (
	buy         = "BUY"
	sell        = "SELL"
	dividend    = "DIVIDEND"
	interest    = "INTEREST"
	deposit     = "DEPOSIT"
	withdrawal  = "WITHDRAWAL"
	transferIn  = "TRANSFER_IN"
	transferOut = "TRANSFER_OUT"
	fee         = "FEE"
	tax         = "TAX"
	credit      = "CREDIT"
)

// planned is one Wealthfolio activity, before its instrument is known to
// Wealthfolio.
type planned struct {
	// Key names the activity within its connection, the same on every run.
	Key  string
	Type string
	// Subtype refines a type, e.g. REFUND on a CREDIT.
	Subtype string
	// Instrument is the store's key of the instrument the activity is on;
	// empty for money alone. A contract (CFD) gets an instrument of its own,
	// apart from the shares of the same company.
	Instrument string
	ISIN       string
	Ticker     string
	// Market is the country of the listing; BrokerSymbol the symbol as the
	// broker spells it (VOD.L).
	Market       string
	BrokerSymbol string
	Name         string
	// Class is the stonksnitch asset class.
	Class string
	// InstrumentCurrency is what the instrument is quoted in, when known.
	InstrumentCurrency string
	// Date is in UTC, as 2006-01-02T15:04:05Z.
	Date     string
	Currency string
	// Quantity and UnitPrice are for activities on an instrument; Amount is
	// the money that moved, Fee the fee within it. All are magnitudes: the
	// type says which way the money went.
	Quantity, UnitPrice, Amount, Fee decimal.Decimal
	// External marks shares or money that came from or went outside the
	// account.
	External bool
	Copied   bool
	// Note says what the broker called the row.
	Note string
}

// plan is what a connection's history becomes, and the rows that were left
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

// pair reads a currency pair such as EUR.USD, USD/EUR or EURUSD.
var pair = regexp.MustCompile(`^([A-Z]{3})[./ ]?([A-Z]{3})$`)

// planHistory turns a connection's rows into Wealthfolio activities, one
// per row: Wealthfolio keeps the cash from the activities, so every row
// that moves money is sent, deposits and withdrawals included. A currency
// exchange is two activities, the money out of one currency and into the
// other. A trade's fee in another currency than the trade is a fee of its
// own.
func planHistory(rows []store.SinkRow) plan {
	p := plan{Skipped: map[string]int{}}
	add := func(a planned) { p.Activities = append(p.Activities, a) }
	// margin is the units each contract opened with, by account and
	// position, for its closing to sell.
	margin := map[string]decimal.Decimal{}
	for _, r := range rows {
		base := planned{Key: r.Account + ":" + r.ExternalID, Instrument: r.Instrument, ISIN: r.ISIN, Ticker: r.Ticker,
			Market: r.Market, BrokerSymbol: r.BrokerSymbol, Name: r.Name, Class: r.AssetClass, InstrumentCurrency: r.InstrumentCurrency, Date: r.Time,
			Currency: r.Currency, Copied: r.Copied, Note: r.BrokerType}
		if r.AssetClass == model.CFD && base.Instrument != "" {
			// A contract is not the shares: it must not add to their holding.
			base.Instrument = "cfd:" + base.Instrument
		}
		if base.Instrument == "" && (r.Type == model.Buy || r.Type == model.Sell) && r.Ticker != "" {
			// An option or a future the store keeps no instrument for: its
			// trades are on its ticker, whatever class each row says (an
			// expiry may come as a sale of class other, at nothing).
			base.Instrument = "ticker:" + r.Ticker
		}
		amount, hasAmount := num(r.Amount)
		qty, _ := num(r.Quantity)
		charged, _ := num(r.Fee)
		charged = charged.Abs()
		sameFee := r.FeeCurrency == "" || r.FeeCurrency == r.Currency
		// separateFee sends a fee the row's amount does not hold.
		separateFee := func() {
			if charged.IsZero() {
				return
			}
			f := base
			f.Key, f.Type, f.Instrument, f.Amount = base.Key+":fee", fee, "", charged
			if r.FeeCurrency != "" {
				f.Currency = r.FeeCurrency
			}
			add(f)
		}

		switch r.Type {
		case model.Buy, model.Sell:
			if base.Instrument == "" {
				p.Skipped["trade without instrument"]++
				continue
			}
			if qty.IsZero() {
				p.Skipped["trade without quantity"]++
				continue
			}
			value := amount.Abs()
			if !hasAmount {
				price, _ := num(r.Price)
				value = qty.Mul(price).Abs()
			}
			a := base
			a.Type, a.Quantity = r.Type, qty.Abs()
			if r.AssetClass == model.CFD {
				// The type is the contract's direction; the cash follows its
				// side: the margin goes out on opening and what is left
				// comes back on closing, for a short as for a long. Its
				// units are its margin, so that contracts with different
				// leverage on one instrument value a unit alike.
				a.Type = buy
				position := r.Account + ":" + strings.TrimSuffix(strings.TrimSuffix(r.ExternalID, ":open"), ":close")
				if !strings.HasSuffix(r.ExternalID, ":close") && value.IsPositive() {
					a.Quantity = value
					margin[position] = margin[position].Add(value)
				}
				if strings.HasSuffix(r.ExternalID, ":close") {
					a.Type = sell
					if units, ok := margin[position]; ok {
						a.Quantity = units
						delete(margin, position)
					}
					if amount.IsNegative() {
						// It lost more than its margin: the units go for
						// nothing, and the rest is a fee.
						loss := base
						loss.Key, loss.Type, loss.Instrument, loss.Amount = base.Key+":loss", fee, "", value
						add(loss)
						value = decimal.Zero
					}
				}
			}
			a.UnitPrice = value.DivRound(a.Quantity, 10)
			a.Amount = value
			if sameFee && !charged.IsZero() {
				// By the activity's side, not the broker's type: a short
				// contract opens as a sale and pays its fee all the same.
				a.Fee = charged
				if a.Type == buy {
					a.Amount = value.Add(charged)
				} else {
					a.Amount = value.Sub(charged)
				}
			}
			if a.Amount.IsNegative() {
				// The fee was more than the sale brought in.
				a.Amount = decimal.Zero
			}
			add(a)
			if !sameFee {
				separateFee()
			}
		case model.Dividend:
			a := base
			switch {
			case amount.IsZero():
				continue
			case amount.IsNegative():
				// What a short contract pays out.
				a.Type, a.Instrument = fee, ""
			default:
				a.Type = dividend
			}
			a.Amount = amount.Abs()
			add(a)
		case model.WHT:
			a := base
			a.Instrument = ""
			switch {
			case amount.IsZero():
				continue
			case amount.IsNegative():
				a.Type = tax
			default:
				a.Type, a.Subtype = credit, "REFUND"
			}
			a.Amount = amount.Abs()
			add(a)
		case model.Fee:
			a := base
			a.Instrument = ""
			switch {
			case amount.IsZero():
				continue
			case amount.IsNegative():
				a.Type = fee
			default:
				a.Type, a.Subtype = credit, "REFUND"
			}
			a.Amount = amount.Abs()
			add(a)
		case model.Interest:
			a := base
			a.Instrument = ""
			switch {
			case amount.IsZero():
				continue
			case amount.IsNegative():
				a.Type = fee
			default:
				a.Type = interest
			}
			a.Amount = amount.Abs()
			add(a)
		case model.Deposit, model.Withdrawal:
			if amount.IsZero() {
				continue
			}
			a := base
			a.Instrument, a.Type, a.Amount = "", deposit, amount.Abs()
			if r.Type == model.Withdrawal || amount.IsNegative() {
				a.Type = withdrawal
			}
			// A fee on moving money in or out (a currency conversion) is
			// not taken from the account's cash: the amount is what moved.
			if sameFee {
				a.Fee = charged
			}
			add(a)
		case model.FX:
			// One row: Amount in the row's currency, Quantity in the
			// pair's other one, the other way.
			m := pair.FindStringSubmatch(strings.ToUpper(r.Ticker))
			other := ""
			if m != nil {
				switch r.Currency {
				case m[2]:
					other = m[1]
				case m[1]:
					other = m[2]
				}
			}
			if other == "" || amount.IsZero() || qty.IsZero() {
				p.Skipped["exchange without both currencies"]++
				continue
			}
			from, to := base, base
			from.Instrument, to.Instrument = "", ""
			from.Type, to.Type = transferOut, transferIn
			from.Key, to.Key = base.Key+":out", base.Key+":in"
			if amount.IsNegative() {
				from.Amount, to.Amount, to.Currency = amount.Abs(), qty.Abs(), other
			} else {
				from.Amount, from.Currency, to.Amount = qty.Abs(), other, amount.Abs()
			}
			add(from)
			add(to)
			if !sameFee {
				separateFee()
			} else if !charged.IsZero() {
				f := base
				f.Key, f.Type, f.Instrument, f.Amount = base.Key+":fee", fee, "", charged
				add(f)
			}
		case model.Transfer, model.CorpAction:
			a := base
			a.External = true
			switch {
			case !qty.IsZero() && base.Instrument != "":
				// Shares in or out, at what they were moved at, or for
				// nothing: their cost comes with them.
				a.Type, a.Quantity = transferIn, qty.Abs()
				if qty.IsNegative() {
					a.Type = transferOut
				}
				price, _ := num(r.Price)
				if r.Type == model.CorpAction && !amount.IsZero() {
					// Money a corporate action pays or takes besides the
					// shares (a merger paid partly in cash) is the
					// account's own, apart from the shares.
					c := base
					c.Key, c.Instrument, c.Type, c.Amount = base.Key+":cash", "", credit, amount.Abs()
					if amount.IsNegative() {
						c.Type = fee
					}
					add(c)
				} else if hasAmount && !amount.IsZero() {
					price = amount.Abs().DivRound(qty.Abs(), 10)
				}
				a.UnitPrice = price.Abs()
			case !amount.IsZero():
				a.Instrument = ""
				a.Type = transferIn
				if amount.IsNegative() {
					a.Type = transferOut
				}
				if r.Type == model.CorpAction {
					// Money a corporate action pays or takes: the account's
					// own, not money brought in.
					a.External = false
					a.Type = credit
					if amount.IsNegative() {
						a.Type = fee
					}
				}
				a.Amount = amount.Abs()
			default:
				// No shares and no money moved.
				continue
			}
			if a.Instrument == "" && sameFee {
				// As for a deposit: the amount is what moved.
				a.Fee = charged
			}
			add(a)
			if a.Instrument != "" {
				separateFee()
			}
		default:
			p.Skipped["not understood ("+strings.ToLower(r.Type)+")"]++
		}
	}
	return p
}

// fillPrices gives the prices an instrument's own trades add to the daily
// prices: the value of one unit on each day it was bought or sold, where no
// daily price is known for that day. Shares handed out for nothing and sold
// before any snapshot saw them would otherwise have no price at all, and
// Wealthfolio leaves such days out of the total. The first price known also
// stands for the day the units arrived, when that is earlier.
func fillPrices(acts []planned, prices []store.SinkPrice) []store.SinkPrice {
	type day struct{ in, day string }
	have := make(map[day]bool, len(prices))
	first := map[string]store.SinkPrice{}
	earliest := func(p store.SinkPrice) {
		if f, ok := first[p.Instrument]; !ok || p.Day < f.Day {
			first[p.Instrument] = p
		}
	}
	for _, p := range prices {
		have[day{p.Instrument, p.Day}] = true
		earliest(p)
	}
	arrived := map[string]string{}
	var out []store.SinkPrice
	for _, a := range acts {
		if a.Instrument == "" || !a.Quantity.IsPositive() {
			continue
		}
		d := a.Date[:10]
		if f, ok := arrived[a.Instrument]; !ok || d < f {
			arrived[a.Instrument] = d
		}
		k := day{a.Instrument, d}
		if !have[k] && a.UnitPrice.IsPositive() {
			have[k] = true
			p := store.SinkPrice{Instrument: a.Instrument, Day: d, Price: a.UnitPrice.String(), Currency: a.Currency}
			out = append(out, p)
			earliest(p)
		}
	}
	for in, d := range arrived {
		if f, ok := first[in]; ok && d < f.Day && !have[day{in, d}] {
			f.Day = d
			out = append(out, f)
		}
	}
	sortPrices(out)
	return out
}

func sortPrices(ps []store.SinkPrice) {
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].Instrument != ps[j].Instrument {
			return ps[i].Instrument < ps[j].Instrument
		}
		return ps[i].Day < ps[j].Day
	})
}
