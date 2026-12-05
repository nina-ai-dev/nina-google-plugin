// Package workspace is the person's Google Calendar, Tasks and Gmail through Google's own MCP servers (the Workspace MCP
// servers, GA: calendarmcp.googleapis.com and tasksmcp.googleapis.com; the user, 2026-12-04: "Google MCP to all
// services is our new foundation"). No REST call to Calendar or Tasks is made here: each read and write is one of
// Google's MCP tools (list_events, create_event, list_task_lists, list_tasks, create_task, complete_task), called
// over streamable HTTP with the person's OAuth access token as the bearer.
//
// The project must have the Calendar MCP API (and the Calendar API) and the Tasks MCP API enabled: the personal-mode
// onboarding page (apis=ws,wsmcp,tasksmcp) does. Scopes: calendar.events and tasks (the sign-in's). From 2027-02-01
// Google requires agents to reach Workspace data through these servers (the Workspace AI Tools Addendum); the
// Standard tier is 5,000 requests a day per project and product.
package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/google"
)

// Google's MCP servers (the full toolsets: /mcp/v1self lacks the deletes).
const (
	CalendarURL = "https://calendarmcp.googleapis.com/mcp/v1"
	TasksURL    = "https://tasksmcp.googleapis.com/mcp/v1"
)

// TokenSource gives the person's access tokens (google.Client refreshing its token file; creds.Store).
type TokenSource interface {
	AccessToken(ctx context.Context) (string, error)
}

// Client is the person's Calendar and Tasks through Google's MCP servers.
type Client struct {
	Src                             TokenSource
	HTTP                            *http.Client
	CalendarURL, TasksURL, GmailURL string
	SearchURL                       string
	Now                             func() time.Time

	mu       sync.Mutex
	sessions map[string]string // server → Mcp-Session-Id ("" once initialized without one)
	lists    []google.List
	listAt   time.Time
	id       int
}

// New is a client of Google's servers with the person's tokens.
func New(src TokenSource) *Client {
	return &Client{Src: src, HTTP: &http.Client{Timeout: 30 * time.Second}, CalendarURL: CalendarURL, TasksURL: TasksURL, GmailURL: GmailURL, Now: time.Now}
}

// Error is a tool's own error answer (isError): Google's words.
type Error struct{ Tool, Text string }

func (e *Error) Error() string { return "google " + e.Tool + ": " + e.Text }

// rpc posts one JSON-RPC request to a server; out (if not nil) takes its result.
func (c *Client) rpc(ctx context.Context, server, method string, params, out any) error {
	return c.rpcH(ctx, server, method, params, out, nil)
}

// rpcH is rpc with extra headers (a stateless MCP request's own: its version, method and tool).
func (c *Client) rpcH(ctx context.Context, server, method string, params, out any, headers map[string]string) error {
	tok, err := c.Src.AccessToken(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.id++
	id := c.id
	sid := c.sessions[server]
	c.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	qp := ""
	if q, ok := c.Src.(interface{ QuotaProject() string }); ok { // the person's project's quota (s-5621d2ba)
		qp = q.QuotaProject()
	}
	send := func(qp string) (*http.Response, []byte, error) {
		req, _ := http.NewRequestWithContext(ctx, "POST", server, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok)
		if qp != "" {
			req.Header.Set("x-goog-user-project", qp)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return resp, body, nil
	}
	resp, body, err := send(qp)
	if err != nil {
		return err
	}
	if qp != "" && resp.StatusCode == 403 && bytes.Contains(body, []byte("serviceusage.services.use")) {
		// her project just made: its owner's permission to carry the quota still propagating (live, 2026-12-05):
		// the call on the sign-in client's quota meanwhile
		if resp, body, err = send(""); err != nil {
			return err
		}
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("google %s: %s %s", host(server), resp.Status, strings.TrimSpace(string(body[:min(len(body), 300)])))
	}
	if method == "initialize" {
		c.mu.Lock()
		if c.sessions == nil {
			c.sessions = map[string]string{}
		}
		c.sessions[server] = resp.Header.Get("Mcp-Session-Id")
		c.mu.Unlock()
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") { // the answer as one SSE event
		var data []string
		for _, l := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(l, "data:") {
				data = append(data, strings.TrimSpace(l[5:]))
			}
		}
		body = []byte(strings.Join(data, "\n"))
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("google %s: %s: %w", host(server), method, err)
	}
	if r.Error != nil {
		return fmt.Errorf("google %s: %s: %s (%d)", host(server), method, r.Error.Message, r.Error.Code)
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func host(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.SplitN(u, "/", 2)[0]
}

// Stateless MCP (protocol 2026-07-28), as Gmail's server speaks it: no session; every call declares the client and its form
// elicitation in _meta and names itself in headers. Without the declaration Gmail withholds every message
// (DATA_PROTECTION_POLICY, or -32021 "requires user confirmation"); with it, Google asks the person "Allow nina to use
// search_threads?" once (input_required) unless they chose "Always allow this tool" for the client named "nina"
// (Pascal, 2026-12-05: the person's choice, granted for search_threads and get_thread).
const statelessVersion = "2026-07-28"

var statelessMeta = map[string]any{
	"io.modelcontextprotocol/protocolVersion":    statelessVersion,
	"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "nina", "version": "0.5.3"},
	"io.modelcontextprotocol/clientCapabilities": map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
}

// ErrApproval: Google asks the person to confirm the call (its question in the error); Nina cannot answer it for them yet.
var ErrApproval = errors.New("Google asks the person to confirm")

func (c *Client) stateless(server string) bool { return server == c.gmail() }

// Call is one of Google's tools on a server: its structured answer into out.
func (c *Client) Call(ctx context.Context, server, tool string, args map[string]any, out any) error {
	c.mu.Lock()
	_, ready := c.sessions[server]
	c.mu.Unlock()
	if !ready && !c.stateless(server) {
		if err := c.rpc(ctx, server, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "nina-google", "version": "0.3.0"}}, nil); err != nil {
			return err
		}
	}
	var r struct {
		Content []struct {
			Type, Text string
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if args == nil {
		args = map[string]any{}
	}
	if c.stateless(server) {
		var q struct {
			ResultType    string `json:"resultType"`
			InputRequests map[string]struct {
				Params struct {
					Message         string
					RequestedSchema struct {
						Properties map[string]struct{ Title string }
					}
				}
			} `json:"inputRequests"`
		}
		var raw json.RawMessage
		if err := c.rpcH(ctx, server, "tools/call", map[string]any{"name": tool, "arguments": args, "_meta": statelessMeta}, &raw,
			map[string]string{"MCP-Protocol-Version": statelessVersion, "Mcp-Method": "tools/call", "Mcp-Name": tool}); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &q); err == nil && q.ResultType == "input_required" {
			var asks []string
			for k, in := range q.InputRequests {
				if p, ok := in.Params.RequestedSchema.Properties[k]; ok && p.Title != "" {
					asks = append(asks, p.Title)
				}
			}
			return fmt.Errorf("google %s: %w: %s (her settings: Google, or the person's \"Always allow\" for this tool)", tool, ErrApproval,
				strings.Join(asks, "; "))
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("google %s: %s: %w", host(server), tool, err)
		}
	} else if err := c.rpc(ctx, server, "tools/call", map[string]any{"name": tool, "arguments": args}, &r); err != nil {
		return err
	}
	text := ""
	for _, p := range r.Content {
		if p.Type == "text" || p.Type == "" {
			text += p.Text
		}
	}
	if r.IsError {
		return &Error{Tool: tool, Text: strings.TrimSpace(text)}
	}
	if out == nil {
		return nil
	}
	if len(r.Structured) > 0 && string(r.Structured) != "null" {
		return json.Unmarshal(r.Structured, out)
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return json.Unmarshal([]byte(text), out)
}

// ---- Calendar

type when struct{ DateTime, Date string }

// Events: a calendar's events from now on, within the window, in words ("Mon 10:00 Dentist").
func (c *Client) Events(ctx context.Context, id string, window time.Duration, n int) ([]string, error) {
	now := c.Now()
	const local = "2006-01-02T15:04:05" // Google's rule: local time, no offset, no Z
	args := map[string]any{"startTime": now.Format(local), "endTime": now.Add(window).Format(local), "orderBy": "startTime", "pageSize": n}
	if z := zone(now); z != "" {
		args["timeZone"] = z
	}
	if id != "" && id != "primary" {
		args["calendarId"] = id
	}
	var r struct {
		Events []struct {
			Summary, Location string
			Start             when
		}
	}
	if err := c.Call(ctx, c.CalendarURL, "list_events", args, &r); err != nil {
		return nil, err
	}
	var out []string
	for i, e := range r.Events {
		if i == n {
			break
		}
		at := e.Start.Date
		if t, err := time.Parse(time.RFC3339, e.Start.DateTime); err == nil {
			at = t.In(now.Location()).Format("Mon 15:04")
		} else if t, err := time.Parse("2006-01-02", e.Start.Date); err == nil {
			at = t.Format("Mon") + " (all day)"
		}
		s := at + " " + e.Summary
		if e.Location != "" {
			s += " (" + e.Location + ")"
		}
		out = append(out, s)
	}
	return out, nil
}

// zone: the IANA name of the local zone, for Google to read the times as local: the location's own name, else TZ,
// else /etc/localtime's link ("" when none is known: Google then takes the calendar's own zone).
func zone(t time.Time) string {
	if n := t.Location().String(); n == "UTC" || strings.Contains(n, "/") {
		return n
	}
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" && !strings.HasPrefix(tz, "/") {
		return tz
	}
	if l, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(l, "zoneinfo/"); i >= 0 {
			return l[i+len("zoneinfo/"):]
		}
	}
	return ""
}

// CreateEvent: an event in a calendar (start and end local "2006-01-02 15:04:05").
func (c *Client) CreateEvent(ctx context.Context, id, summary, start, end, note string) error {
	const in, out = "2006-01-02 15:04:05", "2006-01-02T15:04:05"
	s, err := time.ParseInLocation(in, start, time.Local)
	if err != nil {
		return err
	}
	e, err := time.ParseInLocation(in, end, time.Local)
	if err != nil {
		return err
	}
	args := map[string]any{"summary": summary, "startTime": s.Format(out), "endTime": e.Format(out), "notificationLevel": "NONE"}
	if z := zone(c.Now()); z != "" {
		args["timeZone"] = z
	}
	if note != "" {
		args["description"] = note
	}
	if id != "" && id != "primary" {
		args["calendarId"] = id
	}
	return c.Call(ctx, c.CalendarURL, "create_event", args, nil)
}

// ---- Tasks

type task struct {
	ID, Title, TaskListID, ScheduledDate, DeadlineDate, LastModified string
}

// TaskLists are the person's task lists (cached a minute).
func (c *Client) TaskLists(ctx context.Context) ([]google.List, error) {
	c.mu.Lock()
	if c.lists != nil && c.Now().Sub(c.listAt) < time.Minute {
		l := c.lists
		c.mu.Unlock()
		return l, nil
	}
	c.mu.Unlock()
	var r struct {
		TaskLists []struct{ ID, Title string }
	}
	if err := c.Call(ctx, c.TasksURL, "list_task_lists", nil, &r); err != nil {
		return nil, err
	}
	out := []google.List{}
	for _, l := range r.TaskLists {
		out = append(out, google.List{ID: l.ID, Title: l.Title})
	}
	c.mu.Lock()
	c.lists, c.listAt = out, c.Now()
	c.mu.Unlock()
	return out, nil
}

// listID: a list by its id or title; "@default" or "" is the person's default list (Google's "~default").
func (c *Client) listID(ctx context.Context, id string) (string, error) {
	if id == "" || id == "@default" || id == "~default" {
		return "~default", nil
	}
	ls, err := c.TaskLists(ctx)
	if err != nil {
		return "", err
	}
	for _, l := range ls {
		if l.ID == id {
			return id, nil
		}
	}
	for _, l := range ls {
		if strings.EqualFold(l.Title, id) {
			return l.ID, nil
		}
	}
	return "", fmt.Errorf("no task list %q", id)
}

func (c *Client) tasks(ctx context.Context, list string) ([]task, error) {
	var r struct{ Tasks []task }
	err := c.Call(ctx, c.TasksURL, "list_tasks", map[string]any{"filter": map[string]any{"taskListId": list, "state": "UNCOMPLETED"}, "pageSize": 100}, &r)
	return r.Tasks, err
}

// Tasks: a list's open tasks, with their times (the due day: the deadline, else the day it is scheduled for).
func (c *Client) Tasks(ctx context.Context, id string) ([]google.Task, error) {
	list, err := c.listID(ctx, id)
	if err != nil {
		return nil, err
	}
	ts, err := c.tasks(ctx, list)
	if err != nil {
		return nil, err
	}
	var out []google.Task
	for _, t := range ts {
		u, _ := time.Parse(time.RFC3339, t.LastModified)
		d := t.DeadlineDate
		if d == "" {
			d = t.ScheduledDate
		}
		out = append(out, google.Task{Title: t.Title, Updated: u, Due: d})
	}
	return out, nil
}

// Items: a list's open tasks, their titles.
func (c *Client) Items(ctx context.Context, id string) ([]string, error) {
	ts, err := c.Tasks(ctx, id)
	var out []string
	for _, t := range ts {
		out = append(out, t.Title)
	}
	return out, err
}

// AddItem: a task on a list (due "2006-01-02" or "": its deadline).
func (c *Client) AddItem(ctx context.Context, id, summary, due, note string) error {
	list, err := c.listID(ctx, id)
	if err != nil {
		return err
	}
	args := map[string]any{"title": summary, "taskListId": list}
	if note != "" {
		args["description"] = note
	}
	if due != "" {
		args["deadlineDate"] = due
		if z := zone(c.Now()); z != "" {
			args["timeZone"] = z
		}
	}
	return c.Call(ctx, c.TasksURL, "create_task", args, nil)
}

// RemoveItem: a task off a list, by its own title on it: marked done (complete_task). Google's delete_task asks the
// person to confirm (MCP form elicitation) and her tasks do not answer such a form for them; a task done leaves the
// open list the same and can be brought back.
func (c *Client) RemoveItem(ctx context.Context, id, item string) error {
	list, err := c.listID(ctx, id)
	if err != nil {
		return err
	}
	ts, err := c.tasks(ctx, list)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Title == item {
			return c.Call(ctx, c.TasksURL, "complete_task", map[string]any{"taskId": t.ID}, nil)
		}
	}
	return errors.New("no " + fmt.Sprintf("%q", item) + " on it")
}

// ---- Gmail (gmailmcp.googleapis.com): her reading of the person's mail and her drafts. No sending: a draft is what
// she writes, the person sends it (Gmail's send_message, reply and forward are not used here).

// GmailURL is Gmail's MCP server.
const GmailURL = "https://gmailmcp.googleapis.com/mcp/v1"

// Mail is one message as she reads it.
type Mail struct {
	ID, ThreadID, From, To, Subject, Date, Snippet, Body string
	Unread                                               bool
}

type gmailMessage struct {
	ID, ThreadID, Sender, Subject, Date, Snippet, PlaintextBody string
	ToRecipients, LabelIDs                                      []string
	AddressDisplayNames                                         []struct{ Address, DisplayName string }
}

func (m gmailMessage) mail() Mail {
	from := m.Sender
	for _, a := range m.AddressDisplayNames {
		if a.DisplayName != "" && strings.Contains(m.Sender, a.Address) {
			from = a.DisplayName
		}
	}
	unread := false
	for _, l := range m.LabelIDs {
		unread = unread || l == "UNREAD"
	}
	return Mail{ID: m.ID, ThreadID: m.ThreadID, From: from, To: strings.Join(m.ToRecipients, ", "), Subject: m.Subject, Date: m.Date,
		Snippet: m.Snippet, Body: m.PlaintextBody, Unread: unread}
}

func (c *Client) gmail() string {
	if c.GmailURL != "" {
		return c.GmailURL
	}
	return GmailURL
}

// ErrWithheld: Gmail's MCP found mail but gave none of it (its data protection: a confirmation Nina cannot ask yet).
var ErrWithheld = errors.New("mail withheld")

// SearchMail: the threads a Gmail query finds (Gmail's syntax: "is:unread in:inbox", "from:x"), each its latest
// message; and Gmail's estimate of how many match.
func (c *Client) SearchMail(ctx context.Context, query string, n int) ([]Mail, int, error) {
	var r struct {
		Threads []struct {
			ID       string
			Messages []gmailMessage
		}
		ResultCountEstimate json.Number // Gmail's MCP sends it as a string ("201"), a number elsewhere: either is read
		// OmittedContent: the threads Gmail's MCP withheld, by reason (DATA_PROTECTION_POLICY: it gives a mailbox's
		// content only to a client that asks the person to confirm, by MCP form elicitation, which Nina cannot yet)
		OmittedContent struct {
			OmittedReasonCounts []struct {
				OmittedCount int
				Reason       string
			}
		}
	}
	args := map[string]any{"pageSize": max(1, min(n, 50))}
	if query != "" {
		args["query"] = query
	}
	if err := c.Call(ctx, c.gmail(), "search_threads", args, &r); err != nil {
		return nil, 0, err
	}
	var out []Mail
	for _, t := range r.Threads {
		if len(t.Messages) == 0 {
			continue
		}
		m := t.Messages[len(t.Messages)-1].mail()
		if m.ThreadID == "" {
			m.ThreadID = t.ID
		}
		out = append(out, m)
	}
	est, _ := r.ResultCountEstimate.Int64()
	if len(out) == 0 { // withheld is not "no mail": said as such, never as an empty mailbox (Pascal, 2026-12-05)
		var why []string
		held := 0
		for _, o := range r.OmittedContent.OmittedReasonCounts {
			held += o.OmittedCount
			why = append(why, o.Reason)
		}
		if held > 0 {
			return nil, int(est), fmt.Errorf("%w: Gmail withheld the %d threads it found (about %d match; %s): it shows a mailbox's "+
				"content only to an app that asks the person to confirm each read, and Nina cannot ask yet", ErrWithheld, held, est,
				strings.Join(why, ", "))
		}
	}
	return out, max(int(est), len(out)), nil
}

// Thread: a thread's messages in order, as plain text.
func (c *Client) Thread(ctx context.Context, id string) ([]Mail, error) {
	var r struct{ Messages []gmailMessage }
	if err := c.Call(ctx, c.gmail(), "get_thread", map[string]any{"threadId": id, "messageFormat": "PLAIN_TEXT"}, &r); err != nil {
		return nil, err
	}
	var out []Mail
	for _, m := range r.Messages {
		out = append(out, m.mail())
	}
	return out, nil
}

// Draft: a draft in the person's Gmail (a reply when replyTo is a message's id); its id.
func (c *Client) Draft(ctx context.Context, to []string, subject, body, replyTo string) (string, error) {
	args := map[string]any{"body": body}
	if len(to) > 0 {
		args["to"] = to
	}
	if subject != "" {
		args["subject"] = subject
	}
	if replyTo != "" {
		args["replyToMessageId"] = replyTo
	}
	var r struct{ ID string }
	err := c.Call(ctx, c.gmail(), "create_draft", args, &r)
	return r.ID, err
}

// ---- Workspace search (workspacemcp.googleapis.com, Google's Developer Preview): one search across the person's
// Gmail, Drive, Calendar and Chat (the user, 2026-12-04: "the most important to be integrated as a tool"). A product
// whose scope the sign-in lacks is left out of the results by Google.

// SearchURL is Workspace search's MCP server.
const SearchURL = "https://workspacemcp.googleapis.com/mcp/v1"

// Found is one result of a Workspace search.
type Found struct {
	Kind                           string // mail, file, event, chat
	Title, Who, When, Snippet, URL string
	ID                             string // a mail's thread, a file's, an event's
}

type dateOrTime struct{ Date, DateTime string }

func (d dateOrTime) String() string {
	if d.DateTime != "" {
		return d.DateTime
	}
	return d.Date
}

// Search: what Workspace search finds for the words, as Google ranks it.
func (c *Client) Search(ctx context.Context, query string) ([]Found, error) {
	var r struct {
		Items []struct {
			GmailResult *struct {
				Thread struct {
					ThreadID string
					Messages []struct{ MessageID, Sender, Subject, Snippet, ViewURL string }
				}
			}
			DriveResult *struct {
				ItemID, Title, MimeType, ContentSnippet, ViewURL string
			}
			CalendarResult *struct {
				EventID, Title, Location, Description, ViewURL string
				Start                                          dateOrTime
			}
			ChatResult *struct {
				Messages []struct {
					PlaintextBody, CreateTime, ViewURL string
					Sender                             struct{ DisplayName, Email string }
				}
			}
		}
	}
	u := c.SearchURL
	if u == "" {
		u = SearchURL
	}
	if err := c.Call(ctx, u, "search_corpus", map[string]any{"query": query}, &r); err != nil {
		return nil, err
	}
	var out []Found
	for _, it := range r.Items {
		switch {
		case it.GmailResult != nil && len(it.GmailResult.Thread.Messages) > 0:
			ms := it.GmailResult.Thread.Messages
			m := ms[len(ms)-1]
			out = append(out, Found{Kind: "mail", Title: m.Subject, Who: m.Sender, Snippet: m.Snippet, URL: m.ViewURL, ID: it.GmailResult.Thread.ThreadID})
		case it.DriveResult != nil:
			d := it.DriveResult
			out = append(out, Found{Kind: "file", Title: d.Title, Snippet: d.ContentSnippet, URL: d.ViewURL, ID: d.ItemID})
		case it.CalendarResult != nil:
			e := it.CalendarResult
			s := e.Location
			if e.Description != "" {
				s = strings.TrimSpace(s + " " + e.Description)
			}
			out = append(out, Found{Kind: "event", Title: e.Title, When: e.Start.String(), Snippet: s, URL: e.ViewURL, ID: e.EventID})
		case it.ChatResult != nil && len(it.ChatResult.Messages) > 0:
			m := it.ChatResult.Messages[len(it.ChatResult.Messages)-1]
			who := m.Sender.DisplayName
			if who == "" {
				who = m.Sender.Email
			}
			out = append(out, Found{Kind: "chat", Who: who, When: m.CreateTime, Snippet: m.PlaintextBody, URL: m.ViewURL})
		}
	}
	return out, nil
}
