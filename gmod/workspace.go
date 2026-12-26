package gmod

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Google's MCP servers (package workspace's: the full toolsets; Gmail, Drive, Docs and Calendar speak the stateless
// form, where Google asks the person before a share or a trash).
const (
	CalendarURL = "https://calendarmcp.googleapis.com/mcp/v1"
	TasksURL    = "https://tasksmcp.googleapis.com/mcp/v1"
	GmailURL    = "https://gmailmcp.googleapis.com/mcp/v1"
	SearchURL   = "https://workspacemcp.googleapis.com/mcp/v1"
	DriveURL    = "https://drivemcp.googleapis.com/mcp/v1"
	DocsURL     = "https://docsmcp.googleapis.com/mcp/v1"
)

// ErrWithheld: Gmail's MCP found mail but gave none of it.
var ErrWithheld = errors.New("mail withheld")

// call: one of Google's tools through her MCP client, with the person's token; its result. Her calls count on the
// person's own project when Nina knows one (x-goog-user-project: her setup's tasks project, where it turned on each
// chosen service's MCP API); a project that refuses to carry them yet (just made: its owner's serviceusage permission
// still propagating, or its Service Usage API not on) gets the call again without it, said in her log, as the process
// client did (google/apikey.go). With none known, they count on the sign-in client's project, as before.
func (g *G) call(server, tool string, args []byte) (doc, error) {
	tok, err := g.token()
	if err != nil {
		return doc{}, err
	}
	if len(args) == 0 {
		args = []byte("{}")
	}
	project := g.project()
	n, err := g.H.MCP(g.mcpReq(server, tool, tok, project, args), ansBuf[:])
	if err != nil && project != "" && userProjectRefused(err) {
		g.H.Log("google " + tool + ": project " + project + " cannot carry the call's quota yet (" + reasonOf(err) +
			"): sent again without x-goog-user-project")
		n, err = g.H.MCP(g.mcpReq(server, tool, tok, "", args), ansBuf[:])
	}
	if err != nil {
		return doc{}, errors.New("google " + tool + ": " + err.Error())
	}
	return doc{g.H, append([]byte(nil), ansBuf[:n]...)}, nil
}

// mcpReq: one call's request for her MCP client (project "": none named).
func (g *G) mcpReq(server, tool, tok, project string, args []byte) []byte {
	req := []byte(server + " " + tool + "\nAuthorization: Bearer " + tok)
	if project != "" {
		req = append(req, "\nx-goog-user-project: "+project...)
	}
	if server == g.GmailURL || server == g.DriveURL || server == g.DocsURL || server == g.CalendarURL {
		// the stateless form: the server may ask the person to confirm a call (a share, a trash), and Nina asks them
		req = append(req, "\nMcp-Form: stateless"...)
	}
	return append(append(req, '\n', '\n'), args...)
}

// userProjectRefused: Google refused the call's x-goog-user-project, not the call (google/projects.go
// UserProjectRefused, on her MCP client's words: the status and the start of Google's answer).
func userProjectRefused(err error) bool {
	m := err.Error()
	return strings.Contains(m, "403") && (strings.Contains(m, "serviceusage") || strings.Contains(m, "USER_PROJECT_DENIED"))
}

// quotaRefused: a REST answer refusing the call's x-goog-user-project, not the call (403 serviceusage /
// USER_PROJECT_DENIED: google/projects.go UserProjectRefused).
func quotaRefused(status int, b []byte) bool {
	s := string(b)
	return status == 403 && (strings.Contains(s, "serviceusage") || strings.Contains(s, "USER_PROJECT_DENIED"))
}

// reasonOf: the refusal's reason in her log (Google's reason word when it is there).
func reasonOf(err error) string {
	m := err.Error()
	for _, r := range []string{"USER_PROJECT_DENIED", "SERVICE_DISABLED", "PERMISSION_DENIED"} {
		if strings.Contains(m, r) {
			return r
		}
	}
	if strings.Contains(m, "serviceusage") {
		return "serviceusage"
	}
	return "403"
}

// ---- Calendar

const local = "2006-01-02T15:04:05" // Google's rule: local time, no offset, no Z

// Events: a calendar's events from now on, within the window, in words ("Mon 10:00 Dentist").
func (g *G) Events(id string, window time.Duration, n int) ([]string, error) {
	words, _, err := g.events(id, "", window, n)
	return words, err
}

