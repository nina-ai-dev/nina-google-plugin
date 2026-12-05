package binding

// PROTOTYPE (s-5621d2ba "gemini-without-paste"): her Google integration without anything copied by the person.
//
//  1. A sign-in with Nina's own OAuth client (project nina-ai-labs-sign-in, a Desktop app client: a loopback port and
//     PKCE, on a desktop and on her phone alike), asking for the chosen services' permissions and, while her keys are
//     missing, Google Cloud's (cloud-platform). The person's own client (Google's personal setup, pasted) stays as the
//     fallback: Nina's client not shipped here, or refused by Google (its consent screen is in Testing: only its test
//     users may sign in until it is published).
//  2. Two projects of the person's own (google.Provision): one for her voice (Gemini Live), one for her tasks and search
//     (Gemini Flash) and the Workspace APIs chosen, so each has its own quota, and nobody's quota is Nina's.
//  3. A Gemini key in each, restricted to the Gemini API, written to her voice's and her tasks' key files (0600, the
//     setup's WriteFile: the old one kept as .prev); YouTube's key in the tasks project when YouTube is chosen.
//  4. Her Google calls carry x-goog-user-project = her tasks project (creds.Token.QuotaProject).
//
// The pasted key step stays as the fallback, Google's refusal shown in it.

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-live/setup"
)

// Nina's own OAuth clients (project nina-ai-labs-sign-in). Only their ids are here: an installed app's secret is not
// truly secret (Google says so), but it is not committed either: the Desktop client's JSON is read at run time from
// NinaClientFiles.
//
// TODO(ci): the release build puts the Desktop client's JSON in the APK's assets (nina/nina-signin-desktop.json, the
// app's files' ~/nina/ on the phone) from a CI secret (e.g. NINA_SIGNIN_DESKTOP_JSON, written by nina-pocket's build.sh
// when set); a desktop keeps it at ~/.config/nina/nina-signin-desktop.json (mode 600).
const (
	NinaDesktopClientID = "398407533654-m2ajchvqjrk3ff8la1sekdlup4f9smg7.apps.googleusercontent.com"
	// NinaAndroidClientID: the Android client (package live.nina.pocket, the release key's SHA-1) for Google Play
	// services' AuthorizationClient: not used by this prototype (the phone signs in through its browser, loopback)
	NinaAndroidClientID = "398407533654-ns1hm8dhlsunji8lj0gbv98cv3485vgl.apps.googleusercontent.com"
)

// NinaClientFiles: where Nina's own Desktop client's JSON is looked for, the first found.
var NinaClientFiles = []string{"~/.config/nina/nina-signin-desktop.json", "~/nina/nina-signin-desktop.json"}

const cloudPlatform = auth + "cloud-platform"

// ninaClient is Nina's own sign-in client, when its JSON is here (and is that client).
func (s *gs) ninaClient() (client, bool) {
	for _, f := range s.g.ClientFiles {
		b, err := os.ReadFile(setup.Expand(f))
		if err != nil {
			continue
		}
		c, err := parseClient(b)
		if err == nil && c.kind == "desktop" && c.ClientID == s.g.ClientID {
			return c, true
		}
	}
	return client{}, false
}

// useNina: her sign-in is Nina's own client's (it is here, and Google has not refused it, nor the person skipped it)
func (s *gs) useNina() bool {
	if _, ok := s.ninaClient(); !ok && platformAvailable() == nil { // her phone's Google Play services: no client file needed
		return false
	}
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	return s.g.ninaRefused == ""
}

func (s *gs) refuseNina(why string) {
	s.g.mu.Lock()
	s.g.ninaRefused = why
	s.g.mu.Unlock()
}

func (s *gs) ninaRefusal() string {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	return s.g.ninaRefused
}

// wantGemini: her Gemini keys are this integration's to make: Gemini chosen, or she has no Gemini key at all (her
// setup mode: her tasks cannot run without one)
func (s *gs) wantGemini() bool { return s.chose("gemini") || s.noGeminiKey() }

// noGeminiKey: neither her voice's key file nor her tasks' has a key
func (s *gs) noGeminiKey() bool {
	return setup.ReadKey(s.P.Gemini) == "" && setup.ReadKey(s.tasksKeyPath()) == ""
}

// twoKeys: her config has a tasks key file of its own (a phone); else one file for both (a desktop)
func (s *gs) twoKeys() bool {
	return s.P.GeminiTasks != "" && setup.Expand(s.P.GeminiTasks) != setup.Expand(s.P.Gemini)
}

// tasksKeyPath: the file of her tasks' Gemini key (the voice's on a desktop: one for both)
func (s *gs) tasksKeyPath() string {
	if s.twoKeys() {
		return s.P.GeminiTasks
	}
	return s.P.Gemini
}

// wantVoice: her voice's project and key are made too (her voice chosen: optional; else her tasks' alone)
func (s *gs) wantVoice() bool { return s.wantGemini() && s.chose("voice") }

// needsCloud: the step that makes her projects and keys applies
func (s *gs) needsCloud() bool { return s.wantGemini() || s.chose("youtube") }

