package binding

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/creds"
	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-live/setup"
)

// Service is one of the person's Google services she may be let use: by the account's sign-in (its scopes)
// or by an API key (YouTube's search, Gemini).
type Service struct {
	ID, Title, Why string
	Scopes         []string // the sign-in's permissions it needs
	APIs           []string // the APIs enabled in the project beyond what Google's personal setup enables
	Key            bool     // used with an API key
	Workspace      []string // its Google API, enabled in her tasks project by the cloud step (its quota the person's: PROTOTYPE s-5621d2ba)
	Off            string   // why it cannot be chosen yet ("": it can)
}

const auth = "https://www.googleapis.com/auth/"

// Services are the Google services her one Google integration offers (the user, 2026-11-28: one card for
// Google, its services by the person's choice). Personal mode's page enables the Workspace APIs; Photos,
// YouTube and Gemini are enabled by the step after it.
var Services = []Service{
	{ID: "calendar", Title: "Calendar", Why: "your events, and the ones she adds", Scopes: []string{auth + "calendar.events"},
		Workspace: []string{"calendar-json.googleapis.com", "calendarmcp.googleapis.com"}}, // her calls: Google's Calendar MCP server (package workspace)
	{ID: "tasks", Title: "Tasks", Why: "your lists and to-dos", Scopes: []string{auth + "tasks"},
		Workspace: []string{"tasks.googleapis.com", "tasksmcp.googleapis.com"}},
	{ID: "photos", Title: "Photos", Why: "her albums, and the photos you pick for her screen",
		Scopes: []string{auth + "photoslibrary.readonly.appcreateddata", auth + "photoslibrary.appendonly", auth + "photospicker.mediaitems.readonly"},
		APIs:   []string{"photoslibrary.googleapis.com", "photospicker.googleapis.com"}},
	{ID: "youtube", Title: "YouTube", Why: "videos found by search, on her screen", Key: true, APIs: []string{"youtube.googleapis.com"}},
	{ID: "gemini", Title: "Gemini", Why: "her tasks: what she thinks and answers with", Key: true, APIs: []string{"generativelanguage.googleapis.com"}},
	// her voice is optional (the maintainer, 2026-12-05): without it no voice project or key is made, and she starts with
	// her microphone off (nina-live: her tasks' key alone)
	{ID: "voice", Title: "Her voice (Gemini Live)", Why: "talking with her; optional: a project and key of its own, and without it you type to her", Key: true},
	// Gmail through Google's Gmail MCP server (package workspace: her search, reading and drafts; never sending): restricted
	// scopes, which Google allows an unverified app (under 100 users) behind its warning (the maintainer, 2026-12-05)
	{ID: "gmail", Title: "Gmail", Why: "your mail: she reads it and writes drafts, never sends (Google warns that Nina's app is not verified yet)",
		Scopes: []string{auth + "gmail.readonly", auth + "gmail.compose"}, Workspace: []string{"gmail.googleapis.com", "gmailmcp.googleapis.com"}},
}

// Scopes are every service's permissions (nina-google-auth's sign-in: all of them).
var Scopes = func() []string {
	var out []string
	for _, sv := range Services {
		out = append(out, sv.Scopes...)
	}
	return out
}()

// Choose sets the services she may use (unknown ids or ones not offered yet: an error, nothing changed).
func (s *gs) Choose(ids []string) error {
	var out []string
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" {
			continue
		}
		sv, ok := service(id)
		if !ok {
			return fmt.Errorf("setup: no Google service %q", id)
		}
		if sv.Off != "" {
			return fmt.Errorf("setup: %s: %s", sv.Title, sv.Off)
		}
		out = append(out, id)
	}
	s.g.cmu.Lock()
	s.g.chosen = out
	s.g.cmu.Unlock()
	return nil
}

// Chosen: the services she may use.
func (s *gs) Chosen() []string {
	s.g.cmu.Lock()
	defer s.g.cmu.Unlock()
	return append([]string(nil), s.g.chosen...)
}

func service(id string) (Service, bool) {
	for _, sv := range Services {
		if sv.ID == id {
			return sv, true
		}
	}
	return Service{}, false
}

func (s *gs) chose(id string) bool {
	for _, c := range s.Chosen() {
		if c == id {
			return true
		}
	}
	return false
}

