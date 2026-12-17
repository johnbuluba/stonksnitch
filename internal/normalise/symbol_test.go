package normalise

import (
	"fmt"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

func TestBySymbolAlwaysPicksTheSameOfTwo(t *testing.T) {
	// A broker can know two instruments under one symbol (a share that was
	// delisted and the one that took its name).
	known := map[string]model.Instrument{}
	for i := 0; i < 40; i++ {
		known[fmt.Sprint(1000+i)] = model.Instrument{ExternalID: fmt.Sprint(1000 + i), Symbol: "Other"}
	}
	known["900"] = model.Instrument{ExternalID: "900", Symbol: "acme"}
	known["1500"] = model.Instrument{ExternalID: "1500", Symbol: "ACME"}
	known["77"] = model.Instrument{ExternalID: "77", Symbol: "ACME"}
	for i := 0; i < 50; i++ {
		if got, ok := bySymbol(known, "Acme"); !ok || got.ExternalID != "77" {
			t.Fatalf("got %+v, %v", got, ok)
		}
	}
	if _, ok := bySymbol(known, "NONE"); ok {
		t.Error("found a symbol nobody has")
	}
}
