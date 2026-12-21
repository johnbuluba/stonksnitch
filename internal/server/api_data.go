package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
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
	Transactions(ctx context.Context, f store.TransactionFilter) ([]store.TransactionRow, bool, error)
	NormaliseStats(ctx context.Context) (map[string]store.NormaliseStat, error)
	Rebuilding(ctx context.Context) (bool, error)
	Holdings(ctx context.Context) ([]store.HoldingRow, error)
	Allocation(ctx context.Context, by string) ([]store.AllocationRow, error)
	Changes(ctx context.Context) ([]store.ChangeRow, error)
	BaseCurrency(ctx context.Context) (string, error)
	BaseCurrencyHasRates(ctx context.Context) (bool, error)
	Movers(ctx context.Context, days int) ([]store.MoverRow, error)
	Returns(ctx context.Context) ([]store.ReturnRow, error)
}

const (
	// sessionCookie holds the token of a browser that logged in.
	sessionCookie = "stonksnitch_session"
	// defaultHistoryDays is the value-history range when none is asked for.
	defaultHistoryDays = 365
	maxTransactions    = 10000
)

// currencyCash is all the cash held in one currency, in that currency.
type currencyCash struct {
	Currency   string  `json:"currency"`
	Amount     string  `json:"amount"`
	AmountBase *string `json:"amount_base"`
	Brokers    string  `json:"brokers"`
}

// cashGroup is a currency's cash with where it is.
type cashGroup struct {
	currencyCash
	total, base decimal.Decimal
	priced      bool
	names       []string                   // the brokers, sorted
	at          map[string]decimal.Decimal // by broker
	copied      decimal.Decimal            // the part inside copied portfolios
}

// cashByCurrency adds the cash balances up by currency, each in its own
// currency: the largest in the base currency first, what has no value in it last.
func cashByCurrency(rows []store.CashRow) []*cashGroup {
	groups := map[string]*cashGroup{}
	var out []*cashGroup
	for _, r := range rows {
		amount, err := decimal.NewFromString(r.Amount)
		if err != nil {
			continue
		}
		g := groups[r.Currency]
		if g == nil {
			g = &cashGroup{currencyCash: currencyCash{Currency: r.Currency}, priced: true, at: map[string]decimal.Decimal{}}
			groups[r.Currency] = g
			out = append(out, g)
		}
		g.total = g.total.Add(amount)
		if _, seen := g.at[r.Connection]; !seen {
			g.names = append(g.names, r.Connection)
		}
		g.at[r.Connection] = g.at[r.Connection].Add(amount)
		if r.CopiedFrom != "" {
			g.copied = g.copied.Add(amount)
		}
		if value, err := decimal.NewFromString(deref(r.AmountBase)); r.AmountBase != nil && err == nil {
			g.base = g.base.Add(value)
		} else {
			g.priced = false
		}
	}
	for _, g := range out {
		sort.Strings(g.names)
		g.Amount, g.Brokers = g.total.String(), strings.Join(g.names, ", ")
		if g.priced {
			text := g.base.StringFixed(2)
			g.AmountBase = &text
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.priced != b.priced {
			return a.priced
		}
		if !a.base.Equal(b.base) {
			return a.base.GreaterThan(b.base)
		}
		return a.Currency < b.Currency
	})
	return out
}

