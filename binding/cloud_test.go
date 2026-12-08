package binding

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-live/setup"
)

// cloud is Google Cloud for her cloud step (Resource Manager, Service Usage, API Keys), and a Calendar that records
// the quota project her calls name. Its keys: goodKey in the voice project, newKey in the tasks one (far's Gemini
// accepts both).
type cloud struct {
	mu       sync.Mutex
	tos      bool
	projects map[string]string // id → role
	creates  int
	enabled  map[string][]string
	keys     map[string]string // project/name → key
	quota    []string          // x-goog-user-project of her Calendar calls
}

func newCloud(t *testing.T) (*cloud, *httptest.Server) {
	c := &cloud{projects: map[string]string{}, enabled: map[string][]string{}, keys: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/calendar/"):
			c.quota = append(c.quota, r.Header.Get("x-goog-user-project"))
			fmt.Fprint(w, `{"items":[]}`)
		case r.Method == "GET" && strings.HasPrefix(p, "/v3/projects/"):
			id := strings.TrimPrefix(p, "/v3/projects/")
			role, ok := c.projects[id]
			if !ok {
				w.WriteHeader(403)
				fmt.Fprint(w, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"not there"}}`)
				return
			}
			fmt.Fprintf(w, `{"name":"projects/1","projectId":%q,"state":"ACTIVE","labels":{"nina":%q}}`, id, role)
		case p == "/v3/projects:search":
			role := strings.TrimPrefix(r.URL.Query().Get("query"), "labels.nina:")
			var out []map[string]any
			for id, ro := range c.projects {
				if ro == role {
					out = append(out, map[string]any{"name": "projects/1", "projectId": id, "state": "ACTIVE", "labels": map[string]string{"nina": ro}})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"projects": out})
		case r.Method == "POST" && p == "/v3/projects":
			if c.tos {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":{"code":400,"status":"FAILED_PRECONDITION","message":"Callers must accept Terms of Service","details":[{"violations":[{"type":"TOS"}]}]}}`)
				return
			}
			var b struct {
				ProjectID string
				Labels    map[string]string
			}
			json.NewDecoder(r.Body).Decode(&b)
			c.creates++
			c.projects[b.ProjectID] = b.Labels["nina"]
			fmt.Fprintf(w, `{"name":"operations/cp.1","done":true,"response":{"projectId":%q}}`, b.ProjectID)
		case strings.HasSuffix(p, "/services:batchEnable"):
			id := strings.Split(p, "/")[3]
			var b struct{ ServiceIds []string }
			json.NewDecoder(r.Body).Decode(&b)
			c.enabled[id] = append(c.enabled[id], b.ServiceIds...)
			fmt.Fprint(w, `{"name":"operations/x.DONE_OPERATION"}`)
		case strings.HasSuffix(p, "/locations/global/keys") && r.Method == "GET":
			fmt.Fprint(w, `{"keys":[]}`)
		case strings.HasSuffix(p, "/locations/global/keys"):
			id := strings.Split(p, "/")[3]
			var b struct{ DisplayName string }
			json.NewDecoder(r.Body).Decode(&b)
			k := newKey
			if c.projects[id] == "voice" {
				k = goodKey
			}
			if b.DisplayName == google.YouTubeKeyName {
				k = ytOnly
			}
			c.keys[id+"/"+b.DisplayName] = k
			fmt.Fprintf(w, `{"name":"operations/k","done":true,"response":{"keyString":%q}}`, k)
		default:
			t.Errorf("cloud: unexpected %s %s", r.Method, p)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return c, srv
}

