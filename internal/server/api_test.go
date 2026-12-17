package server

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/johnbuluba/stonksnitch/api"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

type specOperation struct {
	Tags     []string              `yaml:"tags"`
	Security []map[string][]string `yaml:"security"`
}

type spec struct {
	Paths      map[string]map[string]specOperation `yaml:"paths"`
	Components struct {
		Schemas map[string]struct {
			Properties map[string]any `yaml:"properties"`
		} `yaml:"schemas"`
	} `yaml:"components"`
}

func readSpec(t *testing.T) spec {
	t.Helper()
	var s spec
	if err := yaml.Unmarshal(api.Spec, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Who may call a route is decided in the routes table; the description
// tells the callers. The two must say the same for every route.
func TestRoutesAskForWhatTheDescriptionSays(t *testing.T) {
	seen := map[string]bool{}
	for path, methods := range readSpec(t).Paths {
		for method, op := range methods {
			pattern := strings.ToUpper(method) + " " + path
			seen[pattern] = true
			rt, ok := routes[pattern]
			if !ok {
				t.Errorf("%s is described but has no access level", pattern)
				continue
			}
			// The admin token may do everything; the read token only
			// what is described as open to it.
			var schemes []string
			for _, alternative := range op.Security {
				for scheme, scopes := range alternative {
					schemes = append(schemes, scheme)
					if len(alternative) != 1 || len(scopes) != 0 {
						t.Errorf("%s: each alternative must be one token without scopes, has %v", pattern, alternative)
					}
				}
			}
			sort.Strings(schemes)
			want := map[access]string{read: "adminToken readToken", admin: "adminToken"}[rt.level]
			if got := strings.Join(schemes, " "); got != want {
				t.Errorf("%s: described as open to %q, served as open to %q", pattern, got, want)
			}
			if isData := len(op.Tags) == 1 && op.Tags[0] == "data"; isData != rt.data {
				t.Errorf("%s: tagged data %v, served as data %v", pattern, isData, rt.data)
			}
		}
	}
	for pattern := range routes {
		if !seen[pattern] {
			t.Errorf("%s has an access level but is not described", pattern)
		}
	}
}

// The CSV columns come from the stored rows, the JSON fields from the
// description: a field added to one must be added to the other.
func TestCSVColumnsAreTheDescribedFields(t *testing.T) {
	schemas := readSpec(t).Components.Schemas
	for name, row := range map[string]any{
		"OverviewRow": store.OverviewRow{}, "PositionRow": store.PositionRow{}, "CashRow": store.CashRow{}, "CurrencyCash": currencyCash{},
		"ValueRow": store.ValueRow{}, "TransactionRow": store.TransactionRow{}, "HoldingRow": store.HoldingRow{},
		"AllocationRow": store.AllocationRow{}, "ChangeRow": store.ChangeRow{}, "MoverRow": store.MoverRow{},
	} {
		var described []string
		for field := range schemas[name].Properties {
			described = append(described, field)
		}
		csv := columns(reflect.TypeOf(row))
		sort.Strings(described)
		sort.Strings(csv)
		if !reflect.DeepEqual(described, csv) {
			t.Errorf("%s: described %v, CSV columns %v", name, described, csv)
		}
	}
}

func TestDescriptionAndDocsAreServedWithoutAToken(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	rec := f.do("GET", "/api/v1/openapi.yaml", "")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/yaml") || rec.Body.String() != string(api.Spec) {
		t.Errorf("description: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	page := f.do("GET", "/api/docs/", "")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "/api/v1/openapi.yaml") || !strings.Contains(strings.ToLower(page.Body.String()), "swagger") {
		t.Errorf("docs page: %d", page.Code)
	}
	// The page's scripts come from this server, not from another site.
	if body := page.Body.String(); strings.Contains(body, "https://") && strings.Contains(body, "<script src=\"https://") {
		t.Error("the docs page loads scripts from another site")
	}
	if rec := f.do("GET", "/api/docs/swagger-ui-bundle.js", ""); rec.Code != 200 || rec.Body.Len() < 100000 {
		t.Errorf("the page's script: %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

// Without the normalised data the money routes do not exist.
func TestDataRoutesAreAbsentWithoutData(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	handler := New(Deps{Engine: f.eng, Raw: f.raw, ReadToken: readToken, AdminToken: adminToken, Version: "test"})
	f.handler = handler
	if rec := f.do("GET", "/api/v1/overview", readToken); rec.Code != 404 {
		t.Errorf("overview without data: %d", rec.Code)
	}
	if rec := f.do("GET", "/api/v1/connections", readToken); rec.Code != 200 {
		t.Errorf("connections without data: %d", rec.Code)
	}
}
