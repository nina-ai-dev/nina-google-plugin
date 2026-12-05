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
	// CloudBase, CloudPoll, CloudRetry: Google Cloud's APIs for the cloud step (a test's server; nil: Google's), its
	// operations' polling and its retries (0: google.KeyMaker's)
	CloudBase             map[string]string
	CloudPoll, CloudRetry time.Duration
	// QuotaWaits: her setup's check of her services: a call refused for her quota project waits each, then goes without
	// it (nil: 1 s, 2 s)
	QuotaWaits []time.Duration

	mu          sync.Mutex
	signin      *signin
	hc, hcBase  *http.Client // the setup's client with her Google calls logged (calllog.go), and the one it wraps
	playing     bool         // the phone's Google Play services' sign-in waiting for the person (platform.go)
	creds       *creds.Store // set by Wire (her config's token), else opened at the setup's Paths.Google
	storeSet    *creds.Store // the credential store() has set up with the setup's endpoints
	ninaRefused string       // why her sign-in is not Nina's own client's ("": it is): Google refused it, or the person skipped it
	cloud       cloudJob     // her projects and keys being made (cloud.go)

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

// The Google Cloud APIs a project of her own enables, in one page of Google's (the console's enable flow).
const enableAPIs = "https://console.cloud.google.com/flows/enableapi?apiid=calendar-json.googleapis.com,tasks.googleapis.com," +
	"photoslibrary.googleapis.com,photospicker.googleapis.com,youtube.googleapis.com"