// phone: a first start with no Gemini key at all (her setup mode), Nina's own sign-in client here, two key files.
func phone(t *testing.T, scope string) (*setup.Setup, *cloud, *httptest.Server, string, func() string) {
	s, dir, _ := machine(t, scope)
	var smu sync.Mutex // her narration comes from the cloud step's goroutine too
	var lines []string
	s.Say = func(x string) { smu.Lock(); lines = append(lines, x); smu.Unlock() }
	said := func() string { smu.Lock(); defer smu.Unlock(); return strings.Join(lines, " | ") }
	os.Remove(s.P.Gemini)
	s.P.GeminiTasks = filepath.Join(dir, "gemini-tasks.key")
	nc := filepath.Join(dir, "nina-signin-desktop.json")
	os.WriteFile(nc, []byte(`{"installed":{"client_id":"nina-id.apps.googleusercontent.com","client_secret":"nina-sec","redirect_uris":["http://localhost"]}}`), 0o600)
	g := gOf[s]
	g.ClientID, g.ClientFiles = "nina-id.apps.googleusercontent.com", []string{nc}
	c, srv := newCloud(t)
	g.CloudBase = map[string]string{"cloudresourcemanager": srv.URL, "serviceusage": srv.URL, "apikeys": srv.URL}
	g.CloudPoll, s.Waits = time.Millisecond, []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	ui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // Google's userinfo: the token's account
		email := "ana@example.com"
		if e, ok := tokenEmails.Load(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); ok {
			email = e.(string)
		}
		fmt.Fprintf(w, `{"sub":"1","email":%q,"email_verified":true}`, email)
	}))
	t.Cleanup(ui.Close)
	g.UserInfo = ui.URL
	return s, c, srv, dir, said
}

// tokenEmails: a test's access tokens and their accounts, as Google's userinfo says (else ana@example.com)
var tokenEmails sync.Map

func waitResult(t *testing.T, s *setup.Setup) map[string]any {
	t.Helper()
	for i := 0; i < 300; i++ {
		if r, _ := active(s)["result"].(map[string]any); r != nil && !strings.HasPrefix(fmt.Sprint(r["detail"]), "working") &&
			!strings.HasPrefix(fmt.Sprint(r["detail"]), "making") {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the cloud step never ended: %v", active(s))
	return nil
}

// PROTOTYPE (s-5621d2ba). Nothing copied: her setup mode opens Google's guide; the sign-in is Nina's own client's (no
// client step), asking for the chosen services and Google Cloud; the cloud step makes two projects of the person's own
// (voice, tasks: the chosen Workspace APIs in the tasks one), a key in each, written to her two key files (0600), and
// keeps the tasks project as her calls' quota project (her Calendar calls then name it). Restart is offered. A second
// run makes nothing: the keys she has work.
func TestNothingToCopy(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, c, srv, dir, said := phone(t, scope)
	do(t, s, "setup_add", s.KeysGuide())
	do(t, s, "setup_next", "") // the services
	if id := active(s)["current"].(map[string]any)["id"]; id != "signin" {
		t.Fatalf("after the services: %v (no client to copy: Nina's own sign-in)", id)
	}
	u := signIn(t, s)
	if u.Query().Get("client_id") != "nina-id.apps.googleusercontent.com" || !strings.Contains(u.Query().Get("scope"), cloudPlatform) ||
		!strings.Contains(u.Query().Get("scope"), "calendar.events") || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("the sign-in's page: %v", u.Query())
	}
	if r := active(s)["result"].(map[string]any); r["ok"] != true || !strings.Contains(fmt.Sprint(r["detail"]), "checked once my projects are made") {
		t.Fatalf("signed in (her services not called on Nina's sign-in project's quota): %v", r)
	}
	do(t, s, "setup_next", "")
	if id := active(s)["current"].(map[string]any)["id"]; id != "cloud" {
		t.Fatalf("after the sign-in: %v", id)
	}
	r := waitResult(t, s)
	c.mu.Lock()
	defer c.mu.Unlock()
	if r["ok"] != true || c.creates != 2 {
		t.Fatalf("the cloud step: %v (creates %d)", r, c.creates)
	}
	for p, want := range map[string]string{s.P.Gemini: goodKey, s.P.GeminiTasks: newKey} {
		b, _ := os.ReadFile(p)
		st, _ := os.Stat(p)
		if string(b) != want+"\n" || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %q %v", p, b, st.Mode())
		}
	}
	var tasksProject string
	for id, role := range c.projects {
		if role == "tasks" {
			tasksProject = id
		}
	}
	if en := strings.Join(c.enabled[tasksProject], ","); !strings.Contains(en, "calendar-json.googleapis.com") || !strings.Contains(en, "tasks.googleapis.com") ||
		!strings.Contains(en, "photoslibrary.googleapis.com") || !strings.Contains(en, google.Gemini) {
		t.Errorf("the tasks project's APIs: %s", en)
	}
	if q := gOf[s].Creds().QuotaProject(); q != tasksProject {
		t.Fatalf("her quota project %q, want %q", q, tasksProject)
	}
	if pr := gOf[s].Creds().Token().Projects; pr["tasks"] != tasksProject || pr["voice"] == "" || c.projects[pr["voice"]] != "voice" {
		t.Fatalf("her projects not remembered: %v", pr)
	}
	gc := google.FromSource(gOf[s].Creds())
	gc.CalendarURL = srv.URL + "/calendar"
	c.mu.Unlock()
	_, err := gc.Events(context.Background(), "primary", time.Hour, 1)
	c.mu.Lock()
	if err != nil || len(c.quota) != 1 || c.quota[0] != tasksProject {
		t.Errorf("her Calendar call's quota project: %v %v", c.quota, err)
	}
	if v := view(s); v["restart"] != true {
		t.Error("no restart offered")
	}
	if !strings.Contains(said(), "one for my voice and one for my tasks, and a key in each") {
		t.Errorf("said: %v", said())
	}
	do(t, s, "setup_next", "")
	if a := active(s); a["done"] != true || a["status"].(map[string]any)["ok"] != true {
		t.Fatalf("Google done: %v", a)
	}
	// a second run: her keys are there, Gemini not chosen: no cloud step, nothing made; Google set
	do(t, s, "setup_add", "google")
	do(t, s, "setup_next", "")
	do(t, s, "setup_check", "") // signed in already with Nina's client: no new sign-in
	do(t, s, "setup_next", "")
	if a := active(s); a["done"] != true || a["status"].(map[string]any)["ok"] != true || c.creates != 2 {
		t.Fatalf("the second run: %v, creates %d", a, c.creates)
	}
	_ = dir
}