// scopes: the chosen services' permissions
func (s *gs) scopes() []string {
	var out []string
	for _, id := range s.Chosen() {
		sv, _ := service(id)
		out = append(out, sv.Scopes...)
	}
	return out
}

// needsSignIn: a sign-in for the chosen services, or for the cloud step (her keys made in the person's projects)
func (s *gs) needsSignIn() bool { return len(s.scopes()) > 0 || s.needsCloud() }

// moreAPIs: the APIs the chosen services need beyond personal mode's (Photos, YouTube, Gemini)
func (s *gs) moreAPIs() []string {
	var out []string
	for _, id := range s.Chosen() {
		sv, _ := service(id)
		out = append(out, sv.APIs...)
	}
	return out
}

func (s *gs) servicesView() []map[string]any {
	var out []map[string]any
	for _, sv := range Services {
		e := map[string]any{"id": sv.ID, "title": sv.Title, "why": sv.Why, "on": s.chose(sv.ID)}
		if sv.ID == "gemini" && s.noGeminiKey() { // no key of hers yet: wanted (wantGemini), made by her
			e["on"], e["why"] = true, sv.Why+" (she needs it; I make its key in your own Google projects)"
		}
		if sv.Off != "" {
			e["off"] = sv.Off
		}
		out = append(out, e)
	}
	return out
}

// client is an OAuth client: Google Cloud's download (a Desktop app's "installed", a Web client's "web").
type client struct {
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	AuthURI      string   `json:"auth_uri"`
	TokenURI     string   `json:"token_uri"`
	Redirects    []string `json:"redirect_uris"`
	kind         string
}

func parseClient(b []byte) (client, error) {
	var cf struct {
		Installed *client `json:"installed"`
		Web       *client `json:"web"`
	}
	if err := json.Unmarshal(b, &cf); err != nil {
		return client{}, errors.New("that is not an OAuth client's JSON (Google Cloud's Download JSON)")
	}
	var c client
	switch {
	case cf.Web != nil:
		c, c.kind = *cf.Web, "web"
	case cf.Installed != nil:
		c, c.kind = *cf.Installed, "desktop"
	default:
		return client{}, errors.New("that JSON has no OAuth client in it (\"web\" or \"installed\")")
	}
	if c.ClientID == "" || c.ClientSecret == "" {
		return client{}, errors.New("that client has no id or no secret")
	}
	return c, nil
}