// keysMissing: a key the cloud step makes has no file yet (the sign-in then asks for Google Cloud's permission too)
func (s *gs) keysMissing() bool {
	if s.wantGemini() && (setup.ReadKey(s.tasksKeyPath()) == "" || (s.wantVoice() && setup.ReadKey(s.P.Gemini) == "")) {
		return true
	}
	return s.chose("youtube") && setup.ReadKey(s.P.YouTube) == ""
}

// cloudJob is the making of her projects and keys, in the background (a minute or two: Google's operations).
type cloudJob struct {
	mu       sync.Mutex
	running  bool
	progress string
	result   *setup.Result
	err      string // the last failure's reason ("": none): the pasted key's step shows it
}

func (j *cloudJob) state() (running bool, progress string, r *setup.Result) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.running, j.progress, j.result
}

func (s *gs) cloudFailed() string {
	j := &s.g.cloud
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

// keysWork: the keys she has (the voice's, her tasks', YouTube's as chosen) answer; nothing: what is missing
func (s *gs) keysWork(ctx context.Context) setup.Result {
	var ok, bad []string
	if s.wantGemini() {
		if s.wantVoice() || !s.twoKeys() || setup.ReadKey(s.P.Gemini) != "" {
			if r := setup.CheckGemini(ctx, s.Setup, ""); r.OK || busy(r) {
				ok = append(ok, "the voice's Gemini key works")
			} else {
				bad = append(bad, "the voice's Gemini key: "+r.Detail)
			}
		}
		if s.twoKeys() {
			if k := setup.ReadKey(s.P.GeminiTasks); k == "" {
				bad = append(bad, "her tasks' Gemini key: not set")
			} else if r := setup.CheckGemini(ctx, s.Setup, k); r.OK || busy(r) {
				ok = append(ok, "her tasks' Gemini key works")
			} else {
				bad = append(bad, "her tasks' Gemini key: "+r.Detail)
			}
		}
	}
	if s.chose("youtube") {
		if r := checkYouTube(ctx, s, ""); r.OK {
			ok = append(ok, r.Detail)
		} else {
			bad = append(bad, r.Detail)
		}
	}
	if len(bad) > 0 {
		return setup.Result{Detail: strings.Join(append(bad, ok...), "; ")}
	}
	return setup.Result{OK: true, Detail: strings.Join(ok, "; ")}
}

// checkCloud: the cloud step. The keys she has work: done. Else her projects and keys are made in the background
// (started here once; the step's result comes when it is done, said and on her screens).
func checkCloud(ctx context.Context, s *gs, _ string) setup.Result {
	j := &s.g.cloud
	if running, progress, _ := j.state(); running {
		return setup.Result{Detail: "working: " + progress + "…"}
	}
	if r := s.keysWork(ctx); r.OK {
		return setup.Result{OK: true, Detail: r.Detail, Say: "The keys I have work: nothing to make. Press Next."}
	}
	t := s.store().Token()
	if t == nil {
		return setup.Result{Detail: "not signed in to Google yet", Hint: "Go back, and sign in with Google first."}
	}
	if !contains(t.Scopes, cloudPlatform) {
		return setup.Result{Detail: "the sign-in does not allow Google Cloud yet (needed once, to make your projects and keys)",
			Hint: "Go back and sign in again: allow Google Cloud on the consent page."}
	}
	j.mu.Lock()
	j.running, j.progress, j.result = true, "starting", nil
	j.mu.Unlock()
	go s.runCloud()
	if !s.wantVoice() {
		return setup.Result{Detail: "making your project and its key (a minute or two)…"}
	}
	return setup.Result{Detail: "making your two projects and their keys (a minute or two)…"}
}

// runCloud makes her projects and keys, saves them, and tells how it went.
func (s *gs) runCloud() {
	j := &s.g.cloud
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	voice := s.wantVoice() // before her keys are written (they decide it after)
	r := s.provision(ctx, func(step string) {
		j.mu.Lock()
		j.progress = step
		j.mu.Unlock()
		s.StepResult("cloud", setup.Result{Detail: "working: " + step + "…"})
		s.Notify()
	})
	j.mu.Lock()
	j.running, j.result = false, &r
	if r.OK {
		j.err = ""
	} else {
		j.err = r.Detail
	}
	j.mu.Unlock()
	s.StepResult("cloud", r)
	s.Record("setup", map[string]any{"verb": "cloud", "integration": "google", "ok": r.OK, "detail": r.Detail})
	if r.OK {
		s.restatus() // her Google row: her keys made, her services checked on her project
	}
	s.Notify()
	if r.OK {
		if voice {
			s.Narrate("I made my Google Cloud projects in your account, one for my voice and one for my tasks, and a key in each. Press Next.")
		} else {
			s.Narrate("I made my Google Cloud project for my tasks in your account, and its key. Press Next.")
		}
	} else if r.Hint != "" {
		s.Narrate(r.Hint)
	}
}

// provision: the projects and keys made (or found), the keys written, the tasks project kept as her calls' quota.
func (s *gs) provision(ctx context.Context, progress func(string)) setup.Result {
	tok, err := s.store().AccessToken(ctx)
	if err != nil {
		return setup.Result{Detail: "no access to Google: " + err.Error(), Hint: "Go back and sign in again."}
	}
	voice, gemini := s.wantVoice(), s.wantGemini() // as chosen now (the keys written below change what they say)
	var apis []string
	for _, id := range s.Chosen() {
		sv, _ := service(id)
		apis = append(apis, sv.Workspace...)
		if sv.ID != "youtube" && sv.ID != "gemini" {
			apis = append(apis, sv.APIs...)
		}
	}
	var known map[string]string
	if t := s.store().Token(); t != nil {
		known = t.Projects
	}
	p := &google.Provision{Token: tok, HTTP: s.http(), Base: s.g.CloudBase, Poll: s.g.CloudPoll, RetryFor: s.g.CloudRetry,
		TasksAPIs: apis, YouTube: s.chose("youtube") && setup.ReadKey(s.P.YouTube) == "", Progress: progress, NoVoice: !voice,
		Known: known, Logf: log.Printf,
		Remember: func(role, id string) { // kept at once: a later run (or this one failing further on) asks for it by id
			if err := s.store().RememberProject(role, id); err != nil {
				log.Printf("google: the %s project %s not remembered: %v", role, id, err)
			}
		}}
	out, err := p.Run(ctx)
	if err != nil {
		if google.TermsNotAccepted(err) {
			return setup.Result{Detail: "Google Cloud's terms of service are not accepted for this account yet",
				Hint: "Open the page: Google Cloud asks you to accept its terms of service, once. Accept them, come back, and press Check."}
		}
		m := err.Error()
		if len(m) > 300 {
			m = m[:300] + "…"
		}
		return setup.Result{Detail: "Google refused: " + m,
			Hint: "Google refused to make my projects or keys. Press Check to try again, or Skip this step: then you paste a key yourself."}
	}
	write := func(path, key string) error {
		if path == "" || key == "" {
			return nil
		}
		return setup.WriteFile(path, []byte(key+"\n"))
	}
	tasksPath := s.P.GeminiTasks
	if tasksPath == "" || setup.Expand(tasksPath) == setup.Expand(s.P.Gemini) {
		tasksPath = "" // one file for both in her config (a desktop): it keeps the voice's key
	}
	switch {
	case voice:
		if err := write(s.P.Gemini, out.VoiceKey); err != nil {
			return setup.Result{Detail: "the voice key was made, but not kept: " + err.Error()}
		}
		if err := write(tasksPath, out.TasksKey); err != nil {
			return setup.Result{Detail: "the tasks key was made, but not kept: " + err.Error()}
		}
	case gemini: // no voice wanted: her tasks' key alone (a desktop's one file holds it)
		if err := write(s.tasksKeyPath(), out.TasksKey); err != nil {
			return setup.Result{Detail: "the tasks key was made, but not kept: " + err.Error()}
		}
	}
	if err := write(s.P.YouTube, out.YouTubeKey); err != nil {
		return setup.Result{Detail: "the YouTube key was made, but not kept: " + err.Error()}
	}
	if err := s.store().SetQuotaProject(out.TasksProject); err != nil {
		return setup.Result{Detail: "the keys are kept, but not her calls' project: " + err.Error()}
	}
	s.WantRestart()
	d := "your projects " + out.VoiceProject + " (voice) and " + out.TasksProject + " (tasks)"
	if out.VoiceProject == "" {
		d = "your project " + out.TasksProject + " (tasks; no voice wanted)"
	}
	if len(out.Made) > 0 {
		d += ", made now"
	} else {
		d += ", found again"
	}
	d += "; her keys kept"
	if tasksPath == "" && voice {
		d += " (her config names one key file: her tasks use the voice's)"
	}
	return setup.Result{OK: true, Detail: d}
}

// busy: Gemini answered 503 (its models in high demand: live, 2026-12-05): the key is good, Google is busy
func busy(r setup.Result) bool { return strings.Contains(r.Detail, "refused the key: 503 ") }

// googleRefusal: why Google refused a sign-in, said plainly (the redirect's error)
func googleRefusal(e string) string {
	if e == "access_denied" {
		return "Google refused the sign-in (access_denied: while Nina's app is in testing, only its test users may sign in)"
	}
	return "Google refused the sign-in (" + e + ")"
}

// cloudScopes: the sign-in's permissions beyond the chosen services': Google Cloud's while her keys are missing
func (s *gs) cloudScopes() []string {
	if s.needsCloud() && s.keysMissing() {
		return []string{cloudPlatform}
	}
	return nil
}

var errNoNinaClient = errors.New("Nina's own sign-in client is not on this device")

// clientFor: the client of the sign-in step n: Nina's own (step signin), else the person's (step signin_own)
func (s *gs) clientFor(step string) (client, error) {
	if step == "signin" {
		if c, ok := s.ninaClient(); ok {
			return c, nil
		}
		return client{}, errNoNinaClient
	}
	c, _, err := s.theClient("")
	return c, err
}