// Google refuses Nina's own sign-in (her app in Testing, the account not a test user): no other way (the maintainer,
// 2026-12-05): Google's reason said plainly, "Sign in again" offered; signing in again works. Skip leads to no step
// of a client of the person's, nor to a key to paste: her guide's steps are services, signin and cloud only.
func TestNinasSignInRefused(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, _, _, _, said := phone(t, scope)
	do(t, s, "setup_add", "google")
	do(t, s, "setup_next", "")
	do(t, s, "setup_signin", "")
	u, _ := url.Parse(active(s)["signin"].(map[string]any)["url"].(string))
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/?state=%s&error=access_denied", gOf[s].SignInPort, u.Query().Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	r := active(s)["result"].(map[string]any)
	if r["ok"] != false || !strings.Contains(fmt.Sprint(r["detail"]), "test users") || !strings.Contains(fmt.Sprint(r["hint"]), "Press Sign in again") {
		t.Fatalf("refused: %v", r)
	}
	if id := active(s)["current"].(map[string]any)["id"]; id != "signin" {
		t.Fatalf("after the refusal: %v", id)
	}
	for _, w := range []string{"Skip", "paste", "longer way", "your own client"} {
		if strings.Contains(said(), w) {
			t.Errorf("said %q: %s", w, said())
		}
	}
	signIn(t, s) // again: signed in
	if r := active(s)["result"].(map[string]any); r["ok"] != true {
		t.Fatalf("signed in again: %v", r)
	}
	// her guide's steps: only her own, never a client's or a key's
	var seen []string
	for _, in := range New().Integrations() {
		for _, st := range in.Steps {
			seen = append(seen, in.ID+"/"+st.ID)
		}
	}
	if fmt.Sprint(seen) != "[google/services google/signin google/cloud]" {
		t.Errorf("the steps: %v", seen)
	}
}