// clients are the OAuth clients' files found (their names: no secret).
func (s *gs) clients() []string {
	dir := setup.Expand(s.P.Clients)
	if dir == "" {
		return nil
	}
	es, _ := os.ReadDir(dir)
	var out []string
	for _, e := range es {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			if _, err := parseClient(b); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	sort.Strings(out)
	return out
}

// theClient: the client chosen or pasted ("file:NAME": one found), else the one kept (s.P.Client)
func (s *gs) theClient(value string) (client, []byte, error) {
	var b []byte
	switch {
	case strings.HasPrefix(value, "file:"):
		name := filepath.Base(strings.TrimPrefix(value, "file:"))
		var err error
		if b, err = os.ReadFile(filepath.Join(setup.Expand(s.P.Clients), name)); err != nil {
			return client{}, nil, fmt.Errorf("no client %s", name)
		}
	case value != "":
		b = []byte(value)
	default:
		var err error
		if b, err = os.ReadFile(setup.Expand(s.P.Client)); err != nil {
			return client{}, nil, errors.New("no OAuth client yet")
		}
	}
	c, err := parseClient(b)
	return c, b, err
}

func (s *gs) redirect() string { return fmt.Sprintf("http://localhost:%d/", s.g.SignInPort) }

// checkClient: an OAuth client given (or kept) that can do her sign-in.
func checkClient(_ context.Context, s *gs, value string) setup.Result {
	c, _, err := s.theClient(value)
	if err != nil {
		if value == "" {
			if why := s.ninaRefusal(); why != "" { // why this step is here at all
				return setup.Result{Detail: why + "; no OAuth client of yours kept yet"}
			}
			return setup.Result{Detail: "no OAuth client kept yet"}
		}
		return setup.Result{Detail: err.Error(), Hint: "That is not the client's file. On the client's page, press Download JSON, open the file, and paste all of it."}
	}
	if c.kind != "desktop" { // Google's personal setup makes a Desktop app client; a Web client (an older setup's) is not this step's
		if value == "" {
			return setup.Result{Detail: "the client kept is a " + c.kind + " client, not the Desktop app client Google's personal setup makes",
				Hint: "On Google's personal setup page press Continue, then copy that client's ID and secret here."}
		}
		return setup.Result{Detail: "that is a " + c.kind + " client; this step needs the Desktop app client Google's personal setup makes",
			Hint: "Copy the client ID and secret from Google's personal setup page (Desktop app), not from another client."}
	}
	r := setup.Result{OK: true, Detail: "an OAuth client (" + c.kind + " app)", Say: "I found your OAuth client."}
	if c.kind == "web" {
		ok := false
		for _, u := range c.Redirects {
			ok = ok || strings.TrimRight(u, "/") == strings.TrimRight(s.redirect(), "/")
		}
		r.Detail += ", redirect " + s.redirect()
		if !ok && len(c.Redirects) > 0 {
			r.Detail += " not among its redirects (as downloaded; add it if Google says redirect_uri_mismatch)"
			r.Say = "I found your OAuth client. Google will need localhost, port 8765, among its redirects: add it on the client's page, then press Next."
		}
	}
	return r
}

// saveClient keeps the client pasted or chosen at s.P.Client.
func saveClient(s *gs, value string) error {
	_, b, err := s.theClient(value)
	if err != nil {
		return err
	}
	return setup.WriteFile(s.P.Client, b)
}

type signin struct {
	url, redirect, state, verifier string
	asked                          []string // the scopes this sign-in asked for
	nina                           bool     // with Nina's own client (its refusal: the person's own client, the fallback)
	srv                            *http.Server
}

// identity: the account's address in the sign-in's id_token (asked with openid email)
var identity = []string{"openid", "email"}

// askScopes: what a sign-in asks for. Signed in already with this client: only the chosen scopes not yet
// granted (Google adds them to the grant: include_granted_scopes), else all the chosen ones; the account's
// address each time.
func (s *gs) askScopes(c client) []string {
	want := append(s.scopes(), s.cloudScopes()...) // Google Cloud's while her keys are missing (cloud.go)
	if t := s.store().Token(); t != nil && t.ClientID == c.ClientID && len(t.Scopes) > 0 {
		if m := creds.Missing(t.Scopes, want); len(m) > 0 {
			want = m
		}
	}
	return append(append([]string(nil), want...), identity...)
}

// startSignIn listens on the loopback port for Google's redirect and puts the sign-in's page on her
// screens (the person opens it in their own browser, on this machine: localhost).
func (s *gs) startSignIn(in *setup.Integration, n int) error {
	c, err := s.clientFor(in.Steps[n].ID)
	if err != nil {
		return errors.New("sign-in: " + err.Error() + " (the step before keeps it)")
	}
	s.stopSignIn()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.g.SignInPort))
	if err != nil {
		return fmt.Errorf("sign-in: port %d is busy (nina-google-auth running?): %w", s.g.SignInPort, err)
	}
	sb, vb := make([]byte, 16), make([]byte, 32)
	rand.Read(sb)
	rand.Read(vb)
	si := &signin{redirect: s.redirect(), state: hex.EncodeToString(sb), verifier: base64.RawURLEncoding.EncodeToString(vb), asked: s.askScopes(c),
		nina: in.Steps[n].ID == "signin"}
	sum := sha256.Sum256([]byte(si.verifier))
	auth := s.E.GoogleAuth
	if c.AuthURI != "" && s.E.GoogleAuth == setup.Google().GoogleAuth {
		auth = c.AuthURI
	}
	si.url = auth + "?" + setup.Query("client_id", c.ClientID, "redirect_uri", si.redirect, "response_type", "code",
		"scope", strings.Join(si.asked, " "), "access_type", "offline", "prompt", "select_account consent", "include_granted_scopes", "true",
		"state", si.state, "code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method", "S256")
	si.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || r.URL.Query().Get("state") != si.state {
			http.Error(w, "not this sign-in", 400)
			return
		}
		msg := s.signedIn(c, si, r.URL.Query())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, signedInPage(msg, r.UserAgent()))
		go func() { time.Sleep(500 * time.Millisecond); s.stopSignIn() }()
	}), ReadHeaderTimeout: 10 * time.Second}
	s.g.mu.Lock()
	s.g.signin = si
	s.g.mu.Unlock()
	go si.srv.Serve(ln)
	go func() { // no sign-in within 15 minutes: closed
		time.Sleep(15 * time.Minute)
		s.g.mu.Lock()
		same := s.g.signin == si
		s.g.mu.Unlock()
		if same {
			s.stopSignIn()
			s.Notify()
		}
	}()
	s.Record("setup", map[string]any{"verb": "signin", "integration": in.ID, "step": in.Steps[n].ID})
	return nil
}

