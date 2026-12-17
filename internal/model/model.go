// Package model is what stonksnitch makes of the brokers' answers: the same
// few record types whatever the broker.
package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// Transaction types.
const (
	Buy        = "BUY"
	Sell       = "SELL"
	Dividend   = "DIVIDEND"
	WHT        = "WHT" // tax withheld on income
	Fee        = "FEE"
	Interest   = "INTEREST"
	Deposit    = "DEPOSIT"
	Withdrawal = "WITHDRAWAL"
	FX         = "FX"
	CorpAction = "CORP_ACTION"
	Transfer   = "TRANSFER"
	Other      = "OTHER" // kept as the broker sent it, not understood
)

// Asset classes.
const (
	Stock      = "STOCK"
	ETF        = "ETF"
	Bond       = "BOND"
	Option     = "OPTION"
	Future     = "FUTURE"
	CFD        = "CFD"
	Crypto     = "CRYPTO"
	Currency   = "FX"
	Commodity  = "COMMODITY"
	Index      = "INDEX"
	OtherAsset = "OTHER"
)

// Sources of an account total.
const (
	FromSnapshot = "snapshot" // the broker's figure beside today's positions
	FromHistory  = "history"  // from the broker's own value history
	FromReport   = "report"   // from a periodic broker report
)

// BucketAvailable is the cash an account can use; cash sitting uninvested
// inside a copy has the bucket "copy:<trader>".
const BucketAvailable = "available"

// Position is one holding on one day, valued by the broker.
type Position struct {
	Account    string
	Date       time.Time
	Key        string // unique within the account and day
	Symbol     string
	ISIN       string
	Name       string
	AssetClass string
	Quantity   decimal.Decimal
	Price      decimal.Decimal
	Currency   string
	// Equity is what the position adds to the account's worth; Exposure
	// is its notional size. They differ for leveraged positions. Totals
	// sum Equity, never Exposure.
	Equity        decimal.Decimal
	Exposure      decimal.Decimal
	Cost          decimal.NullDecimal
	UnrealisedPnL decimal.NullDecimal
	Leverage      int
	Side          string // "long" or "short"
	CopiedFrom    string // the copied trader, for positions held through a copy
}

// Cash is a cash balance of an account in one currency on one day.
type Cash struct {
	Account    string
	Date       time.Time
	Currency   string
	Bucket     string
	CopiedFrom string
	Amount     decimal.Decimal
}

// Total is what an account is worth on one day, in one currency: the
// broker's own figure, and the sum of what stonksnitch read (positions'
// equity plus cash) when it can be expressed in that currency.
type Total struct {
	Account  string
	Date     time.Time
	Currency string
	Broker   decimal.NullDecimal
	Computed decimal.NullDecimal
	Source   string
}

// Transaction is one dated movement.
type Transaction struct {
	Account     string
	ExternalID  string
	Time        time.Time
	Type        string
	BrokerType  string // the broker's own label
	AssetClass  string
	Symbol      string
	ISIN        string
	Name        string
	Quantity    decimal.NullDecimal
	Price       decimal.NullDecimal
	Currency    string
	Amount      decimal.NullDecimal // cash effect, negative when money leaves
	Fee         decimal.NullDecimal
	FeeCurrency string
	Copied      bool // made through a copy
}

// Instrument is a broker's description of something tradable, for brokers
// whose positions only carry an id.
type Instrument struct {
	ExternalID string
	Symbol     string
	Name       string
	Type       string
}

// AccountDate names one account's snapshot of one day.
type AccountDate struct {
	Account string
	Date    time.Time
}

// Records is everything one raw document yields.
type Records struct {
	// Snapshots lists the account-days whose positions and cash this
	// document describes completely: what was stored for them before is
	// replaced. A document without positions or cash lists none.
	Snapshots    []AccountDate
	Positions    []Position
	Cash         []Cash
	Totals       []Total
	Transactions []Transaction
	Instruments  []Instrument
	// Empty lists the snapshots that hold no position and no cash at all,
	// which is also what a broker answers when its backend is down. The
	// caller decides, account by account, whether to believe it.
	Empty []AccountDate
	// Skipped counts rows left out on purpose, by the broker's label.
	Skipped map[string]int
	// Unknown counts rows kept as OTHER because their type is not known.
	Unknown int
}

// Day returns the date of t, at midnight UTC.
func Day(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Skip counts a row left out on purpose.
func (r *Records) Skip(label string) {
	if r.Skipped == nil {
		r.Skipped = map[string]int{}
	}
	r.Skipped[label]++
}
