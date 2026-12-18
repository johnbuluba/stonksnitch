// Package returns works out the money-weighted return of an account: the
// one yearly rate at which every deposit, withdrawal and what is there now
// come out even (what spreadsheets call XIRR).
package returns

import (
	"math"
	"time"
)

// Flow is money that moved on a day, from the owner's side: what was paid
// in is negative, what came out (and what the account is worth at the end)
// positive.
type Flow struct {
	Day    time.Time
	Amount float64
}

// The rate is looked for between these: -99.99 % and +100,000 % a year.
const (
	lowest  = -0.9999
	highest = 1000.0
)

// npv is what the flows are worth on the first one's day, discounted at a
// yearly rate.
func npv(flows []Flow, rate float64) float64 {
	start := flows[0].Day
	sum := 0.0
	for _, f := range flows {
		years := f.Day.Sub(start).Hours() / 24 / 365
		sum += f.Amount / math.Pow(1+rate, years)
	}
	return sum
}

// Annual is the yearly rate that brings the flows to zero, or nil when there
// is none: no flows, flows all on one day, flows all of one sign, or a rate
// outside what is looked for. Flows must be in day order.
func Annual(flows []Flow) *float64 {
	if len(flows) < 2 || !flows[len(flows)-1].Day.After(flows[0].Day) {
		return nil
	}
	lo, hi := lowest, highest
	flo, fhi := npv(flows, lo), npv(flows, hi)
	if math.IsNaN(flo) || math.IsNaN(fhi) || flo*fhi > 0 {
		return nil
	}
	// Bisection: slower than Newton's method but it cannot wander off, and
	// 200 halvings are far below a millionth of a percent.
	for range 200 {
		mid := (lo + hi) / 2
		fmid := npv(flows, mid)
		if fmid == 0 || hi-lo < 1e-12 {
			lo, hi = mid, mid
			break
		}
		if (fmid > 0) == (flo > 0) {
			lo, flo = mid, fmid
		} else {
			hi = mid
		}
	}
	r := (lo + hi) / 2
	return &r
}
