package binding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/creds"
	"github.com/nina-ai-dev/nina-live/setup"
)

// Google's sign-in through the phone's own Google Play services (PROTOTYPE s-5621d2ba): the app's AuthorizationClient
// shows Android's account sheet and Google's consent for Nina's Android client (NinaAndroidClientID, matched by the
// app's package and signing certificate), and gives access tokens, no refresh token: renewed silently
// (creds.Store.Platform). Without it (no Play services, the Fire, a desktop) her sign-in is the browser's loopback.

// PlatformAuth is a device's own Google sign-in (nina-pocket registers an adapter over its playauth).
type PlatformAuth = creds.Platform

var (
	pmu      sync.Mutex
	platform PlatformAuth
)

// SetPlatformAuth registers the device's own Google sign-in (nil: none). Her setup asks it first when Available.
func SetPlatformAuth(p PlatformAuth) {
	pmu.Lock()
	platform = p
	pmu.Unlock()
}

// platformAuth is the device's sign-in registered (nil: none).
func platformAuth() PlatformAuth {
	pmu.Lock()
	defer pmu.Unlock()
	return platform
}

// platformAvailable is the device's sign-in when it can be used here now (nil: the browser's).
func platformAvailable() PlatformAuth {
	if p := platformAuth(); p != nil && p.Available() {
		return p
	}
	return nil
}

var returnTo string // guarded by pmu

// SetReturnURL: the address that brings the app back from the browser after the loopback sign-in (nina-pocket's
// nina-pocket://signed-in, its intent filter); "": none (a desktop: the tab is closed by the person).
func SetReturnURL(u string) {
	pmu.Lock()
	returnTo = u
	pmu.Unlock()
}

func returnURL() string {
	pmu.Lock()
	defer pmu.Unlock()
	return returnTo
}

// Busy: the app kept running while her setup works out of its sight (the maintainer, 2026-12-05: on the Pixel the app
// froze when Chrome came to the front, and the tasks project's call was aborted). nina-pocket's hook starts a
// foreground service (a notification "Nina is setting up", a wake lock) on, and stops it off.
var (
	busyHook  func(on bool, why string)
	busyCount int
	busyGen   int // SetBusy starts a new count: an older hold's release is no longer counted
)

// HoldAtMost: a hold ends by itself after this long (a sign-in the person left in the browser does not keep the
// app's notification up for ever).
var HoldAtMost = 15 * time.Minute

// SetBusy registers the app's hook (nil: none, a desktop).
func SetBusy(f func(on bool, why string)) {
	pmu.Lock()
	busyHook, busyCount = f, 0
	busyGen++
	pmu.Unlock()
}

// hold keeps the app running for why until the returned release is called, or HoldAtMost has passed (holds nest:
// the hook sees the first on and the last off). Release is idempotent.
func hold(why string) (release func()) {
	pmu.Lock()
	busyCount++
	f, first, gen := busyHook, busyCount == 1, busyGen
	pmu.Unlock()
	if f != nil && first {
		f(true, why)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			pmu.Lock()
			if gen != busyGen {
				pmu.Unlock()
				return
			}
			busyCount--
			f, last := busyHook, busyCount == 0
			pmu.Unlock()
			if f != nil && last {
				f(false, "")
			}
		})
	}
	time.AfterFunc(HoldAtMost, release)
	return release
}

// PlatformWait: how long her setup waits for the person on Google Play services' screens.
var PlatformWait = 15 * time.Minute

