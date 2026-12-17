package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/config"
)

func TestJSONAndTextFormats(t *testing.T) {
	var buf bytes.Buffer
	New(config.LogConfig{Level: "info", Format: "json"}, &buf, nil).Info("hello")
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("json output does not parse: %v: %s", err, buf.String())
	}
	for _, k := range []string{"level", "msg", "time"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %s in %v", k, m)
		}
	}
	buf.Reset()
	New(config.LogConfig{Level: "info", Format: "text"}, &buf, nil).Info("hello")
	if json.Unmarshal(buf.Bytes(), &m) == nil {
		t.Errorf("text output parses as JSON: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "msg=hello") {
		t.Errorf("text output %q", buf.String())
	}
}

func TestLevelFilters(t *testing.T) {
	var buf bytes.Buffer
	l := New(config.LogConfig{Level: "warn", Format: "json"}, &buf, nil)
	l.Info("quiet")
	if buf.Len() != 0 {
		t.Errorf("info written at warn level: %s", buf.String())
	}
	l.Warn("loud")
	if buf.Len() == 0 {
		t.Error("warn not written")
	}
}

func TestRedactsMessageAttrsAndErrors(t *testing.T) {
	const secret = "supersecrettoken"
	for _, format := range []string{"json", "text"} {
		var buf bytes.Buffer
		l := New(config.LogConfig{Level: "debug", Format: format}, &buf, []string{secret})
		l.Info("message with "+secret,
			"attr", "value "+secret,
			slog.Group("grp", slog.String("inner", secret)),
			"err", fmt.Errorf("GET https://x/?t=%s", secret))
		l.With("bound", secret).Info("second")
		out := buf.String()
		if strings.Contains(out, secret) {
			t.Errorf("%s: secret leaked: %s", format, out)
		}
		if n := strings.Count(out, "***"); n < 5 {
			t.Errorf("%s: %d redactions, want 5: %s", format, n, out)
		}
	}
}

func TestRedactorEscapedForm(t *testing.T) {
	r := NewRedactor("a b/c")
	for _, in := range []string{"x a b/c y", "x a+b%2Fc y", "x a%20b%2Fc y"} {
		if got := r.String(in); got != "x *** y" {
			t.Errorf("String(%q) = %q", in, got)
		}
	}
	if got := NewRedactor("abc").String("abc"); got != "abc" {
		t.Errorf("short secret redacted: %q", got)
	}
}

func TestRedactorError(t *testing.T) {
	r := NewRedactor("supersecrettoken")
	if r.Error(nil) != nil {
		t.Error("Error(nil) != nil")
	}
	base := errors.New("base")
	err := r.Error(fmt.Errorf("t=supersecrettoken: %w", base))
	if strings.Contains(err.Error(), "supersecrettoken") || !errors.Is(err, base) {
		t.Errorf("err %q, Is(base)=%v", err, errors.Is(err, base))
	}
}

func TestContextLogger(t *testing.T) {
	var buf bytes.Buffer
	l := New(config.LogConfig{Level: "info", Format: "text"}, &buf, nil)
	ctx := With(Into(context.Background(), l), "connection", "x")
	From(ctx).Info("m")
	if !strings.Contains(buf.String(), "connection=x") {
		t.Errorf("no connection attr: %s", buf.String())
	}
	From(context.Background()).Debug("does not panic")
}

func TestTimeIsUTC(t *testing.T) {
	var buf bytes.Buffer
	New(config.LogConfig{Level: "info", Format: "json"}, &buf, nil).Info("hello")
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if ts, _ := m["time"].(string); !strings.HasSuffix(ts, "Z") {
		t.Errorf("time %q is not UTC", ts)
	}
}