// Dated: an event with its date, for a screen that draws a calendar (her host's own Calendar panel): start and end as
// Google gives them, an event with a time in RFC 3339 in her zone ("2026-12-07T10:00:00+02:00"), an all-day one as
// its dates ("2026-12-08", the end the day after its last, Google's rule), all_day then true. Its JSON is built here
// (no encoding/json in the module).
type Dated struct {
	Start, End, Summary, Location string
	AllDay                        bool
}

func (d Dated) json() string {
	b := q([]byte(`{"start":`), d.Start)
	b = q(append(b, `,"end":`...), d.End)
	b = append(b, `,"all_day":`...)
	if d.AllDay {
		b = append(b, "true"...)
	} else {
		b = append(b, "false"...)
	}
	b = q(append(b, `,"summary":`...), d.Summary)
	b = q(append(b, `,"location":`...), d.Location)
	return string(append(b, '}'))
}

// events: a calendar's events from now on (one going on included, as Google lists it), in words and dated; from (a
// date, YYYY-MM-DD, her zone): from that day's start instead (a week of her Calendar panel, a past one too).
func (g *G) events(id, from string, window time.Duration, n int) ([]string, []Dated, error) {
	now, zone := g.clock()
	if from != "" {
		d, err := time.ParseInLocation("2006-01-02", from, now.Location())
		if err != nil {
			return nil, nil, errors.New(strconv.Quote(from) + ": from is a date, YYYY-MM-DD")
		}
		now = d
	}
	cal := ""
	if id != "" && id != "primary" {
		cal = id
	}
	r, err := g.call(g.CalendarURL, "list_events", obj("startTime", now.Format(local), "endTime", now.Add(window).Format(local),
		"orderBy", "startTime", "pageSize=", strconv.Itoa(n), "timeZone", zone, "calendarId", cal))
	if err != nil {
		return nil, nil, err
	}
	var out []string
	var dated []Dated
	for k := 0; k < r.n("events") && k < n; k++ {
		e := i("events", k)
		at := r.s(e + ".start.date")
		d := Dated{Summary: r.s(e + ".summary"), Location: r.s(e + ".location")}
		if t, err := time.Parse(time.RFC3339, r.s(e+".start.dateTime")); err == nil {
			at = t.In(now.Location()).Format("Mon 15:04")
			d.Start = t.In(now.Location()).Format(time.RFC3339)
			if t, err := time.Parse(time.RFC3339, r.s(e+".end.dateTime")); err == nil {
				d.End = t.In(now.Location()).Format(time.RFC3339)
			}
		} else if t, err := time.Parse("2006-01-02", at); err == nil {
			at = t.Format("Mon") + " (all day)"
			d.Start, d.AllDay = r.s(e+".start.date"), true
			if d.End = r.s(e + ".end.date"); d.End == "" {
				d.End = t.AddDate(0, 0, 1).Format("2006-01-02")
			}
		}
		s := at + " " + r.s(e+".summary")
		if l := r.s(e + ".location"); l != "" {
			s += " (" + l + ")"
		}
		out = append(out, s)
		if d.Start != "" {
			dated = append(dated, d)
		}
	}
	return out, dated, nil
}

// CreateEvent: an event in a calendar (start and end local "2006-01-02 15:04:05").
func (g *G) CreateEvent(id, summary, start, end, note string) error {
	const in = "2006-01-02 15:04:05"
	s, err := time.Parse(in, start)
	if err != nil {
		return errors.New(strconv.Quote(start) + ": YYYY-MM-DD HH:MM:SS")
	}
	e, err := time.Parse(in, end)
	if err != nil {
		return errors.New(strconv.Quote(end) + ": YYYY-MM-DD HH:MM:SS")
	}
	_, zone := g.clock()
	cal := ""
	if id != "" && id != "primary" {
		cal = id
	}
	_, err = g.call(g.CalendarURL, "create_event", obj("summary", summary, "startTime", s.Format(local), "endTime", e.Format(local),
		"notificationLevel", "NONE", "timeZone", zone, "description", note, "calendarId", cal))
	return err
}

