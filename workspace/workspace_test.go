package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type tok string

func (t tok) AccessToken(context.Context) (string, error) { return string(t), nil }

// fakeGoogle: one of Google's MCP servers as the client sees it (initialize, then tools/call answering with
// structuredContent), keeping each call; sse answers as one event-stream event.
func fakeGoogle(t *testing.T, sse bool, answer func(tool string, args map[string]any) (any, bool)) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var res any = map[string]any{}
		mu.Lock()
		if q.Method == "initialize" {
			got = append(got, "initialize")
			res = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}}}
		} else {
			a, _ := json.Marshal(q.Params.Args)
			got = append(got, q.Params.Name+" "+string(a))
			v, isErr := answer(q.Params.Name, q.Params.Args)
			if isErr {
				res = map[string]any{"content": []any{map[string]any{"type": "text", "text": v}}, "isError": true}
			} else {
				b, _ := json.Marshal(v)
				res = map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}, "structuredContent": v}
			}
		}
		mu.Unlock()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": res})
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte("event: message\ndata: " + string(b) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }
}

// Her Calendar and Tasks are Google's own MCP tools: the times as Google's rules want them (local, no offset), the
// default list as "~default", a removal is the task done, by its id, one initialize per server. CONTROLS: a tool's own error
// (isError) is an error with Google's words; a list that is not there is an error and calls nothing.
func TestHerAgendaIsGooglesMCP(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bucharest")
	if err != nil {
		t.Skip(err)
	}
	now := time.Date(2026, 12, 4, 9, 30, 0, 0, loc)
	cal, calls := fakeGoogle(t, false, func(tool string, a map[string]any) (any, bool) {
		switch tool {
		case "list_events":
			return map[string]any{"summary": "me", "events": []any{
				map[string]any{"summary": "Dentist", "start": map[string]any{"dateTime": "2026-12-04T10:00:00+02:00"}},
				map[string]any{"summary": "National Day", "start": map[string]any{"date": "2026-12-05"}}}}, false
		case "create_event":
			if a["summary"] == "boom" {
				return "Request had insufficient authentication scopes.", true
			}
			return map[string]any{"id": "e1"}, false
		}
		return "no tool", true
	})
	tasks, tcalls := fakeGoogle(t, true, func(tool string, a map[string]any) (any, bool) {
		switch tool {
		case "list_task_lists":
			return map[string]any{"taskLists": []any{map[string]any{"id": "L1", "title": "My Tasks"}, map[string]any{"id": "L2", "title": "Shopping"}}}, false
		case "list_tasks":
			return map[string]any{"tasks": []any{map[string]any{"id": "t9", "title": "milk", "deadlineDate": "2026-12-06", "lastModified": "2026-12-03T08:00:00Z"},
				map[string]any{"id": "t8", "title": "bread"}}}, false
		case "create_task", "complete_task":
			return map[string]any{}, false
		}
		return "no tool", true
	})
	c := New(tok("at"))
	c.CalendarURL, c.TasksURL, c.Now = cal.URL, tasks.URL, func() time.Time { return now }
	ctx := context.Background()

	var ev []string
	ev, err = c.Events(ctx, "primary", 48*time.Hour, 8)
	if err != nil || strings.Join(ev, "|") != "Fri 10:00 Dentist|Sat (all day) National Day" {
		t.Fatalf("events %q %v", ev, err)
	}
	if err := c.CreateEvent(ctx, "work@x", "Call", "2026-12-04 15:00:00", "2026-12-04 15:30:00", "about the office"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateEvent(ctx, "primary", "boom", "2026-12-04 15:00:00", "2026-12-04 15:30:00", ""); err == nil || !strings.Contains(err.Error(), "insufficient authentication scopes") {
		t.Errorf("CONTROL: a tool's isError: %v", err)
	}
	ts, err := c.Tasks(ctx, "@default")
	if err != nil || len(ts) != 2 || ts[0].Title != "milk" || ts[0].Due != "2026-12-06" || ts[0].Updated.IsZero() {
		t.Fatalf("tasks %+v %v", ts, err)
	}
	if err := c.AddItem(ctx, "shopping", "eggs", "2026-12-07", ""); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveItem(ctx, "Shopping", "milk"); err != nil {
		t.Fatal(err)
	}
	before := len(tcalls())
	if err := c.AddItem(ctx, "Hardware", "nails", "", ""); err == nil || len(tcalls()) != before {
		t.Errorf("CONTROL: a list that is not there: %v, %d calls", err, len(tcalls())-before)
	}

	got := strings.Join(append(calls(), tcalls()...), "\n")
	for _, w := range []string{
		`list_events {"endTime":"2026-12-06T09:30:00","orderBy":"startTime","pageSize":8,"startTime":"2026-12-04T09:30:00","timeZone":"Europe/Bucharest"}`,
		`create_event {"calendarId":"work@x","description":"about the office","endTime":"2026-12-04T15:30:00","notificationLevel":"NONE","startTime":"2026-12-04T15:00:00","summary":"Call"`,
		`list_tasks {"filter":{"state":"UNCOMPLETED","taskListId":"~default"},"pageSize":100}`,
		`create_task {"deadlineDate":"2026-12-07","taskListId":"L2","timeZone":"Europe/Bucharest","title":"eggs"}`,
		`list_tasks {"filter":{"state":"UNCOMPLETED","taskListId":"L2"},"pageSize":100}`,
		`complete_task {"taskId":"t9"}`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("Google not asked %s:\n%s", w, got)
		}
	}
	if n := strings.Count(got, "initialize"); n != 2 {
		t.Errorf("initialize %d times, want once per server", n)
	}
}