func deref(text *string) string {
	if text == nil {
		return ""
	}
	return *text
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
// formula: text that starts like one (or with a tab or carriage return,
// which spreadsheets skip) gets a leading apostrophe. Numbers,
// negative ones included, are left as they are.
func csvCell(text string) string {
	if text == "" || !strings.ContainsRune("=+-@\t\r", rune(text[0])) || plainNumber.MatchString(text) {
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
	// Base is the code of the currency the figures are in.
	Base string
	// Unpriced is set when some holdings are missing from the base
	// figures because their currency has no ECB rate.
	Unpriced int
	// Rebuilding is set while the figures are being made again.
	Rebuilding bool
	// Changes is how the total moved; Holdings the largest holdings, with
	// MoreHoldings counting the rest; the two allocations split everything.
	Changes      []pageChange
	Movers       []pageMover
	Holdings     []pageHolding
	MoreHoldings int
	ByClass      []pageSlice
	ByBroker     []pageSlice
	// Cash is the cash in each currency, in that currency.
	Cash []pageCash
	// Returns is each account's return since its first deposit, and
	// ReturnsTotal the accounts with figures together.
	Returns      []pageReturn
	ReturnsTotal *pageReturn
}

// pageReturn is one row of returns; a row without figures has a note.
type pageReturn struct {
	Connection, Account, Since, Invested, Withdrawn, Value string
	Gain, GainTone, Annual, AnnualTone, Note               string
}

// pageReturnOf writes a row of returns for the page.
func pageReturnOf(r store.ReturnRow) pageReturn {
	p := pageReturn{Connection: r.Connection, Account: r.Account, Since: r.Since, Note: r.Note,
		Invested: figure(r.InvestedBase), Withdrawn: figure(r.WithdrawnBase), Value: figure(r.ValueBase), Gain: "—", Annual: "—"}
	if r.GainBase != nil {
		if d, err := decimal.NewFromString(*r.GainBase); err == nil {
			p.Gain, p.GainTone = signed(d, "", 2)
		}
	}
	if r.AnnualReturn != nil {
		if d, err := decimal.NewFromString(*r.AnnualReturn); err == nil {
			p.Annual, p.AnnualTone = signed(d.Mul(decimal.NewFromInt(100)), " %", 2)
		}
	}
	return p
}

// pageCash is one currency's cash: how much, what it is in the base currency, and at
// which brokers.
type pageCash struct{ Currency, Amount, Base, Where string }

// plain writes an amount of any currency with two decimals.
func plain(d decimal.Decimal) string {
	return strings.Replace(money(d.StringFixed(2)), "-", "−", 1)
}

type pageChange struct{ Label, Amount, Pct, Tone string }

type pageMover struct{ Symbol, Name, Brokers, Amount, Pct, Tone string }

// topMovers is how many gains and how many losses the page lists.
const topMovers = 3

type pageHolding struct {
	Symbol, Name, Class, Brokers, Value, Share string
	// Note warns that the brokers' descriptions were tied by a guess.
	Note  string
	Width int
}

type pageSlice struct {
	Name, Value, Share string
	Width              int
}

// topHoldings is how many holdings the page lists.
const topHoldings = 20

// percent writes a 0-to-1 share as a percentage and a bar width.
func percent(share *string) (string, int) {
	if share == nil {
		return "—", 0
	}
	d, err := decimal.NewFromString(*share)
	if err != nil {
		return "—", 0
	}
	pct := d.Mul(decimal.NewFromInt(100))
	// The width is in hundredths of a percent until scaled.
	return pct.StringFixed(1) + " %", int(d.Mul(decimal.NewFromInt(10000)).IntPart())
}

// scaled turns a share into a bar width in percent of the largest share.
func scaled(share, largest int) int {
	if largest <= 0 || share <= 0 {
		return 0
	}
	return max(1, min(100, (share*100+largest/2)/largest))
}

// signed writes an amount with its sign and says whether it is a gain.
func signed(d decimal.Decimal, suffix string, places int32) (string, string) {
	text := money(d.Abs().StringFixed(places)) + suffix
	switch {
	case d.IsPositive():
		return "+" + text, "ok"
	case d.IsNegative():
		return "−" + text, "bad"
	}
	return text, "idle"
}

// insights fills the parts of the overview beyond the account table. A part
// that cannot be read is left out; the table above it stands on its own.
func (s *server) insights(ctx context.Context, out *pageOverview) {
	log := logging.From(ctx)
	if rows, err := s.Data.Changes(ctx); err != nil {
		log.Error("status page: reading changes failed", "err", err)
	} else {
		for _, span := range []struct {
			label  string
			change func(store.ChangeRow) *string
		}{
			{"1 day", func(r store.ChangeRow) *string { return r.Change1D }},
			{"7 days", func(r store.ChangeRow) *string { return r.Change7D }},
			{"30 days", func(r store.ChangeRow) *string { return r.Change30D }},
		} {
			// Over the accounts that have a figure to compare with.
			sum, before, known := decimal.Zero, decimal.Zero, 0
			for _, r := range rows {
				c, total := span.change(r), r.TotalBase
				if c == nil || total == nil {
					continue
				}
				change, err1 := decimal.NewFromString(*c)
				now, err2 := decimal.NewFromString(*total)
				if err1 != nil || err2 != nil {
					continue
				}
				sum, before, known = sum.Add(change), before.Add(now.Sub(change)), known+1
			}
			if known == 0 {
				continue
			}
			amount, tone := signed(sum, "", 2)
			pc := pageChange{Label: span.label, Amount: amount, Tone: tone}
			if !before.IsZero() {
				pc.Pct, _ = signed(sum.Div(before).Mul(decimal.NewFromInt(100)), " %", 2)
			}
			if known < len(rows) {
				pc.Label += fmt.Sprintf(" (%d of %d accounts)", known, len(rows))
			}
			out.Changes = append(out.Changes, pc)
		}
	}
	if rows, err := s.Data.Movers(ctx, 1); err != nil {
		log.Error("status page: reading movers failed", "err", err)
	} else {
		// The rows come largest gain first: the gains from the top, the
		// losses from the bottom.
		mover := func(r store.MoverRow, sign int) (pageMover, bool) {
			if r.ValueChangeBase == nil {
				return pageMover{}, false
			}
			moved, err := decimal.NewFromString(*r.ValueChangeBase)
			if err != nil || moved.Sign() != sign {
				return pageMover{}, false
			}
			m := pageMover{Symbol: r.Symbol, Name: r.Name, Brokers: r.Brokers}
			m.Amount, m.Tone = signed(moved, "", 2)
			if r.PriceChange != nil {
				if pct, err := decimal.NewFromString(*r.PriceChange); err == nil {
					m.Pct, _ = signed(pct.Mul(decimal.NewFromInt(100)), " %", 2)
				}
			}
			return m, true
		}
		for i := 0; i < len(rows) && i < topMovers; i++ {
			if m, ok := mover(rows[i], 1); ok {
				out.Movers = append(out.Movers, m)
			}
		}
		var losses []pageMover
		for i := len(rows) - 1; i >= 0 && len(rows)-1-i < topMovers; i-- {
			if m, ok := mover(rows[i], -1); ok {
				losses = append(losses, m)
			}
		}
		slices.Reverse(losses)
		out.Movers = append(out.Movers, losses...)
	}
	if rows, err := s.Data.Returns(ctx); err != nil {
		log.Error("status page: reading returns failed", "err", err)
	} else {
		for _, r := range rows {
			if r.Connection == "" && r.Account == "" {
				t := pageReturnOf(r)
				out.ReturnsTotal = &t
				continue
			}
			out.Returns = append(out.Returns, pageReturnOf(r))
		}
	}
	if rows, err := s.Data.Holdings(ctx); err != nil {
		log.Error("status page: reading holdings failed", "err", err)
	} else {
		for i, h := range rows {
			if i == topHoldings {
				out.MoreHoldings = len(rows) - topHoldings
				break
			}
			share, width := percent(h.Share)
			row := pageHolding{Symbol: h.Symbol, Name: h.Name, Class: strings.ToLower(h.AssetClass),
				Brokers: h.Brokers, Value: figure(h.EquityBase), Share: share, Width: width}
			if h.MatchedBy == "ticker" {
				row.Note = "matched by ticker only"
			}
			out.Holdings = append(out.Holdings, row)
		}
	}
	// Bars compare the rows with each other: the largest fills the cell.
	if len(out.Holdings) > 0 {
		largest := out.Holdings[0].Width
		for i := range out.Holdings {
			out.Holdings[i].Width = scaled(out.Holdings[i].Width, largest)
		}
	}
	defer func() {
		for _, list := range []*[]pageSlice{&out.ByClass, &out.ByBroker} {
			if len(*list) == 0 {
				continue
			}
			largest := (*list)[0].Width
			for i := range *list {
				(*list)[i].Width = scaled((*list)[i].Width, largest)
			}
		}
	}()
	for by, into := range map[string]*[]pageSlice{"asset_class": &out.ByClass, "broker": &out.ByBroker} {
		rows, err := s.Data.Allocation(ctx, by)
		if err != nil {
			log.Error("status page: reading the allocation failed", "by", by, "err", err)
			continue
		}
		for _, a := range rows {
			share, width := percent(a.Share)
			*into = append(*into, pageSlice{Name: strings.ToLower(a.Bucket), Value: figure(a.ValueBase), Share: share, Width: width})
		}
	}
}

type pageAccount struct {
	Connection, Account, AsOf      string
	Positions                      int
	PositionsBase, CashBase, Total string
	Broker, Difference, DiffTone   string
}

func (s *server) pageOverview(ctx context.Context) (*pageOverview, error) {
	rows, err := s.Data.Overview(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := &pageOverview{}
	if out.Base, err = s.Data.BaseCurrency(ctx); err != nil {
		return nil, err
	}
	out.Rebuilding, _ = s.Data.Rebuilding(ctx)
	sum := decimal.Zero
	for _, r := range rows {
		a := pageAccount{Connection: r.Connection, Account: r.Account, AsOf: r.Day, Positions: r.Positions,
			PositionsBase: figure(r.PositionsBase), CashBase: figure(r.CashBase), Total: figure(r.TotalBase), Broker: "—", Difference: "—"}
		if r.TotalBase != nil {
			if total, err := decimal.NewFromString(*r.TotalBase); err == nil {
				sum = sum.Add(total)
			}
		}
		if r.BrokerTotalBase != nil {
			a.Broker = money(*r.BrokerTotalBase)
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
	if cash, err := s.Data.Cash(ctx, nil); err != nil {
		logging.From(ctx).Error("status page: reading cash failed", "err", err)
	} else {
		for _, g := range cashByCurrency(cash) {
			if g.total.IsZero() {
				continue
			}
			var where []string
			for _, name := range g.names {
				where = append(where, name+" "+plain(g.at[name]))
			}
			c := pageCash{Currency: g.Currency, Amount: plain(g.total), Base: figure(g.AmountBase), Where: strings.Join(where, " · ")}
			if !g.copied.IsZero() {
				c.Where += "; of which " + plain(g.copied) + " in copied portfolios"
			}
			out.Cash = append(out.Cash, c)
		}
	}
	s.insights(ctx, out)
	return out, nil
}

// figure writes a figure in the base currency, or a dash when it is not known.
func figure(text *string) string {
	if text == nil {
		return "—"
	}
	return money(*text)
}

// money writes an amount with thousands separators: 17545.51 -> 17,545.51.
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