// Google Cloud's terms not accepted yet: the step says so (its page: the console, to accept them); once accepted,
// Check makes them.
func TestCloudTermsFirst(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, c, _, _, said := phone(t, scope)
	c.tos = true
	do(t, s, "setup_add", "google")
	do(t, s, "setup_next", "")
	signIn(t, s)
	for _, e := range view(s)["integrations"].([]any) { // no page ahead: the cloud step opens none until the terms refuse
		if m := e.(map[string]any); m["id"] == "google" && strings.Contains(fmt.Sprint(m["pages"]), "console.cloud.google.com") {
			t.Errorf("a console page ahead before the terms refused: %v", m["pages"])
		}
	}
	do(t, s, "setup_next", "")
	r := waitResult(t, s)
	if r["ok"] != false || !strings.Contains(fmt.Sprint(r["detail"]), "terms of service") || !strings.Contains(fmt.Sprint(r["hint"]), "accept") {
		t.Fatalf("the terms: %v", r)
	}
	if cur := active(s)["current"].(map[string]any); cur["url"] != "https://console.cloud.google.com/" {
		t.Errorf("its page: %v", cur["url"])
	}
	if !strings.Contains(said(), "terms of service") {
		t.Errorf("not said: %v", said())
	}
	if !gOf[s].on(s).needsCloud() || gOf[s].on(s).cloudFailed() == "" {
		t.Error("the refusal not kept for the step's page")
	}
	c.mu.Lock()
	c.tos = false
	c.mu.Unlock()
	do(t, s, "setup_check", "")
	if r := waitResult(t, s); r["ok"] != true || gOf[s].on(s).cloudFailed() != "" {
		t.Fatalf("accepted, again: %v", r)
	}
}

// Live (2026-12-05): Gemini answered 503 "high demand" on a good key: her keys are good, Google is busy; nothing is
// made again for it.
func TestABusyGeminiIsAGoodKey(t *testing.T) {
	s, _, _, _, _ := phone(t, "")
	os.WriteFile(s.P.Gemini, []byte(busyKey+"\n"), 0o600)
	os.WriteFile(s.P.GeminiTasks, []byte(busyKey+"\n"), 0o600)
	gOf[s].Choose([]string{"calendar", "gemini"}) // her keys checked (she has some: Gemini chosen)
	if r := gOf[s].on(s).keysWork(context.Background()); !r.OK || !strings.Contains(r.Detail, "tasks' Gemini key works") {
		t.Fatalf("busy: %v", r)
	}
	os.WriteFile(s.P.GeminiTasks, []byte("AIza-bad\n"), 0o600)
	if r := gOf[s].on(s).keysWork(context.Background()); r.OK {
		t.Fatalf("CONTROL: a bad key: %v", r)
	}
}

// PROTOTYPE (s-5621d2ba; the maintainer, 2026-12-05). Her voice not wanted, Gmail chosen: the sign-in asks for
// Gmail's scopes (read, drafts) and lets the person choose the account; the cloud step makes the tasks project alone
// (Gemini, Calendar's and Gmail's APIs and their MCP servers) and its key, no voice key file; the keys she has then
// work without a voice key.
func TestNoVoiceAndGmail(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, c, _, _, said := phone(t, scope)
	do(t, s, "setup_add", s.KeysGuide())
	do(t, s, "setup_services", "calendar,gmail,gemini")
	do(t, s, "setup_next", "")
	u := signIn(t, s)
	if q := u.Query(); !strings.Contains(q.Get("scope"), "gmail.readonly") || !strings.Contains(q.Get("scope"), "gmail.compose") ||
		q.Get("prompt") != "select_account consent" {
		t.Fatalf("the sign-in's page: %v", q)
	}
	do(t, s, "setup_next", "")
	r := waitResult(t, s)
	c.mu.Lock()
	var tasksProject string
	for id, role := range c.projects {
		if role == "tasks" {
			tasksProject = id
		}
	}
	en := strings.Join(c.enabled[tasksProject], ",")
	creates := c.creates
	c.mu.Unlock()
	if r["ok"] != true || creates != 1 || !strings.Contains(fmt.Sprint(r["detail"]), "no voice wanted") {
		t.Fatalf("the cloud step: %v (creates %d)", r, creates)
	}
	for _, api := range []string{"gmail.googleapis.com", "gmailmcp.googleapis.com", "calendarmcp.googleapis.com", "calendar-json.googleapis.com"} {
		if !strings.Contains(en, api) {
			t.Errorf("the tasks project's APIs lack %s: %s", api, en)
		}
	}
	if _, err := os.Stat(s.P.Gemini); err == nil {
		t.Error("a voice key written")
	}
	if b, _ := os.ReadFile(s.P.GeminiTasks); string(b) != newKey+"\n" {
		t.Errorf("her tasks' key: %q", b)
	}
	if !strings.Contains(said(), "I made my Google Cloud project for my tasks") {
		t.Errorf("said: %s", said())
	}
	if r := gOf[s].on(s).keysWork(context.Background()); !r.OK {
		t.Errorf("her keys without a voice key: %v", r)
	}
}