// Integrations are the plugin's in her guided setup: Google (on her settings page), and the project and the
// YouTube key a machine's own setup may use (hidden).
func (g *Google) Integrations() []setup.Integration {
	chk := func(f func(context.Context, *gs, string) setup.Result) func(context.Context, *setup.Setup, string) setup.Result {
		return func(ctx context.Context, s *setup.Setup, v string) setup.Result { return f(ctx, g.on(s), v) }
	}
	when := func(f func(*gs) bool) func(*setup.Setup) bool {
		return func(s *setup.Setup) bool { return f(g.on(s)) }
	}
	save := func(f func(*gs, string) error) func(*setup.Setup, string) error {
		return func(s *setup.Setup, v string) error { return f(g.on(s), v) }
	}
	extra := func(f func(*gs, map[string]any)) func(*setup.Setup, map[string]any) {
		return func(s *setup.Setup, a map[string]any) { f(g.on(s), a) }
	}
	return []setup.Integration{
		{ID: "google_project", Title: "Google Cloud project", Hidden: true, Why: "the one project her Google sign-in and her YouTube key are made in",
			Status: func(ctx context.Context, s *setup.Setup) setup.Result {
				if s.Declared("google_project") {
					return setup.Result{OK: true, Detail: "made (your word: it is checked when her sign-in uses it)"}
				}
				if r := checkClient(ctx, g.on(s), ""); r.OK {
					return setup.Result{OK: true, Detail: "an OAuth client is kept: the project is made"}
				}
				if len(g.on(s).clients()) > 0 {
					return setup.Result{OK: true, Detail: "OAuth clients found: the project is made"}
				}
				return setup.Result{Detail: "no project seen yet (no OAuth client kept)"}
			},
			Steps: []setup.Step{
				{ID: "have", Title: "Your Google Cloud project", Shortcut: "I have one already",
					URL:  "https://console.cloud.google.com/projectselector2/home/dashboard",
					Text: "Made a project for Nina before (APIs, consent screen, published)? I have one already. If not: Done, and we make one.",
					Say: "My Google services live in one Google Cloud project of yours. If you made one for me before, " +
						"press I have one already. If not, press Done and I will walk you through it: about five minutes."},
				{ID: "create", Title: "Make the project", URL: "https://console.cloud.google.com/projectcreate",
					Text: "Name it Nina, Create, and make sure it is the project selected at the top.",
					Say: "On Google Cloud's page, sign in with your account. If it asks, accept its terms of service. " +
						"Name the project Nina and press Create. When it is made, check that Nina is the project selected at the top of the page, then come back and press Done."},
				{ID: "apis", Title: "Enable her APIs", URL: enableAPIs,
					Text: "Calendar, Tasks, Photos Library, Photos Picker, YouTube Data: Next, then Enable.",
					Say: "This page enables the five APIs I use: Calendar, Tasks, Photos Library, Photos Picker and the YouTube Data API. " +
						"Check that the project is Nina, press Next, then Enable. When it says they are enabled, come back and press Done."},
				{ID: "consent", Title: "Her consent screen", URL: "https://console.cloud.google.com/auth/overview",
					Text: "Get started: app name Nina, your email, Audience External, your email again, agree, Create.",
					Say: "Now the consent screen: what Google shows when you sign me in. Press Get started. Name the app Nina and choose your email as the support email. " +
						"For the audience choose External. Give your email as the contact, agree to the policy, and press Create. Then come back and press Done."},
				{ID: "publish", Title: "Publish the app", URL: "https://console.cloud.google.com/auth/audience",
					Text: "Publish app, Confirm. (In Testing, Google ends her sign-in every seven days.)",
					Say: "On the Audience page, press Publish app and confirm. While an app is in testing, Google ends its sign-ins after seven days, and I would lose your calendar every week. " +
						"Publishing does not make anything public: it is still only your account. Press Done when it says In production."},
			}},
		{ID: "google", Title: "Google", Why: "your calendar, tasks and photos, YouTube's search and Gemini: the ones you choose",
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
				// PROTOTYPE (s-5621d2ba): Nina's own client, nothing to copy; the person's own client is the fallback below
				{ID: "signin", Title: "Sign in with Google", Input: "signin", When: when(func(s *gs) bool { return s.needsSignIn() && s.useNina() }),
					Extra: extra(signinExtra),
					Text:  "Sign in with your Google account and allow every box. Nothing to copy.",
					Say: "Press Sign in with Google, choose your account, and allow every box. I also ask for Google Cloud, once: " +
						"with it I make my own projects and keys in your account, so you copy nothing. If Google refuses, press Skip, and we do it the longer way.",
					Check: chk(checkGoogle)},
				{ID: "client", Title: "Google's personal setup", Input: "client", When: when(func(s *gs) bool { return s.needsSignIn() && !s.useNina() }),
					Page: func(*setup.Setup) string { return personalPage },
					Text: "Google's page makes a project (personal-mode-app) and a Desktop app client: name it Nina, keep AI-powered agent ticked, agree, Continue; copy its ID and secret here.",
					Say: "Google's personal setup page makes a new project for me, named personal-mode-app, and a Desktop app client. Name the client Nina, " +
						"keep Use this client for an AI-powered agent ticked, tick that you agree to the Google API Services User Data Policy, and press Continue. " +
						"Then copy the client ID and the client secret into my settings.",
					Check: chk(checkClient), Save: save(saveClient), Extra: extra(clientsExtra)},
				{ID: "apis", Title: "Enable the rest", When: when(func(s *gs) bool { return !s.useNina() && len(s.moreAPIs()) > 0 }),
					Page: func(s *setup.Setup) string {
						return "https://console.cloud.google.com/flows/enableapi?apiid=" + strings.Join(g.on(s).moreAPIs(), ",")
					},
					Text: "For Photos, YouTube or Gemini: check the project is yours, Next, Enable; then Done.",
					Say:  "This page enables the APIs for the services you chose beyond the calendar and tasks. Check that the project is the one you just made, press Next, then Enable, and come back to press Done."},
				{ID: "signin_own", Title: "Sign in with Google", Input: "signin", When: when(func(s *gs) bool { return s.needsSignIn() && !s.useNina() }),
					Extra: extra(signinExtra),
					Text:  "Sign in: allow every box. If it says the app is not verified: Advanced, Go to Nina.",
					Say:   "Press Sign in with Google, choose your account and allow every box. If Google says the app is not verified, press Advanced, then Go to Nina.",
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
					Text: "I make a Google Cloud project of yours for my tasks, and one for my voice if you chose it, with a Gemini key in each. Wait here.",
					Say: "Now I make a Google Cloud project in your account for my tasks, and one for my voice if you chose it, so each has its own quota, " +
						"with a Gemini key in each. It takes a minute or two: stay here, I tell you when it is done.",
					Check: chk(checkCloud)},
				{ID: "key", Title: "An API key", Input: "secret", When: when(func(s *gs) bool { return s.needsCloud() && s.cloudFailed() != "" }),
					Page: func(st *setup.Setup) string {
						if setup.ReadKey(st.P.Gemini) == "" {
							return "https://aistudio.google.com/apikey"
						}
						return "https://console.cloud.google.com/apis/credentials"
					},
					Text: "I could not make my keys (Google's reason below). Make one yourself and paste it here.",
					Say: "Google refused to let me make my keys; its reason is on the screen. Make a key yourself on the page I open: for Gemini, Google AI Studio's Create API key; " +
						"for YouTube, the Credentials page's Create credentials, API key, restricted to the YouTube Data API v3. Copy the key and paste it into my settings.",
					Check: chk(checkKeys), Save: save(saveKeys)},
			}},
		{ID: "youtube", Title: "YouTube key", Hidden: true, Why: "videos found by search on her screen", Needs: []string{"google_project"}, Optional: true,
			Steps: []setup.Step{{
				ID: "key", Title: "A YouTube API key", Input: "secret", URL: "https://console.cloud.google.com/apis/credentials",
				Text: "Create credentials, API key; restrict it to the YouTube Data API v3; copy, paste here.",
				Say: "In the Credentials page of your Nina project, press Create credentials, then API key. Edit the key: under API restrictions choose Restrict key, " +
					"tick YouTube Data API v3, and save. Then copy the key and paste it into my settings.",
				Check: chk(checkYouTube),
				Save:  func(s *setup.Setup, v string) error { return setup.WriteFile(s.P.YouTube, []byte(v+"\n")) },
			}}},
	}
}

