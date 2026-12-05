// Package google is Nina's agenda without Home Assistant: Google Calendar (v3) and Google Tasks (v1)
// called directly, as agenda.Backend (her rules' writes) and as the read tools' lists and calendars
// (the redesign's Google services, s-b478fe59). The person's own OAuth client and one sign-in give a
// refresh token kept in a file (chmod 600); its access tokens are fetched here as they expire.
//
// Scopes: https://www.googleapis.com/auth/calendar.events and https://www.googleapis.com/auth/tasks; for her
// photo albums (photos.go) photoslibrary.readonly.appcreateddata and photoslibrary.appendonly.
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Token is the credential file: the OAuth client and the person's refresh token.
type Token struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
}

// Client calls Google's APIs with the person's token.
type Client struct {
	tok  Token
	HTTP *http.Client
	// the endpoints (tests: an httptest server)
	TokenURL, CalendarURL, TasksURL, PhotosURL, PickerURL string
	// Calendars: the agenda's calendar ids by name (Google's calendarList needs a wider scope than
	// calendar.events: the person names them in the config)
	Calendars map[string]string
	Now       func() time.Time

	// QuotaWaits: a call refused for its quota project waits each of these before it is sent again, then goes without
	// it (nil: 2, 4, 8 s); Logf: that said (nil: not)
	QuotaWaits []time.Duration
	Logf       func(format string, args ...any)

	// Src gives the access tokens (creds.Store: the one holder of her credential); nil: the client
	// refreshes its own token (tests, and a Token given to New)
	Src TokenSource

	mu     sync.Mutex
	access string
	until  time.Time
	lists  []List // the task lists, read once a minute at most
	listAt time.Time
}

// List is a task list.
type List struct{ ID, Title string }

// TokenSource is where a client's access tokens come from (creds.Store).
type TokenSource interface {
	AccessToken(ctx context.Context) (string, error)
}

// QuotaSource is a token source that names the project whose quota her calls use (creds.Store: the person's tasks
// project her setup made, PROTOTYPE s-5621d2ba): sent as x-goog-user-project, so the calls of a sign-in made with
// Nina's own client count on the person's project, not on Nina's sign-in project.
type QuotaSource interface {
	QuotaProject() string
}

// authorize puts the token on a request, and the quota project where her credential names one.
func (c *Client) authorize(req *http.Request, tok string) {
	req.Header.Set("Authorization", "Bearer "+tok)
	if q, ok := c.Src.(QuotaSource); ok {
		if p := q.QuotaProject(); p != "" {
			req.Header.Set("x-goog-user-project", p)
		}
	}
}

// FromSource is a client whose access tokens come from src (creds.Store).
func FromSource(src TokenSource) *Client {
	c := New(Token{})
	c.Src = src
	return c
}

// New is a client for a token.
func New(t Token) *Client {
	return &Client{tok: t, HTTP: &http.Client{Timeout: 20 * time.Second},
		TokenURL: "https://oauth2.googleapis.com/token", CalendarURL: "https://www.googleapis.com/calendar/v3",
		TasksURL: "https://tasks.googleapis.com/tasks/v1", Now: time.Now}
}