// The loopback's page: on Android, with the app's return address, it brings her app back (and a button); on a
// desktop, the tab is closed by the person.
func TestBackToTheApp(t *testing.T) {
	SetReturnURL("nina-pocket://signed-in")
	defer SetReturnURL("")
	android := signedInPage("Signed in: ok.", "Mozilla/5.0 (Linux; Android 16; Pixel 8) Chrome/131.0 Mobile")
	if !strings.Contains(android, `href="nina-pocket://signed-in"`) || !strings.Contains(android, `location.href="nina-pocket://signed-in"`) ||
		!strings.Contains(android, "Back to Nina") {
		t.Errorf("android: %s", android)
	}
	desk := signedInPage("Signed in: ok.", "Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0")
	if strings.Contains(desk, "nina-pocket:") || !strings.Contains(desk, "close this tab") {
		t.Errorf("desktop: %s", desk)
	}
}

// Her setup's Google row while and after she is set up (the maintainer on the local harness, 2026-12-05): it says what
// was chosen (not every service offered), and its status follows the sign-in and the cloud step at once: signed in as
// the account, her keys in her projects, her services checked.
func TestHerGoogleRowFollows(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, _, _, _, _ := phone(t, scope)
	do(t, s, "setup_add", s.KeysGuide())
	row := func() map[string]any {
		for _, e := range view(s)["integrations"].([]any) {
			if m := e.(map[string]any); m["id"] == "google" {
				return m
			}
		}
		return nil
	}
	if w := row()["why"]; w != "Calendar, Tasks, Photos, Gemini and Her voice (Gemini Live)" {
		t.Errorf("the row's line: %v", w)
	}
	do(t, s, "setup_next", "")
	signIn(t, s)
	waitFor(t, "the row: signed in", func() bool {
		st, _ := row()["status"].(map[string]any)
		return st != nil && strings.Contains(fmt.Sprint(st["detail"]), "signed in")
	})
	do(t, s, "setup_next", "")
	waitResult(t, s)
	var last string
	waitFor(t, "the row: her keys and services", func() bool {
		st, _ := row()["status"].(map[string]any)
		d := fmt.Sprint(st["detail"])
		last = d
		return st["ok"] == true && strings.Contains(d, "keys in your projects nina-voice-") && strings.Contains(d, "nina-tasks-") && strings.Contains(d, "services: ")
	}, &last)
}

// tclock is a test's Sleeper for her setup: each wait recorded (the cloud step's goroutine too), none waited.
type tclock struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (c *tclock) sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.waits = append(c.waits, d)
	c.mu.Unlock()
	return ctx.Err()
}

func (c *tclock) total() (t time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.waits {
		t += w
	}
	return t
}