// Calendars: the person's calendars, "title (id)" (the ids google_calendar_events takes).
func (g *G) Calendars() ([]string, error) {
	r, err := g.call(g.CalendarURL, "list_calendars", obj("pageSize=", "250"))
	if err != nil {
		return nil, err
	}
	var out []string
	for k := 0; k < r.n("calendars"); k++ {
		c := i("calendars", k)
		out = append(out, r.s(c+".summary")+" ("+r.s(c+".id")+")")
	}
	return out, nil
}

// through: where "days ahead" ends: the end of the day that is days after now's, so the rest of today and each of
// those days whole. Days times 24 hours ended in the middle of the last one: asked at nine for one day ahead,
// tomorrow's ten o'clock was not in it, and a task answered "nothing tomorrow".
func through(now time.Time, days int) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day()+days+1, 0, 0, 0, 0, now.Location())
}

// FreeTime: the person's free slots of at least minutes within days from now, by Google's suggest_time on her own
// calendar ("primary"; no one else's), in words ("Tue 10:00-12:30"). from, to: hours "HH:MM" ("" any).
func (g *G) FreeTime(days, minutes, n int, from, to string, weekdays bool) ([]string, error) {
	now, zone := g.clock()
	only := "" // weekends too
	if weekdays {
		only = "true"
	}
	pref := obj("startHour", from, "endHour", to, "excludeWeekends=", only, "pageSize=", strconv.Itoa(n))
	r, err := g.call(g.CalendarURL, "suggest_time", obj("attendeeEmails=", strs([]string{"primary"}),
		"startTime", now.Format(local), "endTime", through(now, days).Format(local),
		"timeZone", zone, "durationMinutes=", strconv.Itoa(minutes), "preferences=", string(pref)))
	if err != nil {
		return nil, err
	}
	at := func(p string) (time.Time, bool) {
		v := r.s(p + ".dateTime")
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.In(now.Location()), true
		}
		t, err := time.ParseInLocation(local, v, now.Location())
		return t, err == nil
	}
	var out []string
	for k := 0; k < r.n("timeSlots") && k < n; k++ {
		s := i("timeSlots", k)
		st, ok1 := at(s + ".start")
		en, ok2 := at(s + ".end")
		if !ok1 || !ok2 {
			continue
		}
		w := st.Format("Mon 15:04") + "-" + en.Format("15:04")
		if en.YearDay() != st.YearDay() {
			w = st.Format("Mon 15:04") + "-" + en.Format("Mon 15:04")
		}
		out = append(out, w)
	}
	return out, nil
}

// ---- Tasks

// List is a task list.
type List struct{ ID, Title string }

// Task is an open task: its title and due day (its deadline, else the day it is scheduled for).
type Task struct{ ID, Title, Due string }

// TaskLists are the person's task lists (kept a minute).
func (g *G) TaskLists() ([]List, error) {
	if g.lists != nil && time.Since(g.listAt) < time.Minute {
		return g.lists, nil
	}
	r, err := g.call(g.TasksURL, "list_task_lists", nil)
	if err != nil {
		return nil, err
	}
	out := []List{}
	for k := 0; k < r.n("taskLists"); k++ {
		out = append(out, List{r.s(i("taskLists", k) + ".id"), r.s(i("taskLists", k) + ".title")})
	}
	g.lists, g.listAt = out, time.Now()
	return out, nil
}

// listID: a list by its id or title; "@default" or "" the person's default list (Google's "~default").
func (g *G) listID(id string) (string, error) {
	if id == "" || id == "@default" || id == "~default" {
		return "~default", nil
	}
	ls, err := g.TaskLists()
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
	return "", errors.New("no task list " + strconv.Quote(id))
}

// Tasks: a list's open tasks.
func (g *G) Tasks(id string) ([]Task, error) {
	list, err := g.listID(id)
	if err != nil {
		return nil, err
	}
	r, err := g.call(g.TasksURL, "list_tasks", obj("filter=", string(obj("taskListId", list, "state", "UNCOMPLETED")), "pageSize=", "100"))
	if err != nil {
		return nil, err
	}
	var out []Task
	for k := 0; k < r.n("tasks"); k++ {
		t := i("tasks", k)
		d := r.s(t + ".deadlineDate")
		if d == "" {
			d = r.s(t + ".scheduledDate")
		}
		out = append(out, Task{r.s(t + ".id"), r.s(t + ".title"), d})
	}
	return out, nil
}