// Her mail is Gmail's MCP tools: a search's latest message per thread with its sender's display name and unread mark,
// a thread as plain text, a draft (never send_message). Its count comes as a string, as Gmail's MCP sends it (Pascal,
// 2026-12-05: "cannot unmarshal string into ... ResultCountEstimate of type int"). CONTROL: Gmail's own refusal (isError) is an error.
func TestHerMailIsGmailsMCP(t *testing.T) {
	gm, calls := fakeGoogle(t, false, func(tool string, a map[string]any) (any, bool) {
		switch tool {
		case "search_threads":
			if a["query"] == "boom" {
				return "Request had insufficient authentication scopes.", true
			}
			return map[string]any{"resultCountEstimate": "7", "threads": []any{map[string]any{"id": "t1", "messages": []any{
				map[string]any{"id": "m1", "subject": "Dinner", "sender": "anna@x"},
				map[string]any{"id": "m2", "subject": "Re: Dinner", "sender": "Anna <anna@x>", "snippet": "eight?", "labelIds": []any{"INBOX", "UNREAD"},
					"addressDisplayNames": []any{map[string]any{"address": "anna@x", "displayName": "Anna"}}}}}}}, false
		case "get_thread":
			return map[string]any{"messages": []any{map[string]any{"id": "m1", "plaintextBody": "Dinner?"}, map[string]any{"id": "m2", "plaintextBody": "At eight?"}}}, false
		case "create_draft":
			return map[string]any{"id": "d1"}, false
		}
		return "no tool", true
	})
	c := New(tok("at"))
	c.GmailURL = gm.URL
	ctx := context.Background()
	ms, est, err := c.SearchMail(ctx, "is:unread in:inbox", 5)
	if err != nil || est != 7 || len(ms) != 1 || ms[0].ID != "m2" || ms[0].ThreadID != "t1" || ms[0].From != "Anna" || !ms[0].Unread {
		t.Fatalf("search %+v %d %v", ms, est, err)
	}
	th, err := c.Thread(ctx, "t1")
	if err != nil || len(th) != 2 || th[1].Body != "At eight?" {
		t.Fatalf("thread %+v %v", th, err)
	}
	if id, err := c.Draft(ctx, nil, "", "Yes", "m2"); err != nil || id != "d1" {
		t.Fatalf("draft %s %v", id, err)
	}
	if _, _, err := c.SearchMail(ctx, "boom", 5); err == nil {
		t.Error("CONTROL: Gmail's refusal taken")
	}
	got := strings.Join(calls(), "\n")
	for _, w := range []string{`search_threads {"pageSize":5,"query":"is:unread in:inbox"}`, `get_thread {"messageFormat":"PLAIN_TEXT","threadId":"t1"}`,
		`create_draft {"body":"Yes","replyToMessageId":"m2"}`} {
		if !strings.Contains(got, w) {
			t.Errorf("Gmail not asked %s:\n%s", w, got)
		}
	}
	if strings.Contains(got, "send_message") || strings.Contains(got, "reply ") || strings.Contains(got, "forward") {
		t.Errorf("something sent:\n%s", got)
	}
}

