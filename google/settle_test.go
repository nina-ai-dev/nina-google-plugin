package google

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// settling is Google as it is a moment after something was made: the calls whose method and path match a rule are
// refused (its code and body) its n first times (-1: always), then go to the fake cloud behind.
type settling struct {
	next  http.Handler
	mu    sync.Mutex
	rules []*rule
}

type rule struct {
	method, path string // path: a substring of the URL's path
	n            int
	code         int
	body         string
	calls        int
}

func (s *settling) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	for _, x := range s.rules {
		if r.Method == x.method && strings.Contains(r.URL.Path, x.path) {
			x.calls++
			if x.n != 0 {
				if x.n > 0 {
					x.n--
				}
				s.mu.Unlock()
				w.WriteHeader(x.code)
				fmt.Fprint(w, x.body)
				return
			}
		}
	}
	s.mu.Unlock()
	s.next.ServeHTTP(w, r)
}

func gErr(code int, status, reason, msg string) string {
	return fmt.Sprintf(`{"error":{"code":%d,"status":%q,"message":%q,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":%q}]}}`,
		code, status, msg, reason)
}

// clock is a test's Sleeper: each wait recorded, none waited.
type clock struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (c *clock) sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.waits = append(c.waits, d)
	c.mu.Unlock()
	return ctx.Err()
}

func (c *clock) total() (t time.Duration) {
	for _, w := range c.waits {
		t += w
	}
	return t
}

var disabled = gErr(403, "PERMISSION_DENIED", "SERVICE_DISABLED",
	"Generative Language API has not been used in project p before or it is disabled. If you enabled this API recently, wait a few minutes for the action to propagate to our systems and retry.")

// The maintainer, 2026-12-08 (a glitch enrolling the spouse): a project just made answers its operation 403, itself
// 404, its APIs SERVICE_DISABLED and its keys 403 for a few calls each: every step after its creation tries again (2 s,
// then 5 s) and goes on; nothing fails, nothing is made twice.
func TestAProjectJustMadeSettles(t *testing.T) {
	f := newFakeCloud()
	g := &settling{next: f, rules: []*rule{
		{method: "GET", path: "/v3/operations/cp.", n: 2, code: 403, body: gErr(403, "PERMISSION_DENIED", "", "The caller does not have permission")},
		{method: "GET", path: "/v3/projects/nina-", n: 1, code: 404, body: gErr(404, "NOT_FOUND", "", "Requested entity was not found.")},
		{method: "POST", path: ":batchEnable", n: 2, code: 403, body: disabled},
		{method: "GET", path: "/locations/global/keys", n: 1, code: 403, body: gErr(403, "PERMISSION_DENIED", "SERVICE_DISABLED", "API Keys API has not been used in project p")},
	}}
	srv := httptest.NewServer(g)
	defer srv.Close()
	f.mu.Lock()
	f.permLag = map[string]int{} // its owner's permission there at once: the header kept
	f.mu.Unlock()
	var cl clock
	k := &KeyMaker{Token: "tok", Poll: time.Millisecond, Sleep: cl.sleep,
		Base: map[string]string{"cloudresourcemanager": srv.URL, "serviceusage": srv.URL, "apikeys": srv.URL}}
	p, err := k.CreateProject(context.Background(), "voice", "Nina voice")
	if err != nil || p.ProjectID == "" {
		t.Fatalf("the project: %+v %v", p, err)
	}
	k.Project = p.ProjectID
	f.mu.Lock()
	delete(f.permLag, p.ProjectID)
	f.mu.Unlock()
	if err := k.Enable(context.Background(), Gemini, "apikeys.googleapis.com"); err != nil {
		t.Fatalf("its APIs: %v", err)
	}
	key, err := k.Key(context.Background(), VoiceKeyName, Gemini)
	if err != nil || key == "" {
		t.Fatalf("its key: %q %v", key, err)
	}
	// the operation's poll: 2 s, 5 s; the project seen: 2 s; its APIs: 2 s, 5 s; its keys: 2 s
	want := []time.Duration{2 * time.Second, 5 * time.Second, 2 * time.Second, 2 * time.Second, 5 * time.Second, 2 * time.Second}
	if fmt.Sprint(cl.waits) != fmt.Sprint(want) || f.creates != 1 {
		t.Fatalf("waits %v, want %v; creates %d", cl.waits, want, f.creates)
	}
	for _, r := range g.rules {
		if r.n != 0 {
			t.Errorf("%s %s: %d refusals not reached", r.method, r.path, r.n)
		}
	}
}

