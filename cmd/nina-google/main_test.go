package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-google-plugin/workspace"
	"github.com/nina-ai-dev/nina-google-plugin/youtube"
)

type fake struct {
	mu     sync.Mutex
	events []string
	tasks  []google.Task
	added  []string
}

func (f *fake) Events(context.Context, string, time.Duration, int) ([]string, error) {
	return f.events, nil
}
func (f *fake) CreateEvent(_ context.Context, id, summary, start, end, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.added = append(f.added, "event "+id+" "+summary+" "+start+" "+end)
	return nil
}
func (f *fake) Tasks(context.Context, string) ([]google.Task, error) { return f.tasks, nil }
func (f *fake) TaskLists(context.Context) ([]google.List, error) {
	return []google.List{{ID: "a", Title: "My Tasks"}}, nil
}
func (f *fake) AddItem(_ context.Context, id, summary, due, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.added = append(f.added, "task "+id+" "+summary+" "+due)
	return nil
}
func (f *fake) RemoveItem(_ context.Context, id, item string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.added = append(f.added, "removed "+id+" "+item)
	return nil
}

func rpcCall(t *testing.T, url, method string, params any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if e, ok := out["error"]; ok {
		t.Fatalf("%s: %v", method, e)
	}
	return out["result"].(map[string]any)
}

// toolNames: her tasks' tools listed (hers, nina_*, left out: nina-live does not give them to her tasks).
func toolNames(r map[string]any) []string {
	var n []string
	for _, t := range r["tools"].([]any) {
		if name := t.(map[string]any)["name"].(string); !strings.HasPrefix(name, "nina_") {
			n = append(n, name)
		}
	}
	return n
}

// Her tasks get the seven tools signed in or not (Gmail is her mail skill's now: nina_mail_*, never her tasks') (she takes them once, at her start); signed in, a call reaches Google
// with the person's calendar and times as Google takes them. CONTROL: not signed in, a call says why, and nothing
// reaches Google.
func TestHerTasksGetGoogleOnlyWhenSignedIn(t *testing.T) {
	s := &Server{Calendar: "primary", List: "@default"}
	s.setAgenda(nil, "no Google sign-in yet")
	srv := httptest.NewServer(s)
	defer srv.Close()
	if r := rpcCall(t, srv.URL, "initialize", map[string]any{}); r["serverInfo"] == nil {
		t.Fatalf("initialize: %v", r)
	}
	if n := toolNames(rpcCall(t, srv.URL, "tools/list", nil)); len(n) != 7 {
		t.Errorf("not signed in, tools %v, want the seven", n)
	}
	r := rpcCall(t, srv.URL, "tools/call", map[string]any{"name": "google_tasks"})
	if r["isError"] != true || !strings.Contains(r["content"].([]any)[0].(map[string]any)["text"].(string), "sign-in") {
		t.Errorf("CONTROL: a call not signed in: %v", r)
	}

	f := &fake{}
	s.setAgenda(f, "")
	n := toolNames(rpcCall(t, srv.URL, "tools/list", nil))
	if len(n) != 7 {
		t.Fatalf("tools %v, want 7", n)
	}
	r = rpcCall(t, srv.URL, "tools/call", map[string]any{"name": "google_calendar_add",
		"arguments": map[string]any{"summary": "Dentist", "start": "2026-12-05 10:00", "end": "2026-12-05 11:00"}})
	if r["isError"] == true {
		t.Fatalf("add: %v", r)
	}
	r = rpcCall(t, srv.URL, "tools/call", map[string]any{"name": "google_task_add", "arguments": map[string]any{"title": "milk", "list": "Shopping"}})
	if r["isError"] == true {
		t.Fatalf("task: %v", r)
	}
	want := []string{"event primary Dentist 2026-12-05 10:00:00 2026-12-05 11:00:00", "task Shopping milk "}
	if strings.Join(f.added, "|") != strings.Join(want, "|") {
		t.Errorf("Google got %q, want %q", f.added, want)
	}
	r = rpcCall(t, srv.URL, "tools/call", map[string]any{"name": "google_calendar_add",
		"arguments": map[string]any{"summary": "x", "start": "2026-12-05 11:00", "end": "2026-12-05 10:00"}})
	if r["isError"] != true {
		t.Errorf("an end before the start was taken: %v", r)
	}
}