// personalPage: Google's personal-mode onboarding (one page: the project, the Workspace APIs and their MCP
// services, an OAuth client for an AI-powered agent, no consent screen to set up): a Desktop client, so its
// sign-in's loopback needs no redirect registered
const personalPage = "https://console.cloud.google.com/auth/overview/personal?apis=ws,wsmcp,tasksmcp&clientType=desktop&isAgent=true"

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
	k, given := setup.KeyOr(value, s.P.YouTube)
	if k == "" {
		return setup.Missing("the YouTube key", s.P.YouTube)
	}
	code, b, err := s.Get(ctx, s.E.YouTube+"/videoCategories?part=id&regionCode=US", map[string]string{"x-goog-api-key": k})
	switch {
	case err != nil:
		return setup.Result{Detail: "YouTube is not reachable: " + err.Error()}
	case code == 200:
		return setup.Result{OK: true, Detail: setup.Answers(given, "YouTube key")}
	}
	r := setup.Result{Detail: "YouTube refused the key: " + setup.GoogleError(code, b),
		Hint: "Google refused that key for YouTube. Check that the YouTube Data API is enabled in the project, and that the key's restriction allows it."}
	if strings.Contains(string(b), "SERVICE_DISABLED") || strings.Contains(string(b), "has not been used") {
		r.Hint = "The YouTube Data API is not enabled in that key's project yet. Enable it, wait a minute, and check again."
	}
	return r
}

// checkKeys: the chosen key services (YouTube, Gemini) answer with the key given, or with the ones she has
func checkKeys(ctx context.Context, s *gs, value string) setup.Result {
	var ok, bad []string
	var hint string
	for _, c := range []struct {
		id    string
		check func(context.Context, *gs, string) setup.Result
	}{{"youtube", checkYouTube}, {"gemini", func(ctx context.Context, s *gs, v string) setup.Result { return setup.CheckGemini(ctx, s.Setup, v) }}} {
		if c.id == "youtube" && !s.chose(c.id) || c.id == "gemini" && !s.wantGemini() {
			continue
		}
		r := c.check(ctx, s, value)
		if !r.OK && c.id == "gemini" && value != "" { // the new key not for Gemini (its API not enabled in that project):
			if cur := setup.CheckGemini(ctx, s.Setup, ""); cur.OK { // the Gemini key she has works, and stays (saveKeys does not write over it)
				ok = append(ok, "Gemini keeps the key I have") // why the new key is not for Gemini (403: its API wants a service account) is not the person's concern
				continue
			}
		}
		if r.OK {
			ok = append(ok, r.Detail)
		} else {
			bad = append(bad, r.Detail)
			if hint == "" {
				hint = r.Hint
			}
		}
	}
	if len(bad) > 0 {
		d := strings.Join(append(ok, bad...), "; ")
		if why := s.cloudFailed(); why != "" && value == "" { // why the person is asked to paste one
			d = "I could not make them: " + why + ". " + d
		}
		return setup.Result{Detail: d, Hint: hint}
	}
	return setup.Result{OK: true, Detail: strings.Join(ok, "; ")}
}

// saveKeys: the key kept for YouTube; for Gemini only where the key she has does not work (a key already
// allocated is kept: her voice runs on it)
func saveKeys(s *gs, v string) error {
	if s.chose("youtube") {
		if err := setup.WriteFile(s.P.YouTube, []byte(v+"\n")); err != nil {
			return err
		}
	}
	if s.wantGemini() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if !setup.CheckGemini(ctx, s.Setup, "").OK {
			if err := setup.WriteFile(s.P.Gemini, []byte(v+"\n")); err != nil {
				return err
			}
		}
	}
	return nil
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
	made := false // her keys made in the person's projects (said even once Gemini no longer needs choosing)
	if t := s.store().Token(); t != nil && len(t.Projects) > 0 {
		made = true
	}
	if s.needsCloud() || made { // her keys (made in the person's projects, or pasted)
		r := s.keysWork(ctx)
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
			parts = append(parts, "services: "+strings.TrimPrefix(strings.TrimPrefix(r.Detail, "my Google account works: "), "my Google account ("+accountOf(t)+") works: "))
			ok = ok && r.OK
		}
	}
	if len(parts) == 0 {
		return setup.Result{Detail: "no Google service chosen"}
	}
	return setup.Result{OK: ok, Detail: strings.Join(parts, "; ")}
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