// AddItem: a task on a list (due "2006-01-02" or "": its deadline).
func (g *G) AddItem(id, summary, due, note string) error {
	list, err := g.listID(id)
	if err != nil {
		return err
	}
	zone := ""
	if due != "" {
		_, zone = g.clock()
	}
	_, err = g.call(g.TasksURL, "create_task", obj("title", summary, "taskListId", list, "description", note, "deadlineDate", due, "timeZone", zone))
	return err
}

// RemoveItem: a task off a list, by its own title on it: marked done (complete_task: Google's delete asks the person
// to confirm; a task done leaves the open list the same and can be brought back).
func (g *G) RemoveItem(id, item string) error {
	ts, err := g.Tasks(id)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Title == item {
			_, err := g.call(g.TasksURL, "complete_task", obj("taskId", t.ID))
			return err
		}
	}
	return errors.New("no " + strconv.Quote(item) + " on it")
}

// ---- Gmail: her reading of the person's mail and her drafts. No sending: the person sends a draft.

// Mail is one message as she reads it.
type Mail struct {
	ID, ThreadID, From, To, Subject, Date, Snippet, Body string
	Unread                                               bool
}

func mailAt(r doc, m string) Mail {
	from := r.s(m + ".sender")
	for k := 0; k < r.n(m+".addressDisplayNames"); k++ {
		a := i(m+".addressDisplayNames", k)
		if dn := r.s(a + ".displayName"); dn != "" && strings.Contains(from, r.s(a+".address")) {
			from = dn
		}
	}
	unread := false
	for k := 0; k < r.n(m+".labelIds"); k++ {
		unread = unread || r.s(i(m+".labelIds", k)) == "UNREAD"
	}
	var to []string
	for k := 0; k < r.n(m+".toRecipients"); k++ {
		to = append(to, r.s(i(m+".toRecipients", k)))
	}
	return Mail{ID: r.s(m + ".id"), ThreadID: r.s(m + ".threadId"), From: from, To: strings.Join(to, ", "), Subject: r.s(m + ".subject"),
		Date: r.s(m + ".date"), Snippet: r.s(m + ".snippet"), Body: r.s(m + ".plaintextBody"), Unread: unread}
}

// SearchMail: the threads a Gmail query finds, each its latest message; and Gmail's estimate of how many match.
func (g *G) SearchMail(query string, n int) ([]Mail, int, error) {
	r, err := g.call(g.GmailURL, "search_threads", obj("pageSize=", strconv.Itoa(max(1, min(n, 50))), "query", query))
	if err != nil {
		return nil, 0, err
	}
	var out []Mail
	for k := 0; k < r.n("threads"); k++ {
		t := i("threads", k)
		ms := r.n(t + ".messages")
		if ms == 0 {
			continue
		}
		m := mailAt(r, i(t+".messages", ms-1))
		if m.ThreadID == "" {
			m.ThreadID = r.s(t + ".id")
		}
		out = append(out, m)
	}
	est, _ := strconv.Atoi(r.s("resultCountEstimate"))
	if len(out) == 0 { // withheld is not "no mail"
		held, why := 0, []string{}
		for k := 0; k < r.n("omittedContent.omittedReasonCounts"); k++ {
			o := i("omittedContent.omittedReasonCounts", k)
			c, _ := strconv.Atoi(r.s(o + ".omittedCount"))
			held += c
			why = append(why, r.s(o+".reason"))
		}
		if held > 0 {
			return nil, est, errors.New(ErrWithheld.Error() + ": Gmail withheld the " + strconv.Itoa(held) + " threads it found (about " +
				strconv.Itoa(est) + " match; " + strings.Join(why, ", ") + "): it shows a mailbox's content only to an app that asks the person " +
				"to confirm each read, and Nina cannot ask yet")
		}
	}
	return out, max(est, len(out)), nil
}

// Thread: a thread's messages in order, as plain text.
func (g *G) Thread(id string) ([]Mail, error) {
	r, err := g.call(g.GmailURL, "get_thread", obj("threadId", id, "messageFormat", "PLAIN_TEXT"))
	if err != nil {
		return nil, err
	}
	var out []Mail
	for k := 0; k < r.n("messages"); k++ {
		out = append(out, mailAt(r, i("messages", k)))
	}
	return out, nil
}

