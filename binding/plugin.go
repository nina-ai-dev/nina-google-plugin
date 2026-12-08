// Package binding is the Google Services plugin's Go part (nina-live docs/design/plugins.md, registry.md:
// step 3b): her Google integration in her guided setup (its services by the person's choice, the personal-mode
// project, the sign-in, the YouTube key) and her Google backends (her agenda on the calendar and tasks, the read
// tools' lists and calendars, the albums and the Picker, YouTube's videos). It registers itself as
// google-services; the deployment's binary links it, and it acts where the deployment lists the plugin.
package binding

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/creds"
	"github.com/nina-ai-dev/nina-live/plugin"
	"github.com/nina-ai-dev/nina-live/setup"
)

// Name is the plugin's (plugin.yaml's).
const Name = "google-services"

func init() { plugin.Register(New()) }

// Google is the plugin: its sign-in's state and its services chosen, one credential for its setup and its
// backends (the one holder of the token: a sign-in reaches her agenda).
type Google struct {
	// SignInPort: the loopback port of Google's redirect (http://localhost:PORT/, the Desktop client's)
	SignInPort int
	// RetryEvery, RetryFor: a sign-in whose code could not reach Google's token service is tried again this often,
	// this long (0: 3 s, 5 minutes): a phone's app in the background while the browser shows Google
	RetryEvery, RetryFor time.Duration

	// ClientID, ClientFiles: Nina's own sign-in client (cloud.go: NinaDesktopClientID, NinaClientFiles; a test's)
	ClientID    string
	ClientFiles []string
	// CloudBase, CloudPoll: Google Cloud's APIs for the cloud step (a test's server; nil: Google's) and its operations'
	// polling (0: google.KeyMaker's). Its retries while Google settles what was just made: the setup's Waits and Sleep
	// (nina-live setup.Settle: three, 2 s, 5 s, 10 s)
	CloudBase map[string]string
	CloudPoll time.Duration
	// UserInfo: Google's userinfo (the token's own account; "": https://www.googleapis.com/oauth2/v3/userinfo)
	UserInfo string
	// QuotaWaits: her setup's check of her services: a call refused for her quota project waits each, then goes without
	// it (nil: 1 s, 2 s)
	QuotaWaits []time.Duration

	mu         sync.Mutex
	signin     *signin
	hc, hcBase *http.Client // the setup's client with her Google calls logged (calllog.go), and the one it wraps
	playing    bool         // the phone's Google Play services' sign-in waiting for the person (platform.go)
	creds      *creds.Store // set by Wire (her config's token), else opened at the setup's Paths.Google
	storeSet   *creds.Store // the credential store() has set up with the setup's endpoints
	cloud      cloudJob     // her projects and keys being made (cloud.go)

	cmu    sync.Mutex
	chosen []string // the services the person lets her use (Services' ids)
}

// New is the plugin with its defaults: the sign-in on port 8765, Calendar, Tasks and Photos chosen.
func New() *Google {
	return &Google{SignInPort: 8765, chosen: []string{"calendar", "tasks", "photos", "voice"},
		ClientID: NinaDesktopClientID, ClientFiles: NinaClientFiles}
}

func (g *Google) Name() string { return Name }

// gs is the setup engine with Google's state: the setup's code's receiver (setup.go).
type gs struct {
	*setup.Setup
	g *Google
}

func (g *Google) on(s *setup.Setup) *gs { return &gs{s, g} }

// store is her credential with the setup's endpoints (the SITL's or a test's fake Google).
func (s *gs) store() *creds.Store {
	hc := s.http()
	s.g.mu.Lock()
	if s.g.creds == nil {
		s.g.creds = creds.Open(setup.Expand(s.P.Google))
	}
	c := s.g.creds
	if s.g.storeSet != c { // set up once per credential (each call setting it again raced with the cloud step's own calls)
		s.g.storeSet = c
		c.Want = s.scopes
		if s.E.GoogleToken != "" {
			c.TokenURL = s.E.GoogleToken
		}
		if s.E.GoogleRevoke != "" {
			c.RevokeURL = s.E.GoogleRevoke
		}
		c.HTTP = hc
	}
	if c.Platform == nil {
		c.Platform = platformAuth()
	}
	s.g.mu.Unlock()
	return c
}

// Creds is the plugin's credential (her Google token), once its setup or its backends opened it.
func (g *Google) Creds() *creds.Store {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.creds
}

// UseCreds: the credential the plugin's setup and backends share (a test's, the app's).
func (g *Google) UseCreds(c *creds.Store) {
	g.mu.Lock()
	g.creds = c
	g.mu.Unlock()
}