// Her world gets the next events and the open tasks through her panel's observe action. CONTROL: not signed in,
// one line saying so, and no calendar or tasks lines.
func TestHerWorldHearsTheAgenda(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var a struct{ Action, Arg string }
		json.Unmarshal(b, &a)
		var o struct{ Key, Line, Token string }
		json.Unmarshal([]byte(a.Arg), &o)
		if o.Token != "tok" {
			t.Errorf("a line without its token: %s", a.Arg)
		}
		if a.Action != "observe" || r.URL.Path != "/api/do" {
			t.Errorf("posted %s %s", r.URL.Path, b)
		}
		mu.Lock()
		got[o.Key] = o.Line
		mu.Unlock()
	}))
	defer panel.Close()
	s := &Server{Calendar: "primary", List: "@default"}
	w := &World{Nina: panel.URL, S: s, Token: "tok"}

	s.setAgenda(nil, "no Google sign-in yet")
	w.Push(context.Background())
	if len(got) != 1 || !strings.Contains(got["google"], "sign-in") {
		t.Errorf("CONTROL: not signed in: %v", got)
	}

	got = map[string]string{}
	s.setAgenda(&fake{events: []string{"Fri 10:00 Dentist"}, tasks: []google.Task{{Title: "milk"}, {Title: "tax", Due: "2026-12-10"}}}, "")
	w.Push(context.Background())
	if !strings.Contains(got["google_calendar"], "Fri 10:00 Dentist") || got["google_tasks"] != "tasks open (2): milk; tax (due 2026-12-10)" {
		t.Errorf("lines %v", got)
	}
}

// mailFake: the agenda fake with Gmail (workspace.Client's Mailer), keeping its drafts.
type mailFake struct {
	fake
	drafts []string
}

func (f *mailFake) SearchMail(_ context.Context, q string, n int) ([]workspace.Mail, int, error) {
	return []workspace.Mail{{ID: "m2", ThreadID: "t1", From: "Anna", Subject: "Dinner", Date: "2026-12-04T10:00:00Z", Snippet: "at eight?", Unread: true}}, 3, nil
}
func (f *mailFake) Thread(_ context.Context, id string) ([]workspace.Mail, error) {
	return []workspace.Mail{{ID: "m2", From: "Anna", To: "me", Subject: "Dinner", Body: "At eight? " + id}}, nil
}
func (f *mailFake) Draft(_ context.Context, to []string, subject, body, replyTo string) (string, error) {
	f.drafts = append(f.drafts, strings.Join(to, ",")+"|"+subject+"|"+body+"|"+replyTo)
	return "d1", nil
}

// Her mail: a search says who, what and the ids; a thread reads as text; a draft is written, never sent; her world is
// told what is unread. CONTROLS: a draft for no one (no to, no reply_to) is refused and writes nothing; without Gmail
// (an agenda only) the mail tools say so.
func TestHerMailIsReadAndDraftedNeverSent(t *testing.T) {
	f := &mailFake{}
	s := &Server{Calendar: "primary", List: "@default"}
	s.setAgenda(f, "")
	if txt, e := s.call(context.Background(), "nina_mail_search", map[string]any{"query": "is:unread"}); e || !strings.Contains(txt, "[unread] Anna · Dinner") || !strings.Contains(txt, "thread t1, message m2") {
		t.Errorf("search: %s", txt)
	}
	if txt, e := s.call(context.Background(), "nina_mail_read", map[string]any{"thread": "t1"}); e || !strings.Contains(txt, "At eight? t1") {
		t.Errorf("read: %s", txt)
	}
	if txt, e := s.call(context.Background(), "nina_mail_draft", map[string]any{"body": "Yes!", "reply_to": "m2"}); e || !strings.Contains(txt, "not sent") {
		t.Errorf("draft: %s", txt)
	}
	if txt, e := s.call(context.Background(), "nina_mail_draft", map[string]any{"body": "to whom?"}); !e {
		t.Errorf("CONTROL: a draft for no one: %s", txt)
	}
	if strings.Join(f.drafts, ";") != "||Yes!|m2" {
		t.Errorf("drafts %q", f.drafts)
	}
	if l := (&World{S: s}).Lines(context.Background())["google_mail"]; l != "mail: 3 unread in the inbox; the newest: Anna: Dinner" {
		t.Errorf("her world: %q", l)
	}
	s2 := &Server{}
	s2.setAgenda(&fake{}, "")
	if txt, e := s2.call(context.Background(), "nina_mail_search", nil); !e || !strings.Contains(txt, "no Gmail") {
		t.Errorf("CONTROL: no Gmail: %s", txt)
	}
}

type ytFake struct{}

func (ytFake) Search(_ context.Context, w string, n int) ([]youtube.Video, error) {
	return []youtube.Video{{ID: "v1", Title: w, Channel: "C"}}, nil
}
func (ytFake) Playlist(_ context.Context, name string) (string, string, error) {
	return "PL1", name, nil
}

type photoFake struct{ copied []string }

func (p *photoFake) NewPicking(context.Context) (google.PickerSession, error) {
	return google.PickerSession{ID: "s1", URI: "https://photos.google.com/picker/s1"}, nil
}
func (p *photoFake) Picking(_ context.Context, id string) (google.PickerSession, error) {
	return google.PickerSession{ID: id, Done: true}, nil
}
func (p *photoFake) AlbumPhotos(_ context.Context, said string, _ int) (string, []string, error) {
	return "Nina's gallery", []string{"https://lh3/g1=w1600-h1600"}, nil
}
func (p *photoFake) CopyPicked(_ context.Context, id, album string) (int, error) {
	p.copied = append(p.copied, id+" "+album)
	return 2, nil
}

