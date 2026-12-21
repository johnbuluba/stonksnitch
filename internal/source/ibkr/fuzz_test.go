package ibkr

import (
	"os"
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

// FuzzNormalise feeds Flex statements, real-shaped and mangled, to the
// normaliser: it must never panic, must give the same records twice, and
// what it gives must keep the model's rules.
//
// Under STONKSNITCH_FUZZ_STRICT=1, the third seed shows that transactions
// come back in a different order from run to run (corporate actions and
// transfers are read in map order), and the saved inputs in
// testdata/fuzz show a statement with no accountId or toDate read into
// records with no account, a zero time, or a side that is not long or short.
func FuzzNormalise(f *testing.F) {
	f.Add([]byte(fullStatement))
	if b, err := os.ReadFile("testdata/statement.xml"); err == nil {
		f.Add(b)
	}
	f.Add([]byte(strings.Replace(fullStatement, "<CorporateActions/><Transfers/>",
		`<CorporateActions><CorporateAction accountId="U0000000" currency="USD" symbol="ACME" isin="US0000000001" dateTime="20261212;100000" quantity="10" proceeds="0" type="FS" transactionID="7001"/></CorporateActions>`+
			`<Transfers><Transfer accountId="U0000000" currency="USD" symbol="WRLD" date="20261213" quantity="3" positionAmount="210" direction="IN" type="INTERNAL" transactionID="7002"/></Transfers>`, 1)))
	f.Add([]byte(`<FlexQueryResponse><FlexStatements><FlexStatement accountId="U1" toDate="20261216"><CashReport/></FlexStatement></FlexStatements></FlexQueryResponse>`))
	f.Fuzz(func(t *testing.T, content []byte) {
		doc := source.Stored{ID: 1, Connection: "ibkr", Endpoint: "flex", Content: content}
		recs, diff, err := sourcetest.Twice(ibkr{}, doc, source.Env{})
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