// Choose sets the services she may use (unknown ids or ones not offered yet: an error, nothing changed).
func (g *Google) Choose(ids []string) error { return (&gs{g: g}).Choose(ids) }

// Chosen: the services she may use.
func (g *Google) Chosen() []string { return (&gs{g: g}).Chosen() }

// Integrations are the plugin's in her guided setup: Google (on her settings page): the services chosen, her sign-in
// with Nina's own client, her keys made in the person's own projects. No other way (the maintainer, 2026-12-05: no
// client of the person's, no key pasted): a refusal is said with Google's reason, and tried again.
func (g *Google) Integrations() []setup.Integration {
	chk := func(f func(context.Context, *gs, string) setup.Result) func(context.Context, *setup.Setup, string) setup.Result {
		return func(ctx context.Context, s *setup.Setup, v string) setup.Result { return f(ctx, g.on(s), v) }
	}
	when := func(f func(*gs) bool) func(*setup.Setup) bool {
		return func(s *setup.Setup) bool { return f(g.on(s)) }
	}
	extra := func(f func(*gs, map[string]any)) func(*setup.Setup, map[string]any) {
		return func(s *setup.Setup, a map[string]any) { f(g.on(s), a) }
	}
	return []setup.Integration{
		{ID: "google", Title: "Google", Why: "the Google services you choose", // her row: the ones chosen (googleViewOf)
			Status: func(ctx context.Context, s *setup.Setup) setup.Result { return googleStatus(ctx, g.on(s)) },
			Act: func(ctx context.Context, s *setup.Setup, verb, arg string) (bool, error) {
				return googleAct(ctx, g.on(s), verb, arg)
			},
			View:  func(s *setup.Setup, v map[string]any) { googleViewOf(g.on(s), v) },
			Close: func(s *setup.Setup) { g.on(s).stopSignIn() },
			Steps: []setup.Step{
				{ID: "services", Title: "What I may use", Input: "services",
					Text:  "Tick the Google services I may use. Her voice is optional.",
					Say:   "Choose which of your Google services I may use, then press Next. My voice is optional: without it, you type to me.",
					Check: chk(checkServices)},
				// PROTOTYPE (s-5621d2ba): Nina's own client (her phone's Google Play services, else the browser's
				// loopback), nothing to copy, and no other way (the maintainer, 2026-12-05)
				{ID: "signin", Title: "Sign in with Google", Input: "signin", When: when((*gs).needsSignIn),
					Extra: extra(signinExtra),
					Text:  "Sign in with your Google account and allow every box. Nothing to copy.",
					Say: "Press Sign in with Google, choose your account, and allow every box. I also ask for Google Cloud, once: " +
						"with it I make my own projects and keys in your account, so you copy nothing. If Google refuses, I tell you why, and you sign in again.",
					Check: chk(checkGoogle)},
				{ID: "cloud", Title: "My keys, in your projects", Input: "cloud", When: when((*gs).needsCloud),
					// Google Cloud's console only to accept its terms (the one failure the person fixes there); else no page:
					// "Next" after the sign-in opened the console's home (the maintainer on the local harness, 2026-12-05)
					Page: func(st *setup.Setup) string {
						if strings.Contains(g.on(st).cloudFailed(), "terms of service") {
							return "https://console.cloud.google.com/"
						}
						return ""
					},
					Text: "I make a Google Cloud project of yours for my tasks, and one for my voice if you chose it, with a Gemini key in each (and YouTube's, if chosen). Wait here.",
					Say: "Now I make a Google Cloud project in your account for my tasks, and one for my voice if you chose it, so each has its own quota, " +
						"with a Gemini key in each. It takes a minute or two: stay here, I tell you when it is done.",
					Check: chk(checkCloud)},
			}},
	}
}

func checkServices(_ context.Context, s *gs, _ string) setup.Result {
	var titles []string
	for _, id := range s.Chosen() {
		sv, _ := service(id)
		titles = append(titles, sv.Title)
	}
	if len(titles) == 0 {
		return setup.Result{Detail: "nothing chosen", Hint: "Tick at least one of the services."}
	}
	return setup.Result{OK: true, Detail: "chosen: " + strings.Join(titles, ", "), Say: "You chose " + andList(titles) + "."}
}

// checkYouTube: the key reads YouTube's video categories (1 unit of the day's quota).
func checkYouTube(ctx context.Context, s *gs, value string) setup.Result {
	r, _, _ := youTube(ctx, s, value)
	return r
}

