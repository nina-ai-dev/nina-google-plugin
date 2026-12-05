package creds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// a fake Google token and revocation service: refresh "good" works, anything else is invalid_grant
func fakeGoogle(t *testing.T, scope string) (*httptest.Server, *int32, *int32) {
	var refreshes, revokes int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch r.URL.Path {
		case "/token":
			atomic.AddInt32(&refreshes, 1)
			if r.Form.Get("refresh_token") != "good" || r.Form.Get("client_id") != "cid" {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "Token has been expired or revoked."})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "expires_in": 3599, "scope": scope})
		case "/revoke":
			atomic.AddInt32(&revokes, 1)
			w.WriteHeader(200)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &refreshes, &revokes
}

func store(t *testing.T, srv *httptest.Server, tok *Token) *Store {
	dir := t.TempDir()
	s := Open(filepath.Join(dir, "google-token.json"))
	s.TokenURL, s.RevokeURL = srv.URL+"/token", srv.URL+"/revoke"
	if tok != nil {
		b, _ := json.Marshal(tok)
		if err := os.WriteFile(s.Path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// none, then a refresh cached for its hour, the granted scopes learned from Google's answer
func TestAccessTokenAndScopes(t *testing.T) {
	srv, refreshes, _ := fakeGoogle(t, "https://www.googleapis.com/auth/tasks https://www.googleapis.com/auth/calendar.events")
	s := store(t, srv, nil)
	if _, err := s.AccessToken(context.Background()); err != ErrNone {
		t.Fatalf("no file: %v", err)
	}
	if h := s.Health(context.Background()); h.State != "none" {
		t.Fatalf("health without a file: %+v", h)
	}
	b, _ := json.Marshal(Token{ClientID: "cid", ClientSecret: "sec", RefreshToken: "good"})
	os.WriteFile(s.Path, b, 0o600)
	for i := 0; i < 3; i++ {
		if a, err := s.AccessToken(context.Background()); err != nil || a != "at-1" {
			t.Fatalf("access: %q %v", a, err)
		}
	}
	if n := atomic.LoadInt32(refreshes); n != 1 {
		t.Fatalf("refreshes: %d, want 1 (cached)", n)
	}
	if tk := s.Token(); len(tk.Scopes) != 2 || tk.Scopes[0] != "https://www.googleapis.com/auth/calendar.events" {
		t.Fatalf("scopes kept: %v", tk.Scopes)
	}
	s.Want = func() []string {
		return []string{"https://www.googleapis.com/auth/tasks", "https://www.googleapis.com/auth/photoslibrary.appendonly"}
	}
	if h := s.Health(context.Background()); h.State != "scope_missing" || len(h.Missing) != 1 || !strings.Contains(h.Detail, "photoslibrary.appendonly") {
		t.Fatalf("missing scope: %+v", h)
	}
	if st, _ := os.Stat(s.Path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v", st.Mode())
	}
}

// Google refusing the refresh token: invalid_grant, said as such
func TestInvalidGrant(t *testing.T) {
	srv, _, _ := fakeGoogle(t, "")
	s := store(t, srv, &Token{ClientID: "cid", ClientSecret: "sec", RefreshToken: "expired"})
	if _, err := s.AccessToken(context.Background()); err != ErrInvalidGrant {
		t.Fatalf("err: %v", err)
	}
	if h := s.Health(context.Background()); h.State != "invalid_grant" {
		t.Fatalf("health: %+v", h)
	}
}

// a file readable by others is refused
func TestModeChecked(t *testing.T) {
	srv, _, _ := fakeGoogle(t, "")
	s := store(t, srv, &Token{ClientID: "cid", ClientSecret: "sec", RefreshToken: "good"})
	os.Chmod(s.Path, 0o644)
	if _, err := s.AccessToken(context.Background()); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("err: %v", err)
	}
}

// a new sign-in keeps the old file as .prev; sign-out revokes and keeps it as .prev too
func TestSaveAndSignOut(t *testing.T) {
	srv, _, revokes := fakeGoogle(t, "")
	s := store(t, srv, &Token{ClientID: "cid", ClientSecret: "sec", RefreshToken: "old"})
	if err := s.Save(Token{ClientID: "cid", ClientSecret: "sec", RefreshToken: "good", Scopes: []string{"b", "a"}, Granted: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	prev, _ := os.ReadFile(s.Path + ".prev")
	if !strings.Contains(string(prev), `"old"`) {
		t.Fatalf(".prev: %s", prev)
	}
	if tk := s.Token(); tk.RefreshToken != "good" || tk.Scopes[0] != "a" {
		t.Fatalf("saved: %+v", tk)
	}
	if err := s.SignOut(context.Background()); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(revokes) != 1 {
		t.Fatal("not revoked")
	}
	if _, err := os.Stat(s.Path); !os.IsNotExist(err) {
		t.Fatal("the token file is still there")
	}
	prev, _ = os.ReadFile(s.Path + ".prev")
	if !strings.Contains(string(prev), `"good"`) {
		t.Fatalf(".prev after sign-out: %s", prev)
	}
	if h := s.Health(context.Background()); h.State != "none" {
		t.Fatalf("after sign-out: %+v", h)
	}
}

// the transport puts the access token on each request
func TestTransport(t *testing.T) {
	srv, _, _ := fakeGoogle(t, "")
	s := store(t, srv, &Token{ClientID: "cid", ClientSecret: "sec", RefreshToken: "good"})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(r.Header.Get("Authorization"))) }))
	defer api.Close()
	c := &http.Client{Transport: s.Transport(nil)}
	resp, err := c.Get(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	n, _ := resp.Body.Read(b)
	resp.Body.Close()
	if string(b[:n]) != "Bearer at-1" {
		t.Fatalf("header: %q", b[:n])
	}
}

func TestUnion(t *testing.T) {
	if u := Union([]string{"b", "a"}, []string{"c", "a", ""}); strings.Join(u, ",") != "a,b,c" {
		t.Fatalf("union: %v", u)
	}
	if m := Missing(nil, []string{"x"}); m != nil {
		t.Fatalf("granted unknown: %v", m)
	}
}

// fakePlatform: her phone's Google Play services (PROTOTYPE s-5621d2ba).
type fakePlatform struct {
	calls  []string
	answer error
	n      int
}

func (f *fakePlatform) Available() bool { return true }
func (f *fakePlatform) Authorize(_ context.Context, scopes []string, interactive bool, account string) (string, []string, string, int, error) {
	f.calls = append(f.calls, fmt.Sprintf("authorize interactive=%v account=%s scopes=%d", interactive, account, len(scopes)))
	if f.answer != nil {
		return "", nil, "", 0, f.answer
	}
	f.n++
	return fmt.Sprintf("access-%d", f.n+1), scopes, account, 0, nil
}
func (f *fakePlatform) Clear(tok string) error { f.calls = append(f.calls, "clear "+tok); return nil }

// A sign-in through Google Play services: kept without a refresh token; its access token cached until 5 minutes
// before its end (50 minutes when not said), then the old one cleared and a silent authorization for the same account;
// a silent one refused (consent_required): her setup says to sign in again; signing out clears the token.
func TestPlatformSignIn(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	f := &fakePlatform{}
	s := Open(filepath.Join(dir, "google-token.json"))
	s.Now, s.Platform = func() time.Time { return now }, f
	sc := []string{"https://www.googleapis.com/auth/calendar.events", "email"}
	if err := s.SaveWithAccess(Token{Source: SourcePlay, ClientID: "android-id", Scopes: sc, Account: "ana@example.com"}, "access-1", 0); err != nil {
		t.Fatal(err)
	}
	if a, err := s.AccessToken(context.Background()); a != "access-1" || err != nil || len(f.calls) != 0 {
		t.Fatalf("cached: %s %v %v", a, err, f.calls)
	}
	now = now.Add(46 * time.Minute) // 50 minutes less 5: renewed
	if a, err := s.AccessToken(context.Background()); a != "access-2" || err != nil {
		t.Fatalf("renewed: %s %v", a, err)
	}
	if want := "clear access-1|authorize interactive=false account=ana@example.com scopes=2"; strings.Join(f.calls, "|") != want {
		t.Fatalf("renewal: %v", f.calls)
	}
	if h := s.Health(context.Background()); h.State != "ok" || h.Account != "ana@example.com" {
		t.Fatalf("health: %+v", h)
	}
	s2 := Open(s.Path) // a new start: the file alone (no refresh token) is a sign-in
	s2.Platform = f
	if tok := s2.Token(); tok == nil || tok.Source != SourcePlay {
		t.Fatalf("reopened: %+v", tok)
	}
	now = now.Add(time.Hour)
	f.answer = &PlatformError{Code: "consent_required", Msg: "the person must consent"}
	h := s.Health(context.Background())
	if h.State != "invalid_grant" || !strings.Contains(h.Detail, "consent_required") || h.Account != "ana@example.com" {
		t.Fatalf("consent required: %+v", h)
	}
	f.answer = nil
	s.AccessToken(context.Background())
	f.calls = nil
	if err := s.SignOut(context.Background()); err != nil || strings.Join(f.calls, "|") != "clear access-3" {
		t.Fatalf("signed out: %v %v", err, f.calls)
	}
	if s.Token() != nil {
		t.Fatal("still signed in")
	}
}

// The Pixel, build 58: a sign-in kept without its account is never renewed silently (Play services would answer for
// its default account): sign in again; a renewal answered for another account is refused and its token cleared.
func TestPlatformNeverAnotherAccount(t *testing.T) {
	f := &fakePlatform{}
	s := Open(filepath.Join(t.TempDir(), "google-token.json"))
	s.Platform = f
	if err := s.Save(Token{Source: SourcePlay, ClientID: "android-id", Scopes: []string{"email"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AccessToken(context.Background()); !errors.Is(err, ErrConsentRequired) || len(f.calls) != 0 {
		t.Fatalf("no account: %v %v", err, f.calls)
	}
	s.Save(Token{Source: SourcePlay, ClientID: "android-id", Scopes: []string{"email"}, Account: "pero@example.com"})
	other := &otherAccount{}
	s.Platform = other
	if _, err := s.AccessToken(context.Background()); !errors.Is(err, ErrConsentRequired) || !strings.Contains(err.Error(), "dev@example.com") ||
		other.cleared != "dev-token" {
		t.Fatalf("another account's: %v (cleared %q)", err, other.cleared)
	}
}

type otherAccount struct{ cleared string }

func (*otherAccount) Available() bool { return true }
func (*otherAccount) Authorize(_ context.Context, scopes []string, _ bool, _ string) (string, []string, string, int, error) {
	return "dev-token", scopes, "dev@example.com", 0, nil
}
func (o *otherAccount) Clear(tok string) error { o.cleared = tok; return nil }
