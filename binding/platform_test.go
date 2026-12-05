package binding

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"context"

	"github.com/nina-ai-dev/nina-google-plugin/creds"
	"github.com/nina-ai-dev/nina-live/setup"
)

// fakePlay is the phone's Google Play services' sign-in (nina-pocket's playauth through the app), as her setup sees it.
type fakePlay struct {
	mu        sync.Mutex
	available bool
	answer    func(scopes []string, interactive bool, account string) (string, []string, string, int, error)
	asked     [][]string
	modes     []bool
	cleared   []string
}

func (f *fakePlay) Available() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.available }

func (f *fakePlay) Authorize(ctx context.Context, scopes []string, interactive bool, account string) (string, []string, string, int, error) {
	f.mu.Lock()
	f.asked, f.modes = append(f.asked, scopes), append(f.modes, interactive)
	a := f.answer
	f.mu.Unlock()
	return a(scopes, interactive, account)
}

func (f *fakePlay) Clear(tok string) error {
	f.mu.Lock()
	f.cleared = append(f.cleared, tok)
	f.mu.Unlock()
	return nil
}

func withPlay(t *testing.T, f *fakePlay) {
	SetPlatformAuth(f)
	t.Cleanup(func() { SetPlatformAuth(nil) })
}

func waitFor(t *testing.T, what string, ok func() bool, last ...*string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(last) > 0 {
		t.Fatalf("never: %s (last: %s)", what, *last[0])
	}
	t.Fatalf("never: %s", what)
}

func signinResult(s *setup.Setup) map[string]any {
	r, _ := active(s)["result"].(map[string]any)
	return r
}