func (c *Client) token(ctx context.Context) (string, error) {
	if c.Src != nil {
		return c.Src.AccessToken(ctx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != "" && c.Now().Before(c.until) {
		return c.access, nil
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.tok.RefreshToken},
		"client_id": {c.tok.ClientID}, "client_secret": {c.tok.ClientSecret}}
	req, _ := http.NewRequestWithContext(ctx, "POST", c.TokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("google: the token: %w", err)
	}
	defer resp.Body.Close()
	var r struct {
		Access  string `json:"access_token"`
		Expires int    `json:"expires_in"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || r.Access == "" {
		return "", fmt.Errorf("google: the token: %s %s %s (%v)", resp.Status, r.Error, r.Desc, err)
	}
	c.access, c.until = r.Access, c.Now().Add(time.Duration(r.Expires-60)*time.Second)
	return c.access, nil
}

// call is one API request; out (if not nil) is the JSON answer.
func (c *Client) call(ctx context.Context, method, u string, body, out any) error {
	var b []byte
	h := map[string]string{}
	if body != nil {
		b, _ = json.Marshal(body)
		h["Content-Type"] = "application/json"
	}
	code, status, rb, err := c.send(ctx, method, u, b, h, 0)
	if err != nil {
		return err
	}
	if code >= 300 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		json.Unmarshal(rb, &e)
		return fmt.Errorf("google: %s %s: %s %s", method, strings.SplitN(u, "?", 2)[0], status, e.Error.Message)
	}
	if out != nil && len(rb) > 0 {
		return json.Unmarshal(rb, out)
	}
	return nil
}

// quotaWaits: the waits before a call refused for its quota project is sent again (QuotaWaits, else 2, 4, 8 s)
func (c *Client) quotaWaits() []time.Duration {
	if c.QuotaWaits != nil {
		return c.QuotaWaits
	}
	return []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}
}

// userProjectRefused: Google refused the call's x-goog-user-project (the person's project just made: its owner's
// serviceusage.services.use still propagating, for minutes; live, 2026-12-05)
func userProjectRefused(code int, b []byte) bool {
	return code == 403 && (bytes.Contains(b, []byte("serviceusage.services.use")) || bytes.Contains(b, []byte("USER_PROJECT_DENIED")))
}

// send is one request with her token and quota project (max: the answer's bytes read, 0: 8 MiB). Refused for its quota
// project, it is sent again after each of the waits, then without x-goog-user-project (the sign-in client's quota
// then), rather than failing.
func (c *Client) send(ctx context.Context, method, u string, body []byte, h map[string]string, max int64) (int, string, []byte, error) {
	if max == 0 {
		max = 8 << 20
	}
	one := func(userProject bool) (int, string, []byte, error) {
		tok, err := c.token(ctx)
		if err != nil {
			return 0, "", nil, err
		}
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, _ := http.NewRequestWithContext(ctx, method, u, rd)
		c.authorize(req, tok)
		if !userProject {
			req.Header.Del("x-goog-user-project")
		}
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return 0, "", nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, max))
		return resp.StatusCode, resp.Status, b, err
	}
	code, status, b, err := one(true)
	if err != nil || !userProjectRefused(code, b) {
		return code, status, b, err
	}
	for _, w := range c.quotaWaits() {
		select {
		case <-ctx.Done():
			return code, status, b, ctx.Err()
		case <-time.After(w):
		}
		if code, status, b, err = one(true); err != nil || !userProjectRefused(code, b) {
			return code, status, b, err
		}
	}
	if c.Logf != nil {
		c.Logf("google: %s %s: her quota project is not usable yet: sent without x-goog-user-project", method, strings.SplitN(u, "?", 2)[0])
	}
	return one(false)
}

// ---- agenda.Backend

// CreateEvent: an event in a calendar (start and end local "2006-01-02 15:04:05").
func (c *Client) CreateEvent(ctx context.Context, id, summary, start, end, note string) error {
	s, err := time.ParseInLocation("2006-01-02 15:04:05", start, time.Local)
	if err != nil {
		return err
	}
	e, err := time.ParseInLocation("2006-01-02 15:04:05", end, time.Local)
	if err != nil {
		return err
	}
	body := map[string]any{"summary": summary, "description": note,
		"start": map[string]string{"dateTime": s.Format(time.RFC3339)}, "end": map[string]string{"dateTime": e.Format(time.RFC3339)}}
	return c.call(ctx, "POST", c.CalendarURL+"/calendars/"+url.PathEscape(id)+"/events", body, nil)
}

// AddItem: a task on a task list (due "2006-01-02" or "").
func (c *Client) AddItem(ctx context.Context, id, summary, due, note string) error {
	list, err := c.listID(ctx, id)
	if err != nil {
		return err
	}
	body := map[string]any{"title": summary, "notes": note}
	if due != "" {
		body["due"] = due + "T00:00:00.000Z" // Tasks keeps the date only
	}
	return c.call(ctx, "POST", c.TasksURL+"/lists/"+url.PathEscape(list)+"/tasks", body, nil)
}

type task struct {
	ID, Title, Status, Due, Updated string
}

// Task is an open task as her screens show it: its title, when it was put on the list or last changed, its due day.
type Task struct {
	Title   string
	Updated time.Time
	Due     string // YYYY-MM-DD, or ""
}

// Tasks: a list's open tasks in the list's own order, with their times.
func (c *Client) Tasks(ctx context.Context, id string) ([]Task, error) {
	list, err := c.listID(ctx, id)
	if err != nil {
		return nil, err
	}
	ts, err := c.tasks(ctx, list)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, t := range ts {
		u, _ := time.Parse(time.RFC3339, t.Updated)
		d := t.Due
		if len(d) >= 10 {
			d = d[:10]
		}
		out = append(out, Task{Title: t.Title, Updated: u, Due: d})
	}
	return out, nil
}

func (c *Client) tasks(ctx context.Context, list string) ([]task, error) {
	var r struct{ Items []task }
	err := c.call(ctx, "GET", c.TasksURL+"/lists/"+url.PathEscape(list)+"/tasks?showCompleted=false&maxResults=100", nil, &r)
	return r.Items, err
}

// RemoveItem: a task off a list, by its own title on it.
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
			return c.call(ctx, "DELETE", c.TasksURL+"/lists/"+url.PathEscape(list)+"/tasks/"+url.PathEscape(t.ID), nil, nil)
		}
	}
	return fmt.Errorf("no %q on it", item)
}

// Items: a list's open tasks, their titles.
func (c *Client) Items(ctx context.Context, id string) ([]string, error) {
	list, err := c.listID(ctx, id)
	if err != nil {
		return nil, err
	}
	ts, err := c.tasks(ctx, list)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range ts {
		out = append(out, t.Title)
	}
	return out, nil
}

// TaskLists are the person's task lists (cached a minute).
func (c *Client) TaskLists(ctx context.Context) ([]List, error) {
	c.mu.Lock()
	if c.lists != nil && c.Now().Sub(c.listAt) < time.Minute {
		l := c.lists
		c.mu.Unlock()
		return l, nil
	}
	c.mu.Unlock()
	var r struct {
		Items []struct{ ID, Title string }
	}
	if err := c.call(ctx, "GET", c.TasksURL+"/users/@me/lists?maxResults=100", nil, &r); err != nil {
		return nil, err
	}
	var out []List
	for _, l := range r.Items {
		out = append(out, List{ID: l.ID, Title: l.Title})
	}
	c.mu.Lock()
	c.lists, c.listAt = out, c.Now()
	c.mu.Unlock()
	return out, nil
}

// listID: a list given by its id or its title ("@default": the person's first list).
func (c *Client) listID(ctx context.Context, id string) (string, error) {
	if id == "@default" {
		return id, nil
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

// ---- reading

// Events: a calendar's events from now on, within the window, in words ("Mon 10:00 Dentist").
func (c *Client) Events(ctx context.Context, id string, window time.Duration, n int) ([]string, error) {
	now := c.Now()
	q := url.Values{"timeMin": {now.Format(time.RFC3339)}, "timeMax": {now.Add(window).Format(time.RFC3339)},
		"singleEvents": {"true"}, "orderBy": {"startTime"}, "maxResults": {fmt.Sprint(n)}}
	var r struct {
		Items []struct {
			Summary  string
			Location string
			Start    struct{ DateTime, Date string }
		}
	}
	if err := c.call(ctx, "GET", c.CalendarURL+"/calendars/"+url.PathEscape(id)+"/events?"+q.Encode(), nil, &r); err != nil {
		return nil, err
	}
	var out []string
	for _, e := range r.Items {
		when := e.Start.Date
		if t, err := time.Parse(time.RFC3339, e.Start.DateTime); err == nil {
			when = t.Local().Format("Mon 15:04")
		} else if t, err := time.Parse("2006-01-02", e.Start.Date); err == nil {
			when = t.Format("Mon") + " (all day)"
		}
		s := when + " " + e.Summary
		if e.Location != "" {
			s += " (" + e.Location + ")"
		}
		out = append(out, s)
	}
	return out, nil
}

// AccessToken is a current access token for the person (refreshed from the token file's refresh token as it
// expires): what the Workspace MCP servers take as the bearer (package workspace).
func (c *Client) AccessToken(ctx context.Context) (string, error) { return c.token(ctx) }
