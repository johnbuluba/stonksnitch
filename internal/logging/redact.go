package logging

import (
	"net/url"
	"sort"
	"strings"
)

// Redactor removes known secrets from text.
type Redactor struct {
	replacer *strings.Replacer
}

// minSecretLen keeps short values (which would match ordinary words) out.
const minSecretLen = 4

// NewRedactor returns a Redactor for the given secrets. Values shorter than
// four characters are ignored. A nil *Redactor is valid and changes nothing.
func NewRedactor(secrets ...string) *Redactor {
	seen := map[string]bool{}
	var forms []string
	for _, s := range secrets {
		if len(s) < minSecretLen {
			continue
		}
		for _, f := range []string{s, url.QueryEscape(s), url.PathEscape(s)} {
			if !seen[f] {
				seen[f] = true
				forms = append(forms, f)
			}
		}
	}
	// Longest first, so that a secret containing another is replaced whole.
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f, "***")
	}
	return &Redactor{replacer: strings.NewReplacer(pairs...)}
}

// String returns s with every secret, plain or URL-escaped, replaced by "***".
func (r *Redactor) String(s string) string {
	if r == nil || r.replacer == nil {
		return s
	}
	return r.replacer.Replace(s)
}

// Error returns an error with the same chain as err and a redacted message.
func (r *Redactor) Error(err error) error {
	if err == nil {
		return nil
	}
	msg := r.String(err.Error())
	if msg == err.Error() {
		return err
	}
	return &redactedError{msg: msg, err: err}
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }
