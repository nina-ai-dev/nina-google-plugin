// nina-google: the google-services plugin as its own process (the user, 2026-12-03: "a binary is a plugin, shipped
// separately and stored on the mounted volume"; Nina's persona in Docker links no plugin). Nina starts it from her
// plugin store (plugin.yaml process:) with its data folder and an address, and:
//
//   - takes its tools as an MCP server (POST /mcp, streamable HTTP, JSON answers): her tasks read and change the
//     person's Google Calendar and Tasks with them, each one a call of Google's own MCP servers (package workspace;
//     the user, 2026-12-04: Google only through its official MCP). Each call is logged on her side as one no card covered;
//   - takes its lines into her world (her panel's "observe" action): the next events, the open tasks, every few
//     minutes, so both her models see them without calling anything.
//
// Its credential is the file nina-google-auth writes (the person's own OAuth client and refresh token), in its data
// folder: NINA_PLUGIN_DATA/google-token.json, chmod 600. Without it, it serves no tools, says why in its log and on
// her world, and checks again each minute.
//
//	NINA_PLUGIN_LISTEN=127.0.0.1:8791 NINA_URL=http://127.0.0.1:8770 NINA_PLUGIN_DATA=~/.local/share/nina/google nina-google
//
// Environment (Nina sets it; the flags override): NINA_PLUGIN_LISTEN, NINA_URL, NINA_PLUGIN_DATA,
// NINA_GOOGLE_CALENDAR (default primary: the signed-in account's own), NINA_GOOGLE_LIST (default @default).
// No Go code of Nina's is linked: the process boundary is HTTP.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-google-plugin/workspace"
)

// Agenda is what the tools and the lines use of Google (google.Client; tests: a fake).
type Agenda interface {
	Events(ctx context.Context, id string, window time.Duration, n int) ([]string, error)
	CreateEvent(ctx context.Context, id, summary, start, end, note string) error
	Tasks(ctx context.Context, id string) ([]google.Task, error)
	TaskLists(ctx context.Context) ([]google.List, error)
	AddItem(ctx context.Context, id, summary, due, note string) error
	RemoveItem(ctx context.Context, id, item string) error
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	return p
}

func main() {
	listen := flag.String("listen", env("NINA_PLUGIN_LISTEN", "127.0.0.1:8791"), "where its MCP server listens")
	nina := flag.String("nina", env("NINA_URL", "http://127.0.0.1:8770"), "Nina's panel (her world's lines)")
	data := flag.String("data", env("NINA_PLUGIN_DATA", "~/.local/share/nina/google"), "its data folder (google-token.json)")
	cal := flag.String("calendar", env("NINA_GOOGLE_CALENDAR", "primary"), "the calendar read and written")
	list := flag.String("list", env("NINA_GOOGLE_LIST", "@default"), "the task list read and written")
	every := flag.Duration("every", 5*time.Minute, "her world's lines, this often")
	flag.Parse()
	log.SetFlags(log.Ltime)
	tokPath := filepath.Join(expand(*data), "google-token.json")
	s := &Server{Calendar: *cal, List: *list}
	load := func() {
		b, err := os.ReadFile(tokPath)
		if err != nil {
			s.setAgenda(nil, fmt.Sprintf("no Google sign-in yet (%s: run nina-google-auth and put its file there)", tokPath))
			return
		}
		var t google.Token
		if err := json.Unmarshal(b, &t); err != nil || t.RefreshToken == "" {
			s.setAgenda(nil, fmt.Sprintf("%s is not a sign-in file (nina-google-auth's)", tokPath))
			return
		}
		s.setAgenda(workspace.New(google.New(t)), "") // Calendar and Tasks through Google's own MCP servers only
	}
	load()
	go func() {
		for range time.Tick(time.Minute) {
			if s.agenda() == nil {
				load()
			}
		}
	}()
	w := &World{Nina: strings.TrimRight(*nina, "/"), S: s, Token: os.Getenv("NINA_PLUGIN_TOKEN")}
	go func() {
		time.Sleep(5 * time.Second) // her panel first
		for {
			w.Push(context.Background())
			time.Sleep(*every)
		}
	}()
	mux := http.NewServeMux()
	mux.Handle("/mcp", s)
	log.Printf("nina-google: MCP at http://%s/mcp; her world through %s; calendar %s, list %s", *listen, *nina, *cal, *list)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

// Server is the MCP server: the tools over Agenda.
type Server struct {
	Calendar, List string
	mu             sync.Mutex
	ag             Agenda
	why            string // no agenda: why
}

func (s *Server) setAgenda(a Agenda, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (a == nil) != (s.ag == nil) || why != s.why {
		if a != nil {
			log.Printf("signed in: Google Calendar and Tasks")
		} else {
			log.Print(why)
		}
	}
	s.ag, s.why = a, why
}

func (s *Server) agenda() Agenda { s.mu.Lock(); defer s.mu.Unlock(); return s.ag }

type tool struct {
	Name, Description string
	Schema            map[string]any
	call              func(ctx context.Context, a Agenda, args map[string]any) (string, error)
}

func props(req []string, p map[string]string) map[string]any {
	ps := map[string]any{}
	for k, d := range p {
		ps[k] = map[string]any{"type": "string", "description": d}
	}
	if req == nil {
		req = []string{}
	}
	return map[string]any{"type": "object", "properties": ps, "required": req}
}

func str(a map[string]any, k string) string { v, _ := a[k].(string); return strings.TrimSpace(v) }

func (s *Server) tools() []tool {
	or := func(v, d string) string {
		if v == "" {
			return d
		}
		return v
	}
	return []tool{
		{"google_calendar_events", "The person's Google Calendar: the events from now on, within days (default 7), in words.",
			props(nil, map[string]string{"days": "how many days ahead (default 7)", "calendar": "a calendar id (default the person's own)"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				days := 7
				if d := str(args, "days"); d != "" {
					fmt.Sscan(d, &days)
				}
				if n, ok := args["days"].(float64); ok {
					days = int(n)
				}
				days = max(1, min(days, 60))
				ev, err := a.Events(ctx, or(str(args, "calendar"), s.Calendar), time.Duration(days)*24*time.Hour, 50)
				if err != nil || len(ev) == 0 {
					return fmt.Sprintf("no events in the next %d days", days), err
				}
				return strings.Join(ev, "\n"), nil
			}},
		{"google_calendar_add", "Put an event in the person's Google Calendar. start and end in local time, \"YYYY-MM-DD HH:MM\".",
			props([]string{"summary", "start", "end"}, map[string]string{"summary": "the event's title", "start": "YYYY-MM-DD HH:MM",
				"end": "YYYY-MM-DD HH:MM", "note": "its description (optional)", "calendar": "a calendar id (default the person's own)"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				st, en, err := localTimes(str(args, "start"), str(args, "end"))
				if err != nil {
					return "", err
				}
				if err := a.CreateEvent(ctx, or(str(args, "calendar"), s.Calendar), str(args, "summary"), st, en, str(args, "note")); err != nil {
					return "", err
				}
				return "added: " + str(args, "summary") + ", " + str(args, "start"), nil
			}},
		{"google_tasks", "The open tasks on one of the person's Google Tasks lists (default the first), with their due days.",
			props(nil, map[string]string{"list": "a list's title or id (default the person's first)"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				ts, err := a.Tasks(ctx, or(str(args, "list"), s.List))
				if err != nil || len(ts) == 0 {
					return "no open tasks", err
				}
				var out []string
				for _, t := range ts {
					l := t.Title
					if t.Due != "" {
						l += " (due " + t.Due + ")"
					}
					out = append(out, l)
				}
				return strings.Join(out, "\n"), nil
			}},
		{"google_task_lists", "The person's Google Tasks lists, by title.", props(nil, nil),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				ls, err := a.TaskLists(ctx)
				var out []string
				for _, l := range ls {
					out = append(out, l.Title)
				}
				return strings.Join(out, "\n"), err
			}},
		{"google_task_add", "Put a task on one of the person's Google Tasks lists. due \"YYYY-MM-DD\" or empty.",
			props([]string{"title"}, map[string]string{"title": "the task", "due": "YYYY-MM-DD (optional)", "note": "a note (optional)",
				"list": "a list's title or id (default the person's first)"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				if err := a.AddItem(ctx, or(str(args, "list"), s.List), str(args, "title"), str(args, "due"), str(args, "note")); err != nil {
					return "", err
				}
				return "added: " + str(args, "title"), nil
			}},
		{"google_task_remove", "Take a task off one of the person's Google Tasks lists, by its title as it is on the list.",
			props([]string{"title"}, map[string]string{"title": "its title on the list", "list": "a list's title or id (default the person's first)"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				if err := a.RemoveItem(ctx, or(str(args, "list"), s.List), str(args, "title")); err != nil {
					return "", err
				}
				return "removed: " + str(args, "title"), nil
			}},
	}
}

// localTimes: "YYYY-MM-DD HH:MM" (or with seconds) to the agenda's "2006-01-02 15:04:05"; the end after the start.
func localTimes(start, end string) (string, string, error) {
	parse := func(v string) (time.Time, error) {
		for _, f := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02T15:04:05"} {
			if t, err := time.ParseInLocation(f, v, time.Local); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf("%q: YYYY-MM-DD HH:MM", v)
	}
	s, err := parse(start)
	if err != nil {
		return "", "", err
	}
	e, err := parse(end)
	if err != nil {
		return "", "", err
	}
	if !e.After(s) {
		return "", "", errors.New("the end is not after the start")
	}
	const f = "2006-01-02 15:04:05"
	return s.Format(f), e.Format(f), nil
}

type rpc struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST JSON-RPC", http.StatusMethodNotAllowed)
		return
	}
	var q rpc
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(q.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	result, rerr := s.handle(r.Context(), q)
	out := map[string]any{"jsonrpc": "2.0", "id": q.ID}
	if rerr != nil {
		out["error"] = map[string]any{"code": -32601, "message": rerr.Error()}
	} else {
		out["result"] = result
	}
	if q.Method == "initialize" {
		b := make([]byte, 8)
		rand.Read(b)
		w.Header().Set("Mcp-Session-Id", hex.EncodeToString(b))
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (s *Server) handle(ctx context.Context, q rpc) (any, error) {
	switch q.Method {
	case "initialize":
		return map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "nina-google", "version": "0.3.0"}}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		// listed signed in or not: Nina takes them once, at her start; a call before the sign-in says it is missing
		ts := []map[string]any{}
		for _, t := range s.tools() {
			ts = append(ts, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema})
		}
		return map[string]any{"tools": ts}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, err
		}
		text, isErr := s.call(ctx, p.Name, p.Arguments)
		return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isErr}, nil
	}
	return nil, fmt.Errorf("no method %s", q.Method)
}

func (s *Server) call(ctx context.Context, name string, args map[string]any) (string, bool) {
	a := s.agenda()
	if a == nil {
		s.mu.Lock()
		why := s.why
		s.mu.Unlock()
		return why, true
	}
	for _, t := range s.tools() {
		if t.Name == name {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			text, err := t.call(ctx, a, args)
			if err != nil {
				log.Printf("%s: %v", name, err)
				return name + ": " + err.Error(), true
			}
			return text, false
		}
	}
	return "no tool " + name, true
}

// World pushes the agenda's lines into her world (her panel's observe action): the next events and the open tasks.
type World struct {
	Nina  string
	S     *Server
	HTTP  *http.Client
	Token string // its own (NINA_PLUGIN_TOKEN): her panel takes a plugin's lines only with it
}

// Lines are what she is told now: key → line.
func (w *World) Lines(ctx context.Context) map[string]string {
	a := w.S.agenda()
	if a == nil {
		w.S.mu.Lock()
		why := w.S.why
		w.S.mu.Unlock()
		return map[string]string{"google": "google: " + why}
	}
	out := map[string]string{"google": "google: signed in (Calendar and Tasks)"}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if ev, err := a.Events(ctx, w.S.Calendar, 48*time.Hour, 8); err != nil {
		out["google_calendar"] = "calendar: not read (" + err.Error() + ")"
	} else if len(ev) == 0 {
		out["google_calendar"] = "calendar: nothing in the next two days"
	} else {
		out["google_calendar"] = "calendar, the next two days: " + strings.Join(ev, "; ")
	}
	if ts, err := a.Tasks(ctx, w.S.List); err != nil {
		out["google_tasks"] = "tasks: not read (" + err.Error() + ")"
	} else if len(ts) == 0 {
		out["google_tasks"] = "tasks: none open"
	} else {
		var names []string
		for i, t := range ts {
			if i == 12 {
				names = append(names, fmt.Sprintf("and %d more", len(ts)-12))
				break
			}
			n := t.Title
			if t.Due != "" {
				n += " (due " + t.Due + ")"
			}
			names = append(names, n)
		}
		out["google_tasks"] = fmt.Sprintf("tasks open (%d): %s", len(ts), strings.Join(names, "; "))
	}
	return out
}

// Push posts the lines to her panel; she not answering (a restart) is said in the log and tried at the next round.
func (w *World) Push(ctx context.Context) {
	hc := w.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	for k, l := range w.Lines(ctx) {
		arg, _ := json.Marshal(map[string]string{"key": k, "line": l, "token": w.Token})
		body, _ := json.Marshal(map[string]string{"action": "observe", "arg": string(arg)})
		resp, err := hc.Post(w.Nina+"/api/do", "application/json", bytes.NewReader(body))
		if err != nil {
			log.Printf("her panel: %v", err)
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			log.Printf("her panel: observe %s: %s", k, resp.Status)
		}
	}
}