// Workspace search is Google's search_corpus: each kind of result (a mail's thread, a file, an event, a chat
// message) read in her terms, Google's order kept. CONTROL: the server's refusal is an error.
func TestHerSearchIsWorkspaceSearch(t *testing.T) {
	srv, calls := fakeGoogle(t, false, func(tool string, a map[string]any) (any, bool) {
		if tool != "search_corpus" {
			return "no tool", true
		}
		if a["query"] == "boom" {
			return "The caller does not have permission", true
		}
		return map[string]any{"items": []any{
			map[string]any{"gmailResult": map[string]any{"thread": map[string]any{"threadId": "t1", "messages": []any{
				map[string]any{"messageId": "m1", "sender": "anna@x", "subject": "Walks", "snippet": "June, the hills"}}}}},
			map[string]any{"driveResult": map[string]any{"itemId": "f1", "title": "Walks.docx", "contentSnippet": "route", "viewUrl": "https://drive/f1"}},
			map[string]any{"calendarResult": map[string]any{"eventId": "e1", "title": "Photo walk", "location": "Hills", "start": map[string]any{"dateTime": "2027-06-05T09:00:00+03:00"}}},
			map[string]any{"chatResult": map[string]any{"messages": []any{map[string]any{"plaintextBody": "bring a lens", "sender": map[string]any{"displayName": "Dan"}}}}},
		}}, false
	})
	c := New(tok("at"))
	c.SearchURL = srv.URL
	fs, err := c.Search(context.Background(), "photography walks in june")
	if err != nil || len(fs) != 4 {
		t.Fatalf("%+v %v", fs, err)
	}
	if f := fs[0]; f.Kind != "mail" || f.Title != "Walks" || f.Who != "anna@x" || f.ID != "t1" {
		t.Errorf("mail %+v", f)
	}
	if f := fs[1]; f.Kind != "file" || f.URL != "https://drive/f1" {
		t.Errorf("file %+v", f)
	}
	if f := fs[2]; f.Kind != "event" || f.When != "2027-06-05T09:00:00+03:00" || f.Snippet != "Hills" {
		t.Errorf("event %+v", f)
	}
	if f := fs[3]; f.Kind != "chat" || f.Who != "Dan" || f.Snippet != "bring a lens" {
		t.Errorf("chat %+v", f)
	}
	if _, err := c.Search(context.Background(), "boom"); err == nil {
		t.Error("CONTROL: a refusal taken")
	}
	if !strings.Contains(strings.Join(calls(), "\n"), `search_corpus {"query":"photography walks in june"}`) {
		t.Errorf("not asked: %v", calls())
	}
}