// youTube: checkYouTube with YouTube's answer (its status, 0: not reachable, and its body) for a key just made
func youTube(ctx context.Context, s *gs, value string) (setup.Result, int, []byte) {
	k, given := setup.KeyOr(value, s.P.YouTube)
	if k == "" {
		return setup.Missing("the YouTube key", s.P.YouTube), 0, nil
	}
	code, b, err := s.Get(ctx, s.E.YouTube+"/videoCategories?part=id&regionCode=US", map[string]string{"x-goog-api-key": k})
	switch {
	case err != nil:
		return setup.Result{Detail: "YouTube is not reachable: " + err.Error()}, 0, nil
	case code == 200:
		return setup.Result{OK: true, Detail: setup.Answers(given, "YouTube key")}, code, b
	}
	r := setup.Result{Detail: "YouTube refused the key: " + setup.GoogleError(code, b),
		Hint: "Google refused that key for YouTube. Check that the YouTube Data API is enabled in the project, and that the key's restriction allows it."}
	if strings.Contains(string(b), "SERVICE_DISABLED") || strings.Contains(string(b), "has not been used") {
		r.Hint = "The YouTube Data API is not enabled in that key's project yet. Enable it, wait a minute, and check again."
	}
	return r, code, b
}

// googleStatus: each part the chosen services need, as it is now (her setup's Google row): the sign-in ("signed in
// as X"), her keys ("keys in your projects …"), her services ("services: …"); OK when every part works. Recomputed
// after the sign-in and after the cloud step (restatus), not only at her start (the maintainer, 2026-12-05: the row
// said "not signed in yet" while she was).
func googleStatus(ctx context.Context, s *gs) setup.Result {
	var parts []string
	ok := true
	signedIn := false
	if s.needsSignIn() {
		h := s.store().Health(ctx)
		switch h.State {
		case "ok", "scope_missing":
			signedIn = true
			parts = append(parts, h.Detail)
			ok = ok && h.State == "ok"
		default:
			parts = append(parts, h.Detail)
			ok = false
		}
	}
	var each []setup.Part // per part: her keys, her services (ready, not ready yet, refused)
	made := false         // her keys made in the person's projects (said even once Gemini no longer needs choosing)
	if t := s.store().Token(); t != nil && len(t.Projects) > 0 {
		made = true
	}
	if s.needsCloud() || made { // her keys (made in the person's projects; an older install's own)
		r := s.keysWork(ctx)
		each = append(each, r.Parts...)
		d := r.Detail
		if t := s.store().Token(); r.OK && t != nil && len(t.Projects) > 0 {
			var ids []string
			for _, role := range []string{"voice", "tasks"} {
				if id := t.Projects[role]; id != "" {
					ids = append(ids, id)
				}
			}
			d = "keys in your projects " + strings.Join(ids, ", ")
		} else if !r.OK && setup.ReadKey(s.tasksKeyPath()) == "" && setup.ReadKey(s.P.Gemini) == "" {
			d = "her keys not made yet"
		}
		parts = append(parts, d)
		ok = ok && r.OK
	}
	if signedIn && len(s.scopes()) > 0 {
		t := s.store().Token()
		switch {
		case t != nil && t.QuotaProject == "" && s.needsCloud() && (t.ClientID == s.g.ClientID || t.Source == creds.SourcePlay):
			parts = append(parts, "services: checked once her projects are made")
			ok = false
		default:
			r := s.googleAPIs(ctx)
			each = append(each, r.Parts...)
			parts = append(parts, "services: "+strings.TrimPrefix(strings.TrimPrefix(r.Detail, "my Google account works: "), "my Google account ("+accountOf(t)+") works: "))
			ok = ok && r.OK
		}
	}
	if len(parts) == 0 {
		return setup.Result{Detail: "no Google service chosen"}
	}
	return setup.Result{OK: ok, Detail: strings.Join(parts, "; "), Parts: each}
}

func accountOf(t *creds.Token) string {
	if t == nil {
		return ""
	}
	return t.Account
}

// restatus: her setup's Google row recomputed now (a sign-in kept, her keys made), in the background.
func (s *gs) restatus() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.SetStatus("google", googleStatus(ctx, s))
		s.Notify()
	}()
}

// chosenSummary: what her setup's Google row says she is given: the services chosen (Gemini while she has no key).
func (s *gs) chosenSummary() string {
	var t []string
	for _, sv := range Services {
		if s.chose(sv.ID) || sv.ID == "gemini" && s.wantGemini() {
			t = append(t, sv.Title)
		}
	}
	switch len(t) {
	case 0:
		return "no Google service chosen yet"
	case 1:
		return t[0]
	}
	return strings.Join(t[:len(t)-1], ", ") + " and " + t[len(t)-1]
}

func andList(xs []string) string {
	switch len(xs) {
	case 0:
		return "nothing"
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}
