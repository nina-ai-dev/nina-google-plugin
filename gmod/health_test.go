package gmod

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// links: what she was told of its link, in order.
func links(told []string) (out []string) {
	for _, l := range told {
		if b, ok := strings.CutPrefix(l, "plugin_health "); ok {
			var h struct{ Link, Why, Fix string }
			if json.Unmarshal([]byte(b), &h) != nil || h.Link != "well" && (h.Why == "" || h.Fix == "") {
				h.Link = "BAD " + b
			}
			out = append(out, h.Link)
		}
	}
	return
}

// Its link, from what a push's calls say.
func TestItsLinkIsWhatGoogleSays(t *testing.T) {
	net := errors.New("google list_events: mcp: dial tcp: no route to host")
	no := errors.New("google search_threads: 403 PERMISSION_DENIED")
	for _, c := range []struct {
		errs []error
		link string
	}{
		{[]error{nil, net, no}, "well"},
		{[]error{errors.New("not signed in to Google")}, "unset"},
		{[]error{errors.New("Google no longer accepts the sign-in (invalid_grant)")}, "unsigned"},
		{[]error{net, errors.New("google list_tasks: 401 UNAUTHENTICATED"), net}, "unsigned"},
		{[]error{no, no, no}, "refused"},
		{[]error{no, net, no}, ""},
		{[]error{net, net, net}, ""},
	} {
		g := New(&fake{t: t, files: map[string]string{}, env: map[string]string{}})
		g.heard(c.errs...)
		if g.check.now.link != c.link {
			t.Errorf("%v: %q, want %q", c.errs, g.check.now.link, c.link)
		}
		if c.link == "" {
			if !g.soon {
				t.Errorf("%v: not asked again soon", c.errs)
			}
			if g.heard(c.errs...); g.check.now.link != "unreachable" {
				t.Errorf("%v twice: %q", c.errs, g.check.now.link)
			}
		}
	}
}

// Not signed in: said at its first tick, with nothing asked of Google; signed in: well with her first lines, once.
func TestItsLinkIsToldAtItsStart(t *testing.T) {
	f := &fake{t: t, files: map[string]string{}, env: map[string]string{}}
	g := New(f)
	g.Start()
	t0 := time.Now()
	g.Tick(t0)
	if l := links(f.told); len(l) != 1 || l[0] != "unset" || len(f.calls) != 0 {
		t.Fatalf("told %q, asked %q", f.told, f.calls)
	}
	g, f, _ = setup(t)
	g.Start()
	g.Tick(t0)
	if l := links(f.told); len(l) != 0 {
		t.Fatalf("CONTROL: told before anything was asked: %q", l)
	}
	g.Tick(t0.Add(6 * time.Second))
	g.Tick(t0.Add(10 * time.Minute))
	if l := links(f.told); len(l) != 1 || l[0] != "well" {
		t.Fatalf("told %q", l)
	}
}
