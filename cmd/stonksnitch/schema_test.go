package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

// The chart's values schema lists the broker kinds a connection may name.
// A new broker module must be added there too, or Helm refuses its config.
func TestChartSchemaKindsMatchRegisteredSources(t *testing.T) {
	raw, err := os.ReadFile("../../charts/stonksnitch/values.schema.json")
	if err != nil {
		t.Fatalf("read values schema: %v", err)
	}
	var schema struct {
		Properties struct {
			Config struct {
				Properties struct {
					Connections struct {
						Items struct {
							Properties struct {
								Kind struct {
									Enum []string `json:"enum"`
								} `json:"kind"`
							} `json:"properties"`
						} `json:"items"`
					} `json:"connections"`
				} `json:"properties"`
			} `json:"config"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parse values schema: %v", err)
	}
	got := slices.Sorted(slices.Values(schema.Properties.Config.Properties.Connections.Items.Properties.Kind.Enum))
	want := slices.Sorted(slices.Values(source.Kinds()))
	if !slices.Equal(got, want) {
		t.Errorf("values.schema.json config.connections[].kind enum = %v, registered kinds = %v", got, want)
	}
}

// The same for the sink kinds.
func TestChartSchemaKindsMatchRegisteredSinks(t *testing.T) {
	raw, err := os.ReadFile("../../charts/stonksnitch/values.schema.json")
	if err != nil {
		t.Fatalf("read values schema: %v", err)
	}
	var schema struct {
		Properties struct {
			Config struct {
				Properties struct {
					Sinks struct {
						Items struct {
							Properties struct {
								Kind struct {
									Enum []string `json:"enum"`
								} `json:"kind"`
							} `json:"properties"`
						} `json:"items"`
					} `json:"sinks"`
				} `json:"properties"`
			} `json:"config"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parse values schema: %v", err)
	}
	got := slices.Sorted(slices.Values(schema.Properties.Config.Properties.Sinks.Items.Properties.Kind.Enum))
	want := slices.Sorted(slices.Values(sink.Kinds()))
	if !slices.Equal(got, want) {
		t.Errorf("values.schema.json config.sinks[].kind enum = %v, registered kinds = %v", got, want)
	}
}