// Draft: a draft in the person's Gmail (a reply when replyTo is a message's id); its id.
func (g *G) Draft(to []string, subject, body, replyTo string) (string, error) {
	t := ""
	if len(to) > 0 {
		t = strs(to)
	}
	r, err := g.call(g.GmailURL, "create_draft", obj("body", body, "to=", t, "subject", subject, "replyToMessageId", replyTo))
	if err != nil {
		return "", err
	}
	return r.s("id"), nil
}

// ---- Workspace search: one search across the person's Gmail, Drive, Calendar and Chat.

// Found is one result of a Workspace search.
type Found struct{ Kind, Title, Who, When, Snippet, URL, ID string }

// Search: what Workspace search finds for the words, as Google ranks it.
func (g *G) Search(query string) ([]Found, error) {
	r, err := g.call(g.SearchURL, "search_corpus", obj("query", query))
	if err != nil {
		return nil, err
	}
	var out []Found
	for k := 0; k < r.n("items"); k++ {
		it := i("items", k)
		switch {
		case r.n(it+".gmailResult.thread.messages") > 0:
			m := i(it+".gmailResult.thread.messages", r.n(it+".gmailResult.thread.messages")-1)
			out = append(out, Found{Kind: "mail", Title: r.s(m + ".subject"), Who: r.s(m + ".sender"), Snippet: r.s(m + ".snippet"),
				URL: r.s(m + ".viewUrl"), ID: r.s(it + ".gmailResult.thread.threadId")})
		case r.has(it + ".driveResult"):
			d := it + ".driveResult"
			out = append(out, Found{Kind: "file", Title: r.s(d + ".title"), Snippet: r.s(d + ".contentSnippet"), URL: r.s(d + ".viewUrl"), ID: r.s(d + ".itemId")})
		case r.has(it + ".calendarResult"):
			e := it + ".calendarResult"
			s := strings.TrimSpace(r.s(e+".location") + " " + r.s(e+".description"))
			when := r.s(e + ".start.dateTime")
			if when == "" {
				when = r.s(e + ".start.date")
			}
			out = append(out, Found{Kind: "event", Title: r.s(e + ".title"), When: when, Snippet: s, URL: r.s(e + ".viewUrl"), ID: r.s(e + ".eventId")})
		case r.n(it+".chatResult.messages") > 0:
			m := i(it+".chatResult.messages", r.n(it+".chatResult.messages")-1)
			who := r.s(m + ".sender.displayName")
			if who == "" {
				who = r.s(m + ".sender.email")
			}
			out = append(out, Found{Kind: "chat", Who: who, When: r.s(m + ".createTime"), Snippet: r.s(m + ".plaintextBody"), URL: r.s(m + ".viewUrl")})
		}
	}
	return out, nil
}

// ---- Drive: the person's documents, found and read (drive.readonly); her deeds on them below

// Doc is a file found in the person's Drive.
type Doc struct{ ID, Title, Modified, Snippet, URL string }