// The maintainer, 2026-12-08 (a glitch enrolling the spouse: her setup went on before Google had settled what it had
// just made). Her keys just enrolled answer API_KEY_INVALID twice each, then work; her Calendar answers SERVICE_DISABLED
// twice (just turned on in her new tasks project), then works; her Tasks never settles; her Photos refuses for good
// (a scope). The cloud step tries each again three times at most (2 s, 5 s, 10 s), the refusal not at all, and says
// per service what is ready and what is not yet: done (her keys work), Tasks "not ready yet", Photos refused; no key
// in what is said.
func TestTheSpousesNewProjectSettles(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, _, _, _, said := phone(t, scope)
	var mu sync.Mutex
	calls := map[string]int{}
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := r.URL.Path
		gerr := func(code int, status, reason, msg string) {
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"error":{"code":%d,"status":%q,"message":%q,"details":[{"reason":%q}]}}`, code, status, msg, reason)
		}
		switch {
		case p == "/gemini/v1beta/models":
			k := r.Header.Get("x-goog-api-key")
			if calls[k]++; calls[k] <= 2 {
				gerr(400, "INVALID_ARGUMENT", "API_KEY_INVALID", "API key not valid. Please pass a valid API key.")
				return
			}
			fmt.Fprint(w, `{"models":[]}`)
		case strings.HasPrefix(p, "/google/calendar/"):
			if calls["calendar"]++; calls["calendar"] <= 2 {
				gerr(403, "PERMISSION_DENIED", "SERVICE_DISABLED", "Google Calendar API has not been used in project nina-tasks before or it is disabled. If you enabled this API recently, wait a few minutes")
				return
			}
			fmt.Fprint(w, `{"items":[]}`)
		case strings.HasPrefix(p, "/google/tasks/"):
			calls["tasks"]++
			gerr(403, "PERMISSION_DENIED", "SERVICE_DISABLED", "Google Tasks API has not been used in project nina-tasks before or it is disabled.")
		case strings.HasPrefix(p, "/google/photos/"):
			calls["photos"]++
			gerr(403, "PERMISSION_DENIED", "ACCESS_TOKEN_SCOPE_INSUFFICIENT", "Request had insufficient authentication scopes.")
		default:
			t.Errorf("unexpected %s", p)
			w.WriteHeader(404)
		}
	}))
	defer g.Close()
	s.E.Gemini, s.E.Google = g.URL+"/gemini", g.URL+"/google"
	var cl tclock
	s.Sleep, s.Waits = cl.sleep, nil // setup.Settle's waits, recorded, not waited
	do(t, s, "setup_add", s.KeysGuide())
	do(t, s, "setup_next", "")
	signIn(t, s)
	do(t, s, "setup_next", "")
	r := waitResult(t, s)
	parts := map[string]map[string]any{}
	for _, p := range r["parts"].([]any) {
		m := p.(map[string]any)
		parts[fmt.Sprint(m["id"])] = m
	}
	for id, want := range map[string]string{"voice_key": "ok 3", "tasks_key": "ok 3", "calendar": "ok 3", "tasks": "later 4", "photos": "refused 1"} {
		p := parts[id]
		got := "refused"
		if p["ok"] == true {
			got = "ok"
		} else if p["later"] == true {
			got = "later"
		}
		if got += fmt.Sprintf(" %v", p["tries"]); got != want {
			t.Errorf("%s: %s, want %s (%v)", id, got, want, p)
		}
	}
	d := fmt.Sprint(r["detail"])
	if r["ok"] != true || !strings.Contains(d, "Tasks is not ready yet: Google is still turning it on") || !strings.Contains(d, "Photos refused me") ||
		!strings.Contains(d, "Calendar") {
		t.Fatalf("the cloud step: %v", r)
	}
	// her keys 2+5 s each, Calendar 2+5 s, Tasks 2+5+10 s, Photos none: 38 s, never waited here (her row's own check,
	// right after, may add its own)
	if w := cl.total(); w < 38*time.Second {
		t.Errorf("waited %v", w)
	}
	cl.mu.Lock()
	for _, w := range cl.waits {
		if w != 2*time.Second && w != 5*time.Second && w != 10*time.Second {
			t.Errorf("a wait of %v", w)
		}
	}
	cl.mu.Unlock()
	if !strings.Contains(said(), "Google is still turning on Tasks") {
		t.Errorf("said: %s", said())
	}
	b, _ := json.Marshal(view(s))
	if strings.Contains(string(b), goodKey) || strings.Contains(string(b), newKey) || strings.Contains(said(), newKey) {
		t.Error("a key in her setup's state or her words")
	}
}

// Long after her projects were made (not fresh), a refusal is said at once: one call, no wait (an API turned off
// stays off; her start's checks are not held up).
func TestNotFreshNoWaits(t *testing.T) {
	s, _, _, _, _ := phone(t, "")
	var cl tclock
	s.Sleep, s.Waits = cl.sleep, nil
	os.WriteFile(s.P.GeminiTasks, []byte("AIza-bad\n"), 0o600)
	gOf[s].Choose([]string{"calendar", "gemini"})
	if r := gOf[s].on(s).keysWork(context.Background()); r.OK || cl.total() != 0 {
		t.Fatalf("a bad key, not fresh: %v, waited %v", r, cl.total())
	}
	gOf[s].cloud.mu.Lock()
	gOf[s].cloud.made = time.Now()
	gOf[s].cloud.mu.Unlock()
	if r := gOf[s].on(s).keysWork(context.Background()); r.OK || cl.total() != 17*time.Second {
		t.Fatalf("CONTROL: fresh: %v, waited %v", r, cl.total())
	}
}