func (s *gs) stopSignIn() {
	s.g.mu.Lock()
	si := s.g.signin
	s.g.signin = nil
	s.g.mu.Unlock()
	if si != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		si.srv.Shutdown(ctx)
		cancel()
	}
}

// signedIn: Google's redirect: the code exchanged for the refresh token, kept, and checked.
func (s *gs) signedIn(c client, si *signin, q url.Values) string {
	r := s.exchange(c, si, q)
	if !r.OK && unreachable(r) {
		// Google's token service not reachable from here now: on a phone, her app is in the background while the
		// browser shows Google's page, and Android may keep it off the network (the Pixel, 2026-11-28: "lookup
		// oauth2.googleapis.com: no such host"). The code stays good for minutes: tried again until she is back
		// in front (or the network is), and the page says to go back to her.
		s.Record("setup", map[string]any{"verb": "signed_in", "ok": false, "detail": "pending: " + r.Detail})
		s.Narrate("Almost done. Go back to Nina, and I finish the sign-in.")
		go s.retryExchange(c, si, q)
		return "Almost done: go back to Nina, she finishes the sign-in there."
	}
	return s.signedInWith(r)
}

// unreachable: the exchange failed for the network, not for Google's answer
func unreachable(r setup.Result) bool {
	return strings.HasPrefix(r.Detail, "Google's token service is not reachable")
}

// retryExchange tries the code again every RetryEvery for up to RetryFor, then says how it went.
func (s *gs) retryExchange(c client, si *signin, q url.Values) {
	every, until := s.g.RetryEvery, time.Now().Add(s.g.RetryFor)
	if every <= 0 {
		every = 3 * time.Second
	}
	if s.g.RetryFor <= 0 {
		until = time.Now().Add(5 * time.Minute)
	}
	for {
		time.Sleep(every)
		r := s.exchange(c, si, q)
		if r.OK || !unreachable(r) || time.Now().After(until) {
			if !r.OK && unreachable(r) {
				r.Hint = "I could not reach Google to finish the sign-in. Check the network, then sign in again."
			}
			s.signedInWith(r)
			return
		}
	}
}

// signedInWith: a sign-in's outcome, on her screens, in her log and said.
func (s *gs) signedInWith(r setup.Result) string {
	s.StepResult("signin", r)
	if r.OK {
		s.WantRestart()
	}
	s.Record("setup", map[string]any{"verb": "signed_in", "ok": r.OK, "detail": r.Detail})
	if r.OK {
		s.restatus() // her Google row: signed in now
	}
	s.Notify()
	if r.OK {
		if r.Say != "" {
			s.Narrate(r.Say)
		} else {
			s.Narrate("You are signed in, and your calendar, tasks and photos answer me. Come back to my settings and press Next.")
		}
		return "Signed in: " + r.Detail + "."
	}
	if r.Hint != "" {
		s.Narrate(r.Hint)
	}
	return "Not signed in: " + r.Detail + "."
}