// quoted: a value inside Drive's query language, its quote and backslash escaped.
func quoted(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// FindDocs: the person's files whose title or text has the words, not in the trash, the most recently changed first.
func (g *G) FindDocs(words string, n int) ([]Doc, error) {
	w := quoted(words)
	r, err := g.call(g.DriveURL, "search_files", obj("query", "(title contains "+w+" or fullText contains "+w+") and trashed = false",
		"pageSize=", strconv.Itoa(max(1, min(n, 20))), "snippetVerbosity", "BRIEF", "orderBy", "modifiedTime desc"))
	if err != nil {
		return nil, err
	}
	var out []Doc
	for k := 0; k < r.n("files") && k < n; k++ {
		f := i("files", k)
		d := Doc{ID: r.s(f + ".id"), Title: r.s(f + ".title"), Snippet: r.s(f + ".contentSnippet"), URL: r.s(f + ".viewUrl")}
		if t, err := time.Parse(time.RFC3339, r.s(f+".modifiedTime")); err == nil {
			d.Modified = t.Format("2006-01-02")
		}
		out = append(out, d)
	}
	return out, nil
}

// ReadDoc: a file's title and text (as Drive gives it in text); "" text when Drive has none for that kind of file.
func (g *G) ReadDoc(id string) (title, text, url string, err error) {
	r, err := g.call(g.DriveURL, "read_file_content", obj("fileId", id))
	if err != nil {
		return "", "", "", err
	}
	return r.s("title"), r.s("fileContent"), r.s("viewUrl"), nil
}

// ---- Her deeds on the person's desk (the maintainer, 2026-12-10: "Calendar and document actions: go. Revising a
// record: go"; scopes documents + drive.file): an event's people invited; a new document; a Google Doc's text revised
// (any Doc: documents); a file trashed or shared only when she made it or the person opened it with her (drive.file:
// Google refuses the rest, and its refusal is said).

// Mark is on every event she puts in a calendar (its description; nina-live agenda.Mark, the same words): it is
// how one of hers is told from the person's own, in a calendar that holds both.
const Mark = "(set by Nina)"

// Event is one of a calendar's events as she finds it to change it. Mine: she put it there (it carries her Mark);
// Guests: people are invited to it (the person themselves and rooms aside); Series: the repeating event it is an
// occurrence of (Google's recurringEventId), "" when it does not repeat.
type Event struct {
	ID, Summary, At, Series string
	Mine, Guests            bool
}

// eventPages: at most this many pages of a calendar's events are read when one is looked for (250 each).
const eventPages = 8

// FindEvents: a calendar's events from now within days whose title has the words (case aside), the first n; every
// page Google gives (nextPageToken), so a busy calendar does not hide one.
func (g *G) FindEvents(id, words string, days, n int) ([]Event, error) {
	now, zone := g.clock()
	cal := ""
	if id != "" && id != "primary" {
		cal = id
	}
	w := strings.ToLower(strings.TrimSpace(words))
	var out []Event
	token := ""
	for page := 0; page < eventPages && len(out) < n; page++ {
		r, err := g.call(g.CalendarURL, "list_events", obj("startTime", now.Format(local), "endTime", now.Add(time.Duration(days)*24*time.Hour).Format(local),
			"orderBy", "startTime", "pageSize=", "250", "timeZone", zone, "calendarId", cal, "pageToken", token))
		if err != nil {
			return nil, err
		}
		for k := 0; k < r.n("events") && len(out) < n; k++ {
			e := i("events", k)
			s := r.s(e + ".summary")
			if !strings.Contains(strings.ToLower(s), w) {
				continue
			}
			at := r.s(e + ".start.date")
			if t, err := time.Parse(time.RFC3339, r.s(e+".start.dateTime")); err == nil {
				at = t.In(now.Location()).Format("2006-01-02 15:04")
			}
			out = append(out, Event{ID: r.s(e + ".id"), Summary: s, At: at, Series: r.s(e + ".recurringEventId"),
				Mine: strings.Contains(r.s(e+".description"), Mark), Guests: guests(r, e)})
		}
		if token = r.s("nextPageToken"); token == "" {
			break
		}
	}
	return out, nil
}

// guests: whether people are invited to the event at e: an attendee who is neither the calendar's own person (self:
// Google often lists the owner among them) nor a room or resource.
func guests(r doc, e string) bool {
	for k := 0; k < r.n(e+".attendees"); k++ {
		a := i(e+".attendees", k)
		if r.s(a+".self") != "true" && r.s(a+".resource") != "true" {
			return true
		}
	}
	return false
}

// AccessRole: her role on a calendar as list_calendars gives it (owner, writer, reader, freeBusyReader); "" when it is
// not among hers.
func (g *G) AccessRole(cal string) (string, error) {
	r, err := g.call(g.CalendarURL, "list_calendars", obj("pageSize=", "250"))
	if err != nil {
		return "", err
	}
	for k := 0; k < r.n("calendars"); k++ {
		c := i("calendars", k)
		if r.s(c+".id") == cal {
			return or(r.s(c+".accessRole"), r.s(c+".access_role")), nil
		}
	}
	return "", nil
}

// Invite: people added to an event by their addresses, Google sending each its invitation (notificationLevel ALL:
// an invitation is that mail).
func (g *G) Invite(cal, event string, emails []string) error {
	if cal == "primary" {
		cal = ""
	}
	var as []string
	for _, e := range emails {
		as = append(as, string(obj("email", e)))
	}
	_, err := g.call(g.CalendarURL, "update_event", obj("eventId", event, "calendarId", cal,
		"addedAttendees=", "["+strings.Join(as, ",")+"]", "notificationLevel", "ALL"))
	return err
}

// RemoveEvent: an event off a calendar (Google's delete_event), no one mailed about it (notificationLevel NONE: its
// default is ALL). Which event may go is the caller's to decide: the tool takes only one of hers. Done only when
// Google says so: its answer is the event, cancelled (the receipt); or 410, deleted already, which is the outcome
// wanted. A 404 is said as what it is: the event gone, or a calendar out of her reach.
func (g *G) RemoveEvent(cal, event string) error {
	if cal == "primary" {
		cal = ""
	}
	r, err := g.call(g.CalendarURL, "delete_event", obj("eventId", event, "calendarId", cal, "notificationLevel", "NONE"))
	if err != nil {
		m := strings.ToLower(err.Error())
		switch {
		case strings.Contains(m, "410") || strings.Contains(m, "has been deleted") || strings.Contains(m, "already deleted"):
			return nil
		case strings.Contains(m, "404") || strings.Contains(m, "not found"):
			return errors.New("Google found no such event: it is gone already, or the calendar is out of her reach")
		}
		return err
	}
	if s := r.s("status"); s != "cancelled" {
		return errors.New("Google did not say the event was cancelled (its status: " + strconv.Quote(s) + ")")
	}
	return nil
}

// WriteDoc: a new Google Doc in the person's Drive with the title and text (plain text, made a Doc by Drive); its id
// and link.
func (g *G) WriteDoc(title, text string) (id, url string, err error) {
	r, err := g.call(g.DriveURL, "create_file", obj("title", title, "textContent", text, "contentMimeType", "text/plain"))
	if err != nil {
		return "", "", err
	}
	if r.s("id") == "" {
		return "", "", errors.New("Drive made no file")
	}
	return r.s("id"), r.s("viewUrl"), nil
}

// docReplies: a failure Docs gave in its replies (they carry its errors), and how many places each replace changed.
func docReplies(r doc) (changed []int, err error) {
	for k := 0; k < r.n("replies"); k++ {
		p := i("replies", k)
		if m := r.s(p + ".error"); m != "" {
			return nil, errors.New("Docs: " + m)
		}
		if r.has(p + ".replaceAllText") {
			c, _ := strconv.Atoi(r.s(p + ".replaceAllText.occurrencesChanged"))
			changed = append(changed, c)
		}
	}
	return changed, nil
}

// ReviseDoc: a Google Doc's text revised: every old (its case kept) replaced by new, and/or more added at its end.
// How many places changed; an old not in it is said, and then nothing is changed (one batch: all or none).
func (g *G) ReviseDoc(id, old, with, more string) (int, error) {
	var reqs []string
	if old != "" {
		reqs = append(reqs, string(obj("replaceAllText=", string(obj("replaceText", with,
			"containsText=", string(obj("text", old, "matchCase=", "true")))))))
	}
	if more != "" {
		reqs = append(reqs, string(obj("insertText=", string(obj("text", "\n"+more, "endOfSegmentLocation=", "{}")))))
	}
	if old != "" { // a replace that would match nothing is found first: nothing written then
		_, text, _, err := g.ReadDoc(id)
		if err != nil {
			return 0, err
		}
		if !strings.Contains(text, old) {
			return 0, errors.New("no " + strconv.Quote(old) + " in it: nothing changed")
		}
	}
	r, err := g.call(g.DocsURL, "update_doc", obj("documentId", id, "requests=", "["+strings.Join(reqs, ",")+"]"))
	if err != nil {
		return 0, err
	}
	changed, err := docReplies(r)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range changed {
		n += c
	}
	return n, nil
}

// TrashDoc: a file into the person's Drive trash (Drive keeps it there 30 days: the person can bring it back).
func (g *G) TrashDoc(id string) error {
	_, err := g.call(g.DriveURL, "trash_file", obj("fileId", id))
	return err
}

// ShareDoc: a file shared with one person or a group by their address, as a reader or commenter (never with anyone
// who has the link; never as a writer: leave to change a document is the account's own manager's to give).
func (g *G) ShareDoc(id, email, role string) error {
	_, err := g.call(g.DriveURL, "share_file", obj("fileId", id, "emailAddress", email, "role", role))
	return err
}
