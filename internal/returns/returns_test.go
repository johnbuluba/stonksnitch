package returns

import (
	"math"
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func near(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("got no figure, want %.6f", want)
	}
	if math.Abs(*got-want) > 1e-6 {
		t.Fatalf("got %.8f, want %.8f", *got, want)
	}
}

func TestAnnualOneDepositGrowingTenPercentInAYear(t *testing.T) {
	r := Annual([]Flow{{Day: day("2024-01-01"), Amount: -100}, {Day: day("2024-12-31"), Amount: 110}})
	// 365 days from the first to the last day.
	near(t, r, 0.10)
}

func TestAnnualWithAWithdrawalHalfWay(t *testing.T) {
	// 1000 in, 500 out after half a year, 550 left a year after the start.
	// Solved by hand: the rate r with -1000 + 500/(1+r)^0.5 + 550/(1+r) = 0.
	flows := []Flow{
		{Day: day("2023-01-01"), Amount: -1000},
		{Day: day("2023-07-02"), Amount: 500},
		{Day: day("2024-01-01"), Amount: 550},
	}
	r := Annual(flows)
	if r == nil {
		t.Fatal("no figure")
	}
	// Whatever the rate, discounting at it must bring the flows to zero.
	if v := npv(flows, *r); math.Abs(v) > 1e-6 {
		t.Fatalf("flows discounted at %.6f come to %.8f, not 0", *r, v)
	}
	if *r < 0.06 || *r > 0.07 {
		t.Fatalf("rate %.6f, want about 6.5%%", *r)
	}
}

func TestAnnualALoss(t *testing.T) {
	near(t, Annual([]Flow{{Day: day("2024-01-01"), Amount: -100}, {Day: day("2024-12-31"), Amount: 80}}), -0.20)
}

func TestAnnualWithoutARootHasNoFigure(t *testing.T) {
	cases := map[string][]Flow{
		// Everything lost: no rate brings that to zero; the gain says it.
		"all lost":     {{Day: day("2024-01-01"), Amount: -100}, {Day: day("2024-12-31"), Amount: 0}},
		"all positive": {{Day: day("2024-01-01"), Amount: 100}, {Day: day("2024-12-31"), Amount: 50}},
		"no flows":     nil,
	}
	for name, flows := range cases {
		if r := Annual(flows); r != nil {
			t.Errorf("%s: got %v, want no figure", name, *r)
		}
	}
}

func TestAnnualSameDayFlowsHaveNoFigure(t *testing.T) {
	if r := Annual([]Flow{{Day: day("2024-01-01"), Amount: -100}, {Day: day("2024-01-01"), Amount: 110}}); r != nil {
		t.Fatalf("got %v, want no figure for a span of no time", *r)
	}
}