func (s *gs) exchange(c client, si *signin, q url.Values) setup.Result {
	if e := q.Get("error"); e != "" {
		if si.nina { // Nina's own client refused: the person's own client next (PROTOTYPE s-5621d2ba)
			s.refuseNina(googleRefusal(e))
			return setup.Result{Detail: googleRefusal(e), Hint: "Google refused my own sign-in. Press Skip: we make a sign-in of yours instead, a few more steps."}
		}
		h := "Google stopped the sign-in. Start it again, and allow every box on the consent page."
		if e == "access_denied" {
			h = "The sign-in was refused. If Google said the app is not verified, press Advanced, then Go to the app; if the account is not a test user, add it on the Audience page or publish the app."
		}
		return setup.Result{Detail: "Google said " + e, Hint: h}
	}
	tokenURL := s.E.GoogleToken
	if c.TokenURI != "" && s.E.GoogleToken == setup.Google().GoogleToken {
		tokenURL = c.TokenURI
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	form := url.Values{"code": {q.Get("code")}, "client_id": {c.ClientID}, "client_secret": {c.ClientSecret},
		"redirect_uri": {si.redirect}, "grant_type": {"authorization_code"}, "code_verifier": {si.verifier}}
	req, _ := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http().Do(req)
	if err != nil {
		return setup.Result{Detail: "Google's token service is not reachable: " + err.Error()}
	}
	defer resp.Body.Close()
	var t struct {
		Refresh string `json:"refresh_token"`
		Scope   string `json:"scope"`
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	json.NewDecoder(resp.Body).Decode(&t)
	if t.Refresh == "" {
		return setup.Result{Detail: fmt.Sprintf("no refresh token (%s %s)", t.Error, t.Desc), Hint: "Google gave no lasting sign-in. Start the sign-in again."}
	}
	granted := strings.Fields(t.Scope)
	old := s.store().Token()
	if old != nil && old.ClientID == c.ClientID { // include_granted_scopes: Google's answer has the earlier grant too; kept either way
		granted = creds.Union(granted, old.Scopes)
	}
	if lacking := s.lacking(granted, si.asked); len(lacking) > 0 {
		return setup.Result{Detail: "not allowed: " + joinComma(lacking),
			Hint: "Some boxes on Google's consent page were not ticked. Sign in again and tick all of them."}
	}
	nt := creds.Token{ClientID: c.ClientID, ClientSecret: c.ClientSecret, RefreshToken: t.Refresh, Scopes: granted,
		Account: emailOf(t.IDToken), Granted: time.Now().UTC()}
	if nt.Account == "" && old != nil {
		nt.Account = old.Account
	}
	if old != nil && nt.Account == old.Account { // the person's project her calls count on: theirs still (the same account)
		nt.QuotaProject, nt.Projects = old.QuotaProject, old.Projects
	}
	if err := s.store().Save(nt); err != nil {
		return setup.Result{Detail: "signed in, but the token could not be kept: " + err.Error()}
	}
	return s.afterSignIn(ctx, si.nina, nt)
}

// lacking: the chosen services' scopes, and Google Cloud's when asked, that the grant lacks (short names).
func (s *gs) lacking(granted, asked []string) []string {
	var lacking []string
	for _, sc := range s.scopes() {
		if !contains(granted, sc) {
			lacking = append(lacking, strings.TrimPrefix(sc, "https://www.googleapis.com/auth/"))
		}
	}
	if contains(asked, cloudPlatform) && !contains(granted, cloudPlatform) {
		lacking = append(lacking, "cloud-platform (Google Cloud: to make my keys in your projects)")
	}
	return lacking
}

func joinComma(l []string) string { return strings.Join(l, ", ") }

// afterSignIn: a sign-in kept (nt): her services checked, or, Nina's own client with no project of the person's yet,
// once the cloud step has made them.
func (s *gs) afterSignIn(ctx context.Context, nina bool, nt creds.Token) setup.Result {
	if nina && nt.QuotaProject == "" && s.needsCloud() {
		// Nina's own client, no project of the person's yet: her Calendar, Tasks and Photos are tried once the cloud
		// step has made the person's tasks project (their quota there, not on Nina's sign-in project's)
		d := "signed in"
		if nt.Account != "" {
			d += " as " + nt.Account
		}
		return setup.Result{OK: true, Detail: d + "; your services are checked once my projects are made",
			Say: "You are signed in. Come back to my settings and press Next: I make my projects and keys."}
	}
	return s.googleAPIs(ctx)
}

// checkGoogle: her sign-in (the credential's health: none, invalid_grant, a chosen service's scope missing),
// then each of Google's APIs she uses called with it.
func checkGoogle(ctx context.Context, s *gs, _ string) setup.Result {
	h := s.store().Health(ctx)
	switch h.State {
	case "none":
		return setup.Result{Detail: "not signed in yet"}
	case "invalid_grant":
		return setup.Result{Detail: h.Detail, Hint: "Google has ended that sign-in. Sign in again."}
	case "scope_missing":
		return setup.Result{Detail: h.Detail, Hint: "You chose a service the sign-in does not cover yet. Sign in again: I ask only for what is missing."}
	case "error":
		return setup.Result{Detail: h.Detail}
	}
	return s.googleAPIs(ctx)
}

// googleAPIs: Calendar, Tasks and Photos called with her credential (what each said).
func (s *gs) googleAPIs(ctx context.Context) setup.Result {
	g := google.FromSource(s.store())
	g.HTTP = s.http()
	// her tasks project just made: its owner's permission to carry the calls' quota propagates for minutes (live,
	// 2026-12-05): a refused call waits a little, then goes on the sign-in client's quota, rather than failing her check
	g.QuotaWaits, g.Logf = s.g.QuotaWaits, log.Printf
	if g.QuotaWaits == nil {
		g.QuotaWaits = []time.Duration{time.Second, 2 * time.Second}
	}
	if e := strings.TrimRight(s.E.Google, "/"); e != "" {
		g.CalendarURL, g.TasksURL, g.PhotosURL, g.PickerURL = e+"/calendar", e+"/tasks", e+"/photos", e+"/picker"
	}
	var ok, bad []string
	try := func(name string, f func() error) {
		if err := f(); err != nil {
			m := err.Error()
			if len(m) > 120 {
				m = m[:120] + "…"
			}
			bad = append(bad, name+" ("+m+")")
		} else {
			ok = append(ok, name)
		}
	}
	if _, err := s.store().AccessToken(ctx); err != nil { // the token's refresh tells first
		if errors.Is(err, creds.ErrInvalidGrant) {
			return setup.Result{Detail: err.Error(), Hint: "Google has ended that sign-in. Sign in again."}
		}
		return setup.Result{Detail: err.Error()}
	}
	if s.chose("calendar") {
		try("calendar", func() error { _, err := g.Events(ctx, "primary", 24*time.Hour, 1); return err })
	}
	if s.chose("tasks") {
		try("tasks", func() error { _, err := g.TaskLists(ctx); return err })
	}
	if s.chose("photos") {
		try("photos", func() error { _, err := g.Albums(ctx); return err })
	}
	if len(bad) > 0 {
		r := setup.Result{Detail: "works: " + strings.Join(ok, ", ") + "; fails: " + strings.Join(bad, "; ")}
		r.Hint = "Some of Google's services refused me. Enable their APIs in the project, then check again."
		if len(ok) == 0 {
			r.Detail = "fails: " + strings.Join(bad, "; ")
		}
		return r
	}
	r := setup.Result{OK: true, Detail: "my Google account works: " + strings.Join(ok, ", ")}
	if t := s.store().Token(); t != nil && t.Account != "" {
		r.Detail = "my Google account (" + t.Account + ") works: " + strings.Join(ok, ", ")
	}
	return r
}

// signOut: the sign-in revoked at Google, its file kept as .prev.
func (s *gs) signOut(ctx context.Context) error {
	err := s.store().SignOut(ctx)
	if errors.Is(err, creds.ErrNone) { // nothing to sign out of: nothing changed
		return errors.New("setup: not signed in to Google")
	}
	s.Record("setup", map[string]any{"verb": "signout", "integration": "google", "ok": err == nil})
	if err != nil && !strings.HasPrefix(err.Error(), "Google's revocation") {
		return err
	}
	s.SetStatus("google", setup.Result{Detail: "signed out (the old sign-in kept as google-token.json.prev)"})
	s.WantRestart() // her agenda and albums stop using it at her next start
	s.Narrate("I have signed out of your Google account. Your calendar, tasks and photos are no longer mine until you sign in again.")
	return err
}

// googleView: the sign-in as her screens show it (nothing secret)
func (s *gs) googleView() map[string]any {
	t := s.store().Token()
	v := map[string]any{"signed_in": t != nil}
	if t != nil {
		v["account"] = t.Account
		if !t.Granted.IsZero() {
			v["granted"] = t.Granted.Format(time.RFC3339)
		}
		var sc []string
		for _, x := range t.Scopes {
			if strings.HasPrefix(x, auth) {
				sc = append(sc, strings.TrimPrefix(x, auth))
			}
		}
		v["scopes"] = sc
	}
	if _, err := os.Stat(setup.Expand(s.P.Google) + ".prev"); err == nil {
		v["prev"] = true
	}
	return v
}

// emailOf: the email claim of an id_token (from Google's token endpoint, over TLS: read, not verified)
func emailOf(idToken string) string {
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var c struct {
		Email string `json:"email"`
	}
	json.Unmarshal(b, &c)
	return c.Email
}

func contains(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// googleAct: the Google integration's own verbs (setup_services, setup_signout, setup_signin).
func googleAct(ctx context.Context, s *gs, verb, arg string) (bool, error) {
	switch verb {
	case "skip": // Nina's own sign-in skipped: the person's own client's steps instead (the engine moves on)
		if in, n, ok := s.Current(); ok && in.ID == "google" {
			switch {
			case in.Steps[n].ID == "signin" && s.ninaRefusal() == "":
				if t := s.store().Token(); t == nil || (t.ClientID != s.g.ClientID && t.Source != creds.SourcePlay) { // signed in with it already: on, as signed in
					s.refuseNina("you skipped Nina's own sign-in")
				}
			case in.Steps[n].ID == "cloud" && s.cloudFailed() == "": // the keys made by her skipped: pasted ones instead
				s.g.cloud.mu.Lock()
				s.g.cloud.err = "you skipped it"
				s.g.cloud.mu.Unlock()
			}
		}
		return false, nil
	case "services": // the Google services she may use ("calendar,tasks,photos")
		if err := s.Choose(strings.Split(arg, ",")); err != nil {
			return true, err
		}
		s.Record("setup", map[string]any{"verb": "services", "integration": "google", "services": s.Chosen()})
		s.Recheck(ctx, "services")
		return true, nil
	case "signout": // Google's sign-in revoked, its file kept as .prev
		return true, s.signOut(ctx)
	case "signin": // Google's sign-in started: its page for the person's browser
		in, n, ok := s.Current()
		if !ok || in.Steps[n].Input != "signin" {
			return false, nil // not on a sign-in step: the engine says so
		}
		if in.Steps[n].ID == "signin" { // Nina's own: the phone's Google Play services first, when there
			if p := platformAvailable(); p != nil && s.useNina() {
				s.stopSignIn()
				s.g.mu.Lock()
				already := s.g.playing
				s.g.playing = true
				s.g.mu.Unlock()
				if !already {
					s.Record("setup", map[string]any{"verb": "signin", "integration": in.ID, "step": in.Steps[n].ID, "via": "android-play"})
					go s.platformSignIn(p, in, n)
				}
				return true, nil
			}
		}
		return true, s.startSignIn(in, n)
	}
	return false, nil
}

// googleViewOf: what the Google integration adds to the setup's view (under the setup's lock).
func googleViewOf(s *gs, v map[string]any) {
	v["google_services"] = s.servicesView()
	v["google"] = s.googleView()
	if l, ok := v["integrations"].([]map[string]any); ok { // her Google row: what was chosen, not every service offered
		for _, e := range l {
			if e["id"] == "google" {
				e["why"] = s.chosenSummary()
			}
		}
	}
}

// clientsExtra, signinExtra: the client step's files found, the sign-in step's page (under the setup's lock).
func clientsExtra(s *gs, a map[string]any) { a["clients"] = s.clients() }

func signinExtra(s *gs, a map[string]any) {
	s.g.mu.Lock() // the sign-ins' goroutines set them
	defer s.g.mu.Unlock()
	if s.g.signin != nil {
		a["signin"] = map[string]any{"url": s.g.signin.url, "redirect": s.g.signin.redirect}
	} else if s.g.playing {
		a["signin"] = map[string]any{"via": creds.SourcePlay, "waiting": true} // Google's screens over her app
	}
}

// signedInPage is the loopback's answer in the person's browser. On Android, with the app's return address set
// (SetReturnURL), it brings her app back after a moment, a "Back to Nina" button if the browser does not; elsewhere
// (a desktop) the tab can be closed.
func signedInPage(msg, userAgent string) string {
	head := "<!doctype html><meta name=viewport content='width=device-width'><body style='font:18px system-ui;padding:2em'>" + htmlEscape(msg)
	if u := returnURL(); u != "" && strings.Contains(userAgent, "Android") {
		return head + fmt.Sprintf("<p><a id=back href=\"%s\" style='display:inline-block;padding:.8em 1.4em;border-radius:.6em;background:#1a73e8;color:#fff;text-decoration:none'>Back to Nina</a>"+
			"<script>setTimeout(function(){location.href=%q},800)</script></body>", htmlEscape(u), u)
	}
	return head + "<p>You can close this tab: Nina goes on.</body>"
}
