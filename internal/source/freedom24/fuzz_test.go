package freedom24

import (
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

var fuzzEndpoints = []string{"positions", "trades", "cashflows", "broker_report"}

// FuzzNormalise feeds answers, real-shaped and mangled, to the normaliser:
// it must never panic, must give the same records twice, and what it gives
// must keep the model's rules. which picks the endpoint, and whether the
// trades were asked for in the trading system's zone.
//
// Under STONKSNITCH_FUZZ_STRICT=1, the saved input in testdata/fuzz shows a
// position without "curr" (or "i") read as a position with no currency.
func FuzzNormalise(f *testing.F) {
	for _, s := range []struct {
		which uint8
		body  string
	}{
		{0, `{"result":{"ps":{"key":"u","acc":[{"curr":"EUR","s":0.78,"currval":89.8},{"curr":"USD","s":"4.81"},{"curr":"HKD","s":0}],
			"pos":[{"i":"ACME.US","t":1,"k":1,"q":8,"mkt_price":20.91,"market_value":166.4,"curr":"USD","issue_nb":"US0000000001","name":"Acme","open_bal":182.17,"currval":83.7},
			{"i":"WRLD.EU","t":"1","k":"7","q":"8.0","mkt_price":"25.285","market_value":"192","curr":"EUR","issue_nb":"IE0000000002","name":"World"}]}}}`},
		{0, `{"result":{"ps":{"acc":[],"pos":[]}}}`},
		{0, `{"result":{"ps":{"acc":{"curr":"EUR","s":1},"pos":{"i":"A.US","t":1,"q":-1,"mkt_price":1,"market_value":-1,"curr":"USD"}}}}`},
		{1, `{"trades":{"trade":[
			{"id":"1","date":"2026-12-10T12:00:00.000","type":"1","instr_nm":"ACME.US","instr_type_c":"1","p":"10.50000000","q":"4.00000000","summ":42,"curr_c":"USD","commission":"1.2","commission_currency":"EUR"},
			{"id":2,"date":"2026-12-11T09:30:00","type":"2","instr_nm":"+ACME.19JUL2027.C28","instr_type_c":"4","p":"1.93","q":"1","summ":193,"curr_c":"USD","commission":"not ready yet"},
			{"id":"3","date":"2026-12-12T08:00:00.000","type":"1","instr_nm":"USD/EUR","instr_type_c":"6","p":".91722000","q":"100","summ":91.72,"curr_c":"EUR","commission":"0","commission_currency":"EUR"}]},"max_trade_id":{"@text":"3"}}`},
		{5, `{"trades":{"trade":{"id":"9","date":"2026-12-10 12:00:00.000","type":"2","instr_nm":"A.US","instr_type_c":"1","p":"1","q":"1","summ":1,"curr_c":"USD"}}}`},
		{2, `{"total":3,"cashflow":[{"id":1,"type_code":"dividend","datetime":"2026-12-10 12:00:00","currency":"USD","sum":"5.10","comment":"Dividends on paper ( Acme (ACME.US) ), cut date"},
			{"id":2,"type_code":"card_payout","datetime":"2026-12-10 12:00:00","currency":"USD","sum":"-5.10","comment":""},
			{"id":3,"type_code":"block_reverted","datetime":"2026-12-10 12:00:00","currency":"USD","sum":"5"},
			{"id":4,"type_code":"brand_new_code","datetime":"2026-12-10 12:00:00","currency":"USD","sum":"1"}]}`},
		{3, `{"report":{"plainAccountInfoData":{"base_currency":"EUR"},"account_at_end":{"date":"2026-11-30 23:59:59","account":{"net_assets":1462.066577216}}}}`},
	} {
		f.Add(s.which, []byte(s.body))
	}
	f.Fuzz(func(t *testing.T, which uint8, content []byte) {
		doc := source.Stored{ID: 1, Connection: "f24", Endpoint: fuzzEndpoints[int(which)%len(fuzzEndpoints)], Content: content, FetchedAt: sourcetest.Fetched}
		if which/4%2 == 1 {
			doc.Meta = map[string]string{metaServerTime: "1"}
		}
		recs, diff, err := sourcetest.Twice(freedom24{}, doc, source.Env{})
		if diff != "" {
			t.Fatal(diff)
		}
		if err != nil {
			return
		}
		if bad := sourcetest.Check(recs); len(bad) > 0 {
			t.Fatalf("%d broken rules, first: %s", len(bad), bad[0])
		}
	})
}