// PROTOTYPE (s-5621d2ba). On a phone with Google Play services, Nina's own sign-in is Android's account sheet and
// Google's consent (no browser, no client file in the app): asked interactively for the chosen services, Google Cloud
// and the account's address; the token kept says android-play, Nina's Android client, the account, no refresh token
// and no secret; the cloud step goes on with it as with the browser's sign-in.
func TestSignInThroughPlayServices(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, c, _, _, _ := phone(t, scope)
	gOf[s].ClientFiles = nil // no Desktop client in the app: not needed
	f := &fakePlay{available: true, answer: func(sc []string, _ bool, _ string) (string, []string, string, int, error) {
		return "the-access", sc, "ana@example.com", 3600, nil
	}}
	withPlay(t, f)
	do(t, s, "setup_add", s.KeysGuide())
	for _, x := range view(s)["google_services"].([]any) { // no Gemini key yet: ticked, made by her
		if e := x.(map[string]any); e["id"] == "gemini" && (e["on"] != true || !strings.Contains(fmt.Sprint(e["why"]), "your own Google projects")) {
			t.Errorf("Gemini on her first page: %v", e)
		}
	}
	do(t, s, "setup_next", "")
	if id := active(s)["current"].(map[string]any)["id"]; id != "signin" {
		t.Fatalf("after the services: %v (Nina's own sign-in)", id)
	}
	do(t, s, "setup_signin", "")
	waitFor(t, "signed in", func() bool { r := signinResult(s); return r != nil && r["ok"] == true })
	if r := signinResult(s); !strings.Contains(fmt.Sprint(r["detail"]), "ana@example.com") ||
		!strings.Contains(fmt.Sprint(r["detail"]), "checked once my projects are made") {
		t.Fatalf("signed in: %v", r)
	}
	f.mu.Lock()
	if len(f.asked) != 1 || !f.modes[0] || !contains(f.asked[0], cloudPlatform) || !contains(f.asked[0], "email") ||
		!contains(f.asked[0], "https://www.googleapis.com/auth/calendar.events") {
		t.Errorf("asked %v interactive %v", f.asked, f.modes)
	}
	f.mu.Unlock()
	b, _ := os.ReadFile(s.P.Google)
	var tok map[string]any
	json.Unmarshal(b, &tok)
	if tok["source"] != creds.SourcePlay || tok["client_id"] != NinaAndroidClientID || tok["account"] != "ana@example.com" ||
		tok["refresh_token"] != "" || tok["client_secret"] != "" || strings.Contains(string(b), "the-access") {
		t.Fatalf("the token kept: %s", b)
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
}

// Google Play services unavailable after all (or failing): the browser's sign-in with Nina's Desktop client instead;
// the person closing Google's screen: a hint to try again, nothing else.
func TestPlayServicesUnavailableOrCanceled(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, _, _, _, said := phone(t, scope)
	code := "canceled"
	f := &fakePlay{available: true, answer: func([]string, bool, string) (string, []string, string, int, error) {
		return "", nil, "", 0, &creds.PlatformError{Code: code, Msg: "test"}
	}}
	withPlay(t, f)
	do(t, s, "setup_add", s.KeysGuide())
	do(t, s, "setup_next", "")
	do(t, s, "setup_signin", "")
	waitFor(t, "canceled", func() bool {
		r := signinResult(s)
		return r != nil && strings.Contains(fmt.Sprint(r["detail"]), "closed")
	})
	if r := signinResult(s); r["ok"] == true || !strings.Contains(fmt.Sprint(r["hint"]), "try again") || active(s)["signin"] != nil {
		t.Fatalf("canceled: %v %v", r, active(s)["signin"])
	}
	code = "unavailable"
	do(t, s, "setup_signin", "")
	waitFor(t, "the browser's sign-in", func() bool { _, ok := active(s)["signin"].(map[string]any)["url"].(string); return ok })
	if u := active(s)["signin"].(map[string]any)["url"].(string); !strings.Contains(u, "client_id=nina-id.apps.googleusercontent.com") {
		t.Fatalf("the browser's sign-in: %s", u)
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/?state=%s&code=the-code", gOf[s].SignInPort, mustURL(t, active(s)["signin"].(map[string]any)["url"].(string)).Query().Get("state")))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("the redirect: %v %v", resp, err)
	}
	resp.Body.Close()
	if r := signinResult(s); r["ok"] != true {
		t.Fatalf("signed in through the browser: %v (%s)", r, said())
	}
	if tok := gOf[s].Creds().Token(); tok.Source != "" || tok.RefreshToken == "" {
		t.Fatalf("the browser's sign-in kept: %+v", tok.Source)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// The app is kept running while her setup works out of its sight: the browser's sign-in (until its redirect is
// handled) and the cloud step; holds nest (one on, one off).
func TestTheAppKeptRunning(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	SetBusy(func(on bool, why string) { mu.Lock(); calls = append(calls, fmt.Sprint(on)); mu.Unlock() })
	defer SetBusy(nil)
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, _, _, _, _ := phone(t, scope)
	do(t, s, "setup_add", s.KeysGuide())
	do(t, s, "setup_next", "")
	signIn(t, s)
	var got string
	waitFor(t, "the sign-in's hold released", func() bool { mu.Lock(); defer mu.Unlock(); got = fmt.Sprint(calls); return len(calls) == 2 }, &got)
	do(t, s, "setup_next", "")
	waitResult(t, s)
	waitFor(t, "the cloud step's hold released", func() bool { mu.Lock(); defer mu.Unlock(); return len(calls) == 4 })
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(calls) != "[true false true false]" {
		t.Fatalf("holds: %v", calls)
	}
}

// The Pixel, build 58 (the maintainer, 2026-12-05): the account chosen was not the token's, and no address came back;
// the developer's projects were used. Now the token's own account (Google's userinfo) is kept and shown; a token of
// another account than the one chosen is refused and cleared (nothing kept); an earlier sign-in's access token is
// forgotten first; and her token is never renewed silently for no account (Play services' default).
func TestTheAccountChosen(t *testing.T) {
	scope := strings.Join(append(Scopes, cloudPlatform), " ")
	s, c, _, _, _ := phone(t, scope)
	gOf[s].ClientFiles = nil
	tokenEmails.Store("dev-token", "developer@example.com")
	tokenEmails.Store("pero-token", "pero.nina@example.com")
	defer tokenEmails.Delete("dev-token")
	defer tokenEmails.Delete("pero-token")
	answer := "dev-token" // Play services answers with its default account's token, though Pero Nina was chosen
	f := &fakePlay{available: true, answer: func(sc []string, interactive bool, acct string) (string, []string, string, int, error) {
		if !interactive {
			if acct == "" {
				t.Errorf("a silent authorization for no account")
			}
			return answer, sc, acct, 3600, nil
		}
		return answer, sc, "pero.nina@example.com", 3600, nil
	}}
	withPlay(t, f)
	do(t, s, "setup_add", s.KeysGuide())
	do(t, s, "setup_next", "")
	do(t, s, "setup_signin", "")
	var last string
	waitFor(t, "refused", func() bool {
		r := signinResult(s)
		last = fmt.Sprint(r)
		return r != nil && strings.Contains(fmt.Sprint(r["detail"]), "developer@example.com, not of pero.nina@example.com")
	}, &last)
	if tok := gOf[s].on(s).store().Token(); tok != nil {
		t.Fatalf("kept another account's sign-in: %+v", tok)
	}
	f.mu.Lock()
	if !contains(f.cleared, "dev-token") {
		t.Errorf("another account's token not cleared: %v", f.cleared)
	}
	f.mu.Unlock()

	answer = "pero-token" // the chosen account's token
	do(t, s, "setup_signin", "")
	waitFor(t, "signed in as Pero Nina", func() bool {
		r := signinResult(s)
		last = fmt.Sprint(r)
		return r != nil && r["ok"] == true && strings.Contains(fmt.Sprint(r["detail"]), "pero.nina@example.com")
	}, &last)
	if tok := gOf[s].on(s).store().Token(); tok == nil || tok.Account != "pero.nina@example.com" {
		t.Fatalf("the account kept: %+v", tok)
	}
	do(t, s, "setup_next", "")
	r := waitResult(t, s)
	c.mu.Lock()
	creates := c.creates
	c.mu.Unlock()
	if r["ok"] != true || creates != 2 {
		t.Fatalf("the cloud step: %v (creates %d)", r, creates)
	}
	if st := fmt.Sprint(view(s)["integrations"]); !strings.Contains(st, "pero.nina@example.com") {
		t.Errorf("her Google row without the address: %s", st)
	}
	// her token renewed: silently, for Pero Nina's account only
	st := gOf[s].on(s).store()
	st.ForgetAccess()
	if tok, err := st.AccessToken(context.Background()); err != nil || tok != "pero-token" {
		t.Fatalf("renewed: %q %v", tok, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cleared) < 2 {
		t.Errorf("the earlier access token not forgotten: %v", f.cleared)
	}
}