// platformSignIn asks the device's sign-in for Nina's scopes, the person in front (Android's account sheet, Google's
// consent), and goes on as the browser's sign-in does; Google Play services unavailable or failing: the browser's
// sign-in instead. It runs in its own goroutine (the person takes their time).
func (s *gs) platformSignIn(p PlatformAuth, in *setup.Integration, n int) {
	defer func() {
		s.g.mu.Lock()
		s.g.playing = false
		s.g.mu.Unlock()
		s.Notify()
	}()
	defer hold("your Google sign-in, on Google's screens")() // the app is behind Google Play services' screens
	// no access token of an earlier sign-in is used again (the Pixel, build 58: another account's): forgotten first,
	// at Play services too; the account is chosen on Android's own chooser (the app), never Play services' default
	s.store().ForgetAccess()
	// every scope each time: a token covers only the scopes asked (no include_granted_scopes here)
	asked := append(append(s.scopes(), s.cloudScopes()...), identity...)
	ctx, cancel := context.WithTimeout(context.Background(), PlatformWait)
	defer cancel()
	tok, granted, acct, exp, err := p.Authorize(ctx, asked, true, "")
	switch code := creds.PlatformCode(err); code {
	case "":
	case "canceled":
		s.Record("setup", map[string]any{"verb": "signed_in", "ok": false, "detail": "android-play: canceled"})
		s.StepResult("signin", setup.Result{Detail: "you closed Google's screen",
			Hint: "The sign-in was not finished. Press Sign in to try again."})
		return
	default: // unavailable, failed (consent_required is not an interactive answer): the browser's sign-in
		s.Record("setup", map[string]any{"verb": "signin", "integration": in.ID, "step": in.Steps[n].ID,
			"detail": "android-play: " + code + ": the browser's sign-in instead"})
		if err := s.startSignIn(in, n); err != nil {
			s.StepResult("signin", setup.Result{Detail: "Google Play services' sign-in: " + code + "; " + err.Error()})
		}
		return
	}
	if len(granted) == 0 { // not said: what was asked
		granted = asked
	}
	if l := s.lacking(granted, asked); len(l) > 0 {
		p.Clear(tok)
		s.signedInWith(setup.Result{Detail: "not allowed: " + joinComma(l),
			Hint: "Some boxes on Google's consent screen were not ticked. Sign in again and allow all of them."})
		return
	}
	// the token's own account, from Google (userinfo): the one chosen, or nothing is kept (the Pixel, build 58: the
	// account picked was not the token's, and no address came back: the developer's projects were used)
	who, err := s.tokenAccount(ctx, tok)
	switch {
	case err != nil:
		p.Clear(tok)
		s.signedInWith(setup.Result{Detail: "I could not tell which account signed in: " + err.Error(),
			Hint: "Press Sign in again."})
		return
	case acct != "" && !strings.EqualFold(who, acct):
		p.Clear(tok)
		s.Record("setup", map[string]any{"verb": "signed_in", "ok": false, "detail": "android-play: the token is another account's"})
		s.signedInWith(setup.Result{Detail: "Google gave me the sign-in of " + who + ", not of " + acct + ", the account you chose; I kept nothing",
			Hint: "Press Sign in again and choose your account."})
		return
	}
	old := s.store().Token()
	nt := creds.Token{Source: creds.SourcePlay, ClientID: NinaAndroidClientID, Scopes: granted, Account: who,
		Granted: time.Now().UTC()}
	if old != nil && old.Account != "" && strings.EqualFold(nt.Account, old.Account) { // the person's projects: theirs still (the same account)
		nt.QuotaProject, nt.Projects = old.QuotaProject, old.Projects
	}
	if err := s.store().SaveWithAccess(nt, tok, exp); err != nil {
		s.signedInWith(setup.Result{Detail: "signed in, but the token could not be kept: " + err.Error()})
		return
	}
	cctx, ccancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer ccancel()
	s.signedInWith(s.afterSignIn(cctx, true, nt))
}

// tokenAccount is the address of the account an access token is for, as Google says (userinfo, with the email scope
// her sign-in asks).
func (s *gs) tokenAccount(ctx context.Context, tok string) (string, error) {
	u := s.g.UserInfo
	if u == "" {
		u = "https://www.googleapis.com/oauth2/v3/userinfo"
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := s.http().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		Email    string `json:"email"`
		Verified any    `json:"email_verified"`
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("Google's userinfo: %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&v); err != nil || v.Email == "" {
		return "", errors.New("Google's userinfo gave no address")
	}
	return v.Email, nil
}