// A real refusal is said at once: billing (its APIs), the sign-in's scopes (its keys), a quota spent (a project): one
// call each, no wait.
func TestARealRefusalAtOnce(t *testing.T) {
	for name, c := range map[string]struct {
		r    *rule
		call func(k *KeyMaker) error
	}{
		"billing": {&rule{method: "POST", path: ":batchEnable", n: -1, code: 403,
			body: gErr(403, "PERMISSION_DENIED", "BILLING_DISABLED", "This API method requires billing to be enabled")},
			func(k *KeyMaker) error { return k.Enable(context.Background(), Gemini) }},
		"scopes": {&rule{method: "GET", path: "/locations/global/keys", n: -1, code: 403,
			body: gErr(403, "PERMISSION_DENIED", "ACCESS_TOKEN_SCOPE_INSUFFICIENT", "Request had insufficient authentication scopes.")},
			func(k *KeyMaker) error { _, err := k.Key(context.Background(), VoiceKeyName, Gemini); return err }},
		"quota": {&rule{method: "POST", path: "/v3/projects", n: -1, code: 429,
			body: gErr(429, "RESOURCE_EXHAUSTED", "", "You have exceeded your project creation quota")},
			func(k *KeyMaker) error {
				_, err := k.CreateProject(context.Background(), "tasks", "Nina tasks")
				return err
			}},
	} {
		f := newFakeCloud()
		g := &settling{next: f, rules: []*rule{c.r}}
		srv := httptest.NewServer(g)
		var cl clock
		k := &KeyMaker{Token: "tok", Project: "p1", Poll: time.Millisecond, Sleep: cl.sleep,
			Base: map[string]string{"cloudresourcemanager": srv.URL, "serviceusage": srv.URL, "apikeys": srv.URL}}
		err := c.call(k)
		srv.Close()
		if err == nil || !Refused(err) || c.r.calls != 1 || len(cl.waits) != 0 {
			t.Errorf("%s: %v (refused %v), %d calls, waits %v", name, err, Refused(err), c.r.calls, cl.waits)
		}
	}
}

// An API that never settles: three retries (2 s, 5 s, 10 s: 17 s in all), four calls, then Google's refusal.
func TestNeverSettles(t *testing.T) {
	f := newFakeCloud()
	r := &rule{method: "POST", path: ":batchEnable", n: -1, code: 403, body: disabled}
	srv := httptest.NewServer(&settling{next: f, rules: []*rule{r}})
	defer srv.Close()
	var cl clock
	k := &KeyMaker{Token: "tok", Project: "p1", Sleep: cl.sleep, Base: map[string]string{"serviceusage": srv.URL}}
	err := k.Enable(context.Background(), Gemini)
	if err == nil || !Settling(err) || r.calls != 4 || cl.total() != 17*time.Second || len(cl.waits) != 3 {
		t.Fatalf("%v: %d calls, waits %v", err, r.calls, cl.waits)
	}
}

// A project made whose operation never shows done to its owner (refused past the retries): its id is still returned
// and remembered, so Check asks for it by id once Google shows it, and makes no second one (the lagging search).
func TestAProjectMadeIsRememberedEvenWhenItsNextStepFails(t *testing.T) {
	f := newFakeCloud()
	op := &rule{method: "GET", path: "/v3/operations/cp.", n: -1, code: 403, body: gErr(403, "PERMISSION_DENIED", "", "The caller does not have permission")}
	srv := httptest.NewServer(&settling{next: f, rules: []*rule{op}})
	defer srv.Close()
	var cl clock
	known := map[string]string{}
	run := func() (Provisioned, error) {
		return (&Provision{Token: "tok", Poll: time.Millisecond, Sleep: cl.sleep, NoVoice: true, Known: map[string]string{"tasks": known["tasks"]},
			Base:     map[string]string{"cloudresourcemanager": srv.URL, "serviceusage": srv.URL, "apikeys": srv.URL},
			Remember: func(role, id string) { known[role] = id }}).Run(context.Background())
	}
	if _, err := run(); err == nil || known["tasks"] == "" || f.creates != 1 {
		t.Fatalf("first run: %v, remembered %v, creates %d", err, known, f.creates)
	}
	f.mu.Lock()
	f.searchLag = true // the search does not see it yet
	f.mu.Unlock()
	op.n = 0
	out, err := run()
	if err != nil || out.TasksProject != known["tasks"] || f.creates != 1 || out.TasksKey == "" {
		t.Fatalf("Check again: %+v %v, creates %d", out, err, f.creates)
	}
}
