package source

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"
)

type fakeSource struct{ kind string }

func (f fakeSource) Kind() string { return f.kind }
func (f fakeSource) Name() string { return "Fake" }
func (f fakeSource) Schema() Schema {
	return Schema{
		Settings: []Field{{Name: "query_id", Required: true}, {Name: "base_url"}},
		Secrets:  []Field{{Name: "token", Required: true}},
	}
}
func (f fakeSource) Collect(context.Context, Connection, time.Time, RawStore) error { return nil }

func TestRegisterAndValidate(t *testing.T) {
	Register(fakeSource{kind: "test-register"})
	if _, ok := Get("test-register"); !ok {
		t.Fatal("registered source not found")
	}
	if _, ok := Get("nope"); ok {
		t.Fatal("unknown kind found")
	}
	found := false
	for _, k := range Kinds() {
		found = found || k == "test-register"
	}
	if !found {
		t.Errorf("Kinds() = %v", Kinds())
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("duplicate Register did not panic")
			}
		}()
		Register(fakeSource{kind: "test-register"})
	}()

	s := fakeSource{}
	cases := []struct {
		conn Connection
		want string
	}{
		{Connection{Settings: map[string]string{"query_id": "1"}, Secrets: map[string]string{"token": "t"}}, ""},
		{Connection{Secrets: map[string]string{"token": "t"}}, "setting query_id is required"},
		{Connection{Settings: map[string]string{"query_id": "1"}}, "secret token is required"},
		{Connection{Settings: map[string]string{"query_id": "1", "typo": "x"}, Secrets: map[string]string{"token": "t"}}, "unknown setting typo"},
		{Connection{Settings: map[string]string{"query_id": "1"}, Secrets: map[string]string{"token": "t", "extra": "x"}}, "unknown secret extra"},
		{Connection{Settings: map[string]string{"query_id": "1", "key_expires_on": "2027-01-01"}, Secrets: map[string]string{"token": "t"}}, ""},
	}
	for _, tc := range cases {
		err := Validate(s, tc.conn)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("Validate(%+v) = %q, want %q", tc.conn, got, tc.want)
		}
	}
}

func TestClassOf(t *testing.T) {
	for _, class := range []Class{ClassAuth, ClassRateLimited, ClassUnavailable, ClassBadResponse, ClassConfig, ClassInternal} {
		err := fmt.Errorf("wrapped: %w", Classify(class, errors.New("x")))
		if got := ClassOf(err); got != class {
			t.Errorf("ClassOf(%s) = %s", class, got)
		}
	}
	if Classify(ClassAuth, nil) != nil {
		t.Error("Classify(nil) != nil")
	}
	base := errors.New("base")
	if !errors.Is(Classify(ClassAuth, base), base) || Classify(ClassAuth, base).Error() != "base" {
		t.Error("Classify changes the chain or the message")
	}
	others := []struct {
		err  error
		want Class
	}{
		{context.DeadlineExceeded, ClassUnavailable},
		{fmt.Errorf("x: %w", context.Canceled), ClassUnavailable},
		{&net.OpError{Op: "dial", Err: errors.New("refused")}, ClassUnavailable},
		{errors.New("x"), ClassInternal},
		{nil, ""},
	}
	for _, tc := range others {
		if got := ClassOf(tc.err); got != tc.want {
			t.Errorf("ClassOf(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	statuses := map[int]Class{401: ClassAuth, 403: ClassAuth, 429: ClassRateLimited, 500: ClassUnavailable, 503: ClassUnavailable, 404: ClassBadResponse, 400: ClassBadResponse}
	for status, want := range statuses {
		if got := ClassifyStatus(status); got != want {
			t.Errorf("ClassifyStatus(%d) = %s, want %s", status, got, want)
		}
	}
}