// Gmail's MCP as Google runs it (Pascal, 2026-12-05): stateless (initialize refused), and it gives mail only to a call that
// declares form elicitation in its _meta and names itself in headers; a tool the person has not allowed for good comes back
// input_required with Google's question; a search it withholds names its reason. CONTROL: a call without the declaration
// is refused with -32021, as Google refuses it.
func TestGmailIsStatelessAndAsksBeforeItShows(t *testing.T) {
	var mu sync.Mutex
	var inits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
				Meta map[string]any `json:"_meta"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		reply := func(v any) {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": v})
			w.Header().Set("Content-Type", "application/json")
			w.Write(b)
		}
		if q.Method == "initialize" {
			mu.Lock()
			inits++
			mu.Unlock()
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": -32601, "message": "Method not supported"}})
			w.Write(b)
			return
		}
		caps, _ := q.Params.Meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
		el, _ := caps["elicitation"].(map[string]any)
		if _, form := el["form"]; !form || r.Header.Get("MCP-Protocol-Version") != "2026-07-28" || r.Header.Get("Mcp-Method") != "tools/call" ||
			r.Header.Get("Mcp-Name") != q.Params.Name {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": -32021,
				"message": "Action could not be completed. This action requires user confirmation, which this client does not support."}})
			w.WriteHeader(http.StatusBadRequest)
			w.Write(b)
			return
		}
		switch {
		case q.Params.Name == "get_thread":
			reply(map[string]any{"resultType": "input_required", "requestState": "s1", "inputRequests": map[string]any{"approval_choice": map[string]any{
				"method": "elicitation/create", "params": map[string]any{"mode": "form", "message": "read 1 item?", "requestedSchema": map[string]any{
					"properties": map[string]any{"approval_choice": map[string]any{"title": "Allow nina to use get_thread?",
						"enum": []any{"ALLOW_ONCE", "ALLOW_TOOL_ALWAYS", "DENY_ONCE"}}}}}}}})
		case q.Params.Args["query"] == "held":
			v := map[string]any{"resultCountEstimate": "201", "omittedContent": map[string]any{"omittedReasonCounts": []any{
				map[string]any{"omittedCount": 3, "reason": "DATA_PROTECTION_POLICY"}}}}
			reply(map[string]any{"resultType": "complete", "structuredContent": v})
		default:
			v := map[string]any{"resultCountEstimate": "201", "threads": []any{map[string]any{"id": "t1", "messages": []any{
				map[string]any{"id": "m1", "subject": "Security alert", "sender": "no-reply@x"}}}}}
			reply(map[string]any{"resultType": "complete", "structuredContent": v})
		}
	}))
	t.Cleanup(srv.Close)
	c := New(tok("at"))
	c.GmailURL = srv.URL
	ctx := context.Background()
	ms, est, err := c.SearchMail(ctx, "", 3)
	if err != nil || len(ms) != 1 || ms[0].Subject != "Security alert" || est != 201 {
		t.Fatalf("search %+v %d %v", ms, est, err)
	}
	if _, err := c.Thread(ctx, "t1"); !errors.Is(err, ErrApproval) || !strings.Contains(err.Error(), "Allow nina to use get_thread?") {
		t.Fatalf("an unapproved tool: %v", err)
	}
	if _, _, err := c.SearchMail(ctx, "held", 3); !errors.Is(err, ErrWithheld) || !strings.Contains(err.Error(), "DATA_PROTECTION_POLICY") {
		t.Fatalf("withheld said as no mail: %v", err)
	}
	if inits != 0 {
		t.Errorf("Gmail asked to initialize %d times (it is stateless)", inits)
	}
	// CONTROL: Calendar keeps its session (initialize, then the call), without Gmail's declaration
	cal, calls := fakeGoogle(t, false, func(string, map[string]any) (any, bool) { return map[string]any{"events": []any{}}, false })
	c.CalendarURL = cal.URL
	if _, err := c.Events(ctx, "primary", time.Hour, 3); err != nil || len(calls()) != 2 || calls()[0] != "initialize" {
		t.Fatalf("calendar %v %v", err, calls())
	}
}
