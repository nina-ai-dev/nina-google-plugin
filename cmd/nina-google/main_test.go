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

func toolNames(r map[string]any) []string {
	var n []string
	for _, t := range r["tools"].([]any) {
		n = append(n, t.(map[string]any)["name"].(string))
	}
	return n
}

// Her tasks get the six tools signed in or not (she takes them once, at her start); signed in, a call reaches Google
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
	if n := toolNames(rpcCall(t, srv.URL, "tools/list", nil)); len(n) != 6 {
		t.Errorf("not signed in, tools %v, want the six", n)
	}
	r := rpcCall(t, srv.URL, "tools/call", map[string]any{"name": "google_tasks"})
	if r["isError"] != true || !strings.Contains(r["content"].([]any)[0].(map[string]any)["text"].(string), "sign-in") {
		t.Errorf("CONTROL: a call not signed in: %v", r)
	}

	f := &fake{}
	s.setAgenda(f, "")
	n := toolNames(rpcCall(t, srv.URL, "tools/list", nil))
	if len(n) != 6 {
		t.Fatalf("tools %v, want 6", n)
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