// Her screen's videos and her albums' picker as nina-live calls them (app/procmedia.go): JSON answers in its terms,
// YouTube without a Google sign-in. CONTROLS: no key, a search says so; not signed in, the picker says so.
func TestHerScreensMediaForNina(t *testing.T) {
	s := &Server{}
	if txt, e := s.call(context.Background(), "nina_videos_search", map[string]any{"words": "jazz"}); !e || !strings.Contains(txt, "no YouTube") {
		t.Errorf("CONTROL: no key: %s", txt)
	}
	if txt, e := s.call(context.Background(), "nina_photos_new", nil); !e || !strings.Contains(txt, "no Google sign-in") {
		t.Errorf("CONTROL: not signed in: %s", txt)
	}
	ph := &photoFake{}
	s.setMedia(ytFake{}, ph)
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"nina_videos_search", map[string]any{"words": "jazz", "n": 3.0}, `{"videos":[{"id":"v1","title":"jazz","channel":"C"}]}`},
		{"nina_videos_playlist", map[string]any{"name": "Claudia"}, `{"id":"PL1","title":"Claudia"}`},
		{"nina_photos_new", nil, `"URI":"https://photos.google.com/picker/s1"`},
		{"nina_photos_picking", map[string]any{"id": "s1"}, `"Done":true`},
		{"nina_photos_copy", map[string]any{"id": "s1", "album": "Nina's gallery"}, `{"copied":2}`},
		{"nina_photos_album", map[string]any{"album": ""}, `{"album":"Nina's gallery","photos":["https://lh3/g1=w1600-h1600"]}`},
	} {
		if txt, e := s.call(context.Background(), c.tool, c.args); e || !strings.Contains(txt, c.want) {
			t.Errorf("%s: %s (%v)", c.tool, txt, e)
		}
	}
	if len(ph.copied) != 1 || ph.copied[0] != "s1 Nina's gallery" {
		t.Errorf("copied %v", ph.copied)
	}
	if yt := youTube(map[string]any{"youtube_key": "k", "playlists": "Claudia=PLx, Jazz = PLy"}, "/none"); yt.Key != "k" || yt.Playlists["Jazz"] != "PLy" {
		t.Errorf("its settings: %+v", yt)
	}
}

type searchFake struct{ fake }

func (*searchFake) Search(_ context.Context, q string) ([]workspace.Found, error) {
	return []workspace.Found{{Kind: "mail", Title: "Walks", Who: "Anna", Snippet: "June", ID: "t1"}, {Kind: "file", Title: "Walks.docx", URL: "https://drive/f1"}}, nil
}

// Her tasks' one search across the person's Google: each found thing a line, a mail's thread to read further.
// CONTROL: without Workspace search (an agenda only) it says so.
func TestHerTasksSearchAllOfGoogle(t *testing.T) {
	s := &Server{}
	s.setAgenda(&searchFake{}, "")
	txt, e := s.call(context.Background(), "google_search", map[string]any{"query": "walks"})
	if e || !strings.Contains(txt, "mail: Walks · Anna\n  June\n  thread t1") || !strings.Contains(txt, "file: Walks.docx\n  https://drive/f1") {
		t.Errorf("%s", txt)
	}
	s.setAgenda(&fake{}, "")
	if txt, e := s.call(context.Background(), "google_search", map[string]any{"query": "walks"}); !e || !strings.Contains(txt, "no Workspace search") {
		t.Errorf("CONTROL: %s", txt)
	}
}

// Her agenda skill's tools: the lists and calendar named, a list's items, the events, and the writes her rules decided.
func TestHerAgendaSkillTools(t *testing.T) {
	f := &fake{events: []string{"Mon 10:00 dentist"}, tasks: []google.Task{{Title: "milk"}}}
	s := &Server{Calendar: "primary"}
	s.setAgenda(f, "")
	ctx := context.Background()
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"nina_agenda_names", nil, `"Calendars":[{"ID":"primary","Name":"Google Calendar"}],"Lists":[{"ID":"a","Name":"My Tasks"}]`},
		{"nina_agenda_items", map[string]any{"id": "a"}, `{"Items":["milk"]}`},
		{"nina_agenda_events", map[string]any{"id": "primary", "days": 3.0}, `{"Events":["Mon 10:00 dentist"]}`},
		{"nina_agenda_add", map[string]any{"id": "a", "summary": "bread"}, `{}`},
		{"nina_agenda_remove", map[string]any{"id": "a", "item": "milk"}, `{}`},
		{"nina_agenda_event", map[string]any{"id": "primary", "summary": "dentist", "start": "2026-12-07 10:00:00", "end": "2026-12-07 11:00:00"}, `{}`},
	} {
		if txt, isErr := s.call(ctx, c.tool, c.args); isErr || !strings.Contains(txt, c.want) {
			t.Errorf("%s: %v %s", c.tool, isErr, txt)
		}
	}
	if got := strings.Join(f.added, "|"); got != "task a bread |removed a milk|event primary dentist 2026-12-07 10:00:00 2026-12-07 11:00:00" {
		t.Errorf("writes %q", got)
	}
}
