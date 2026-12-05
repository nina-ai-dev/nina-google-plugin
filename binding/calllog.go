package binding

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Every Google call of her setup, logged (the maintainer, 2026-12-05: failures visible): the method, the URL without
// its query's values (only their names: a code, a key or a token never), the status, and Google's error status and
// message. Never a header, a body sent or a token.

// loggedRT logs each call through it.
type loggedRT struct {
	base http.RoundTripper
	logf func(string, ...any)
}

func (t loggedRT) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	u := callURL(r.URL)
	if err != nil {
		t.logf("google setup: %s %s: %v", r.Method, u, err)
		return resp, err
	}
	if resp.StatusCode < 300 {
		t.logf("google setup: %s %s → %d", r.Method, u, resp.StatusCode)
		return resp, nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	t.logf("google setup: %s %s → %d %s", r.Method, u, resp.StatusCode, googleError(b))
	return resp, nil
}

// callURL: scheme, host and path; the query's names only.
func callURL(u *url.URL) string {
	s := u.Scheme + "://" + u.Host + u.Path
	if q := u.Query(); len(q) > 0 {
		var names []string
		for k := range q {
			names = append(names, k)
		}
		sort.Strings(names)
		s += "?" + strings.Join(names, "&")
	}
	return s
}

// googleError: Google's error status and message ({"error":{"status","message"}}, or the token service's
// {"error","error_description"}), short.
func googleError(b []byte) string {
	var a struct {
		Error json.RawMessage `json:"error"`
		Desc  string          `json:"error_description"`
	}
	if json.Unmarshal(b, &a) != nil || len(a.Error) == 0 {
		return ""
	}
	var e struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	var s string
	if json.Unmarshal(a.Error, &e) == nil && (e.Status != "" || e.Message != "") {
		s = e.Status + ": " + e.Message
	} else if json.Unmarshal(a.Error, &s) == nil {
		s += ": " + a.Desc
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// http is the setup's HTTP client with her Google calls logged (made once per client of the setup's).
func (s *gs) http() *http.Client {
	base := s.HTTP
	if base == nil {
		base = http.DefaultClient
	}
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	if s.g.hc == nil || s.g.hcBase != base {
		rt := base.Transport
		if rt == nil {
			rt = http.DefaultTransport
		}
		c := *base
		c.Transport = loggedRT{base: rt, logf: log.Printf}
		s.g.hc, s.g.hcBase = &c, base
	}
	return s.g.hc
}
