package gmod

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fake is Nina as the module sees her: HTTP for real (to test servers), JSON by path, her MCP client answered by a
// table of tools, its data folder a map, her clock fixed.
type fake struct {
	t     *testing.T
	files map[string]string
	tools map[string]func(args map[string]any) (any, error) // "server tool" → its structured result
	calls []string                                          // "tool args-JSON auth stateless"
	told  []string
	logs  []string
	env   map[string]string
	now   time.Time
	// Nina's sign-in: the access token she gives ("" none held), what it was asked (specs), the files it read (read);
	// renewTo: her next token when asked to renew
	access, renewTo string
	specs, read     []string
	// project: the person's project Nina gives (`google project`; "" none); userProject: each MCP call's
	// x-goog-user-project ("" none); oldHost: a Nina whose token facility knows no `project`
	project     string
	userProject []string
	oldHost     bool
}

func (f *fake) Token(spec string, out []byte) (int, error) {
	f.specs = append(f.specs, spec)
	if spec == "google project" {
		if f.oldHost {
			return 0, errors.New("token: NAME, or NAME renew")
		}
		return copy(out, f.project), nil
	}
	if f.access == "" {
		return 0, errors.New("token: not signed in to Google")
	}
	if spec == "google renew" && f.renewTo != "" {
		f.access = f.renewTo
	}
	return copy(out, f.access), nil
}

func (f *fake) HTTP(req, out []byte) (int, int, error) {
	head, body, _ := bytes.Cut(req, []byte("\n\n"))
	lines := strings.Split(string(head), "\n")
	method, u, _ := strings.Cut(lines[0], " ")
	r, _ := http.NewRequest(method, u, bytes.NewReader(body))
	for _, l := range lines[1:] {
		k, v, _ := strings.Cut(l, ": ")
		r.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, copy(out, b), nil
}

func (f *fake) JSON(doc []byte, path string, out []byte) (int, error) {
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		return 0, err
	}
	count := strings.HasSuffix(path, "#")
	path = strings.TrimSuffix(strings.TrimSuffix(path, "#"), ".")
	if path != "" {
		for _, seg := range strings.Split(path, ".") {
			switch x := v.(type) {
			case map[string]any:
				var ok bool
				if v, ok = x[seg]; !ok {
					return 0, errors.New("missing")
				}
			case []any:
				k, err := strconv.Atoi(seg)
				if err != nil || k >= len(x) {
					return 0, errors.New("missing")
				}
				v = x[k]
			default:
				return 0, errors.New("missing")
			}
		}
	}
	if count {
		switch x := v.(type) {
		case map[string]any:
			return copy(out, strconv.Itoa(len(x))), nil
		case []any:
			return copy(out, strconv.Itoa(len(x))), nil
		}
		return 0, errors.New("not an array")
	}
	if s, ok := v.(string); ok {
		return copy(out, s), nil
	}
	b, _ := json.Marshal(v)
	return copy(out, b), nil
}

func (f *fake) MCP(req, out []byte) (int, error) {
	head, args, _ := bytes.Cut(req, []byte("\n\n"))
	lines := strings.Split(string(head), "\n")
	server, tool, _ := strings.Cut(lines[0], " ")
	auth, stateless, project := "", false, ""
	for _, l := range lines[1:] {
		if strings.HasPrefix(l, "Authorization: ") {
			auth = strings.TrimPrefix(l, "Authorization: ")
		}
		if strings.HasPrefix(l, "x-goog-user-project: ") {
			project = strings.TrimPrefix(l, "x-goog-user-project: ")
		}
		stateless = stateless || l == "Mcp-Form: stateless"
	}
	var a map[string]any
	if err := json.Unmarshal(args, &a); err != nil {
		f.t.Errorf("%s: its arguments are not JSON: %s", tool, args)
	}
	f.calls = append(f.calls, tool+" "+string(args)+" "+auth+" "+strconv.FormatBool(stateless))
	f.userProject = append(f.userProject, project)
	h := f.tools[server+" "+tool]
	if h == nil {
		return 0, errors.New("no tool " + tool + " at " + server)
	}
	if a == nil {
		a = map[string]any{}
	}
	a["_userProject"] = project
	v, err := h(a)
	if err != nil {
		return 0, err
	}
	b, _ := json.Marshal(v)
	return copy(out, b), nil
}

func (f *fake) DataGet(name string, out []byte) (int, error) {
	f.read = append(f.read, name)
	return copy(out, f.files[name]), nil
}

func (f *fake) Relay(from, to, out []byte) (int, int, error) {
	st, n, err := f.HTTP(from, out)
	if err != nil || st >= 300 {
		return 0, 0, errors.New("from: " + strconv.Itoa(st))
	}
	body := append([]byte(nil), out[:n]...)
	return f.HTTP(append(to, body...), out)
}

func (f *fake) Clock(out []byte) (int, error) {
	return copy(out, f.now.Format(time.RFC3339)+" Europe/Bucharest"), nil
}
func (f *fake) Tell(action string, arg []byte) error {
	f.told = append(f.told, action+" "+string(arg))
	return nil
}
func (f *fake) Log(line string)       { f.logs = append(f.logs, line) }
func (f *fake) Env(key string) string { return f.env[key] }

// google: a fake of Google's token endpoint, YouTube and Photos (REST), and what each saw.
func google(t *testing.T) (*httptest.Server, *[]string) {
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		line := r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery + " " + r.Header.Get("Authorization") + " " + string(b)
		if p := r.Header.Get("x-goog-user-project"); p != "" {
			line += " project=" + p
		}
		seen = append(seen, line)
		if r.Header.Get("x-goog-user-project") == "p-new" { // a project just made: it cannot carry the quota yet
			http.Error(w, `{"error":{"code":403,"message":"Caller does not have required permission to use project p-new. Grant the caller the roles/serviceusage.serviceUsageConsumer role","status":"PERMISSION_DENIED"}}`, 403)
			return
		}
		if r.Header.Get("Authorization") == "Bearer stale" { // a token Google no longer takes
			http.Error(w, `{"error":{"message":"Request had invalid authentication credentials."}}`, 401)
			return
		}
		switch r.URL.Path {
		case "/people/people/me/connections": // the person's contacts (invented; Ana and Pat starred, in both of the shapes Google gives a membership)
			if !strings.Contains(r.URL.Query().Get("personFields"), "memberships") {
				w.Write([]byte(`{"connections":[{"names":[{"displayName":"Ana Example"}],"emailAddresses":[{"value":"ana@example.org"}]},
				{"names":[{"displayName":"Bo Example"}],"emailAddresses":[{"value":"Bo@Example.org"}]},
				{"names":[{"displayName":"The Team"}],"emailAddresses":[{"value":"team@example.org"}]},
				{"names":[{"displayName":"Pat Rivers"}],"emailAddresses":[{"value":"pat.rivers@gmail.com"}]}],"nextPageToken":"p2"}`))
				return
			}
			w.Write([]byte(`{"connections":[{"names":[{"displayName":"Ana Example"}],"emailAddresses":[{"value":"ana@example.org"}],
					"memberships":[{"contactGroupMembership":{"contactGroupResourceName":"contactGroups/myContacts"}},{"contactGroupMembership":{"contactGroupResourceName":"contactGroups/starred"}}]},
				{"names":[{"displayName":"Bo Example"}],"emailAddresses":[{"value":"Bo@Example.org"}],"memberships":[{"contactGroupMembership":{"contactGroupId":"myContacts"}}]},
				{"names":[{"displayName":"The Team"}],"emailAddresses":[{"value":"team@example.org"}]},
				{"names":[{"displayName":"Pat Rivers"}],"emailAddresses":[{"value":"pat.rivers@gmail.com"}],"memberships":[{"contactGroupMembership":{"contactGroupId":"starred"}}]}],"nextPageToken":"p2"}`))
		case "/people/otherContacts": // people they mailed (invented, of the shapes speech recognition misheard)
			w.Write([]byte(`{"otherContacts":[{"names":[{"displayName":"Erin Cooper"}],"emailAddresses":[{"value":"erin.cooper@example.net"}]},
				{"emailAddresses":[{"value":"kit.ora77b@example.net"}]}]}`))
		case "/calapi/users/me/calendarList/primary":
			w.Write([]byte(`{"id":"nina.office@example.org","timeZone":"Europe/Bucharest","primary":true}`))
		case "/yt/search":
			if r.URL.Query().Get("type") == "playlist" {
				w.Write([]byte(`{"items":[{"id":{"playlistId":"PLx"},"snippet":{"title":"Rain sounds"}}]}`))
				return
			}
			w.Write([]byte(`{"items":[{"id":{"videoId":"v1"},"snippet":{"title":"Cats \"live\"","channelTitle":"Ch"}},{"id":{"channelId":"c"}}]}`))
		case "/picker/sessions":
			w.Write([]byte(`{"id":"ps1","pickerUri":"https://photos.google.com/picker/ps1","mediaItemsSet":false,"expireTime":"2026-12-05T17:00:00Z"}`))
		case "/picker/sessions/ps1":
			if r.Method == "DELETE" {
				w.Write([]byte(`{}`))
				return
			}
			w.Write([]byte(`{"id":"ps1","pickerUri":"https://photos.google.com/picker/ps1","mediaItemsSet":true,"expireTime":"2026-12-05T17:00:00Z"}`))
		case "/picker/mediaItems":
			w.Write([]byte(`{"mediaItems":[{"id":"m1","type":"PHOTO","mediaFile":{"baseUrl":"` + "http://" + r.Host + `/base/m1","mimeType":"image/jpeg","filename":"sea.jpg"}},
				{"id":"m2","type":"VIDEO","mediaFile":{"baseUrl":"x","mimeType":"video/mp4","filename":"v.mp4"}}]}`))
		case "/base/m1=d":
			w.Write([]byte("JPEG"))
		case "/photos/albums":
			if r.Method == "POST" {
				w.Write([]byte(`{"id":"al2"}`))
				return
			}
			w.Write([]byte(`{"albums":[{"id":"al1","title":"Holidays"},{"id":"al3","title":"Nina’s Gallery"}]}`))
		case "/photos/mediaItems:search":
			w.Write([]byte(`{"mediaItems":[{"id":"g1","mimeType":"image/jpeg","baseUrl":"https://lh3/g1"},{"id":"g2","mimeType":"video/mp4","baseUrl":"https://lh3/g2"}]}`))
		case "/photos/uploads":
			w.Write([]byte("up-" + r.Header.Get("X-Goog-Upload-File-Name") + "-" + string(b)))
		case "/photos/mediaItems:batchCreate":
			w.Write([]byte(`{"newMediaItemResults":[{}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s, &seen
}

func setup(t *testing.T) (*G, *fake, *[]string) {
	srv, seen := google(t)
	f := &fake{t: t, access: "at1", files: map[string]string{"google-token.json": `{"client_id":"cid","client_secret":"cs","refresh_token":"rt/1"}`},
		env: map[string]string{"NINA_PLUGIN_CONFIG": `{"youtube_key":"yk","playlists":"Morning=PLm, jazz = PLj","list":"Groceries"}`},
		now: time.Date(2026, 12, 5, 16, 30, 0, 0, time.FixedZone("", 2*3600)), tools: map[string]func(map[string]any) (any, error){}}
	g := New(f)
	g.DocsURL = DocsURL
	g.YouTubeURL, g.PhotosURL, g.PickerURL, g.PeopleURL = srv.URL+"/yt", srv.URL+"/photos", srv.URL+"/picker", srv.URL+"/people"
	g.CalendarAPI = srv.URL + "/calapi"
	lists := func(map[string]any) (any, error) {
		return map[string]any{"taskLists": []any{map[string]any{"id": "L1", "title": "My Tasks"}, map[string]any{"id": "L2", "title": "Groceries"}}}, nil
	}
	f.tools[TasksURL+" list_task_lists"] = lists
	f.tools[TasksURL+" list_tasks"] = func(a map[string]any) (any, error) {
		if a["filter"].(map[string]any)["taskListId"] != "L2" && a["filter"].(map[string]any)["taskListId"] != "~default" {
			return map[string]any{"tasks": []any{}}, nil
		}
		return map[string]any{"tasks": []any{map[string]any{"id": "t1", "title": "milk", "deadlineDate": "2026-12-06"},
			map[string]any{"id": "t2", "title": "bread", "scheduledDate": "2026-12-07"}}}, nil
	}
	ok := func(map[string]any) (any, error) { return map[string]any{"id": "x"}, nil }
	f.tools[TasksURL+" create_task"], f.tools[TasksURL+" complete_task"] = ok, ok
	f.tools[CalendarURL+" create_event"] = ok
	f.tools[DriveURL+" search_files"] = func(a map[string]any) (any, error) {
		return map[string]any{"files": []any{map[string]any{"id": "d1", "title": "Budget 2027", "modifiedTime": "2026-12-01T09:00:00Z",
			"contentSnippet": "  the  plan\nfor 2027 ", "viewUrl": "https://docs/d1"}}}, nil
	}
	f.tools[DriveURL+" read_file_content"] = func(a map[string]any) (any, error) {
		if a["fileId"] == "img" {
			return map[string]any{"title": "Beach.jpg", "textFormattingNotSupported": true, "viewUrl": "https://docs/img"}, nil
		}
		return map[string]any{"title": "Budget 2027", "fileContent": "Rent 900\nFood 400\n", "viewUrl": "https://docs/d1"}, nil
	}
	f.tools[CalendarURL+" update_event"] = ok
	theirs := func(a map[string]any) (any, error) { // drive.file: a file she did not make
		if a["fileId"] == "theirs" {
			return nil, errors.New("403: The user has not granted the app access to the file theirs")
		}
		return map[string]any{}, nil
	}
	f.tools[DriveURL+" trash_file"], f.tools[DriveURL+" share_file"] = theirs, theirs
	f.tools[DriveURL+" create_file"] = func(a map[string]any) (any, error) {
		return map[string]any{"id": "n1", "title": a["title"], "viewUrl": "https://docs/n1"}, nil
	}
	f.tools[DocsURL+" update_doc"] = func(a map[string]any) (any, error) {
		if a["documentId"] == "bad" {
			return map[string]any{"replies": []any{map[string]any{"error": "invalid range"}}}, nil
		}
		var rs []any
		for _, r := range a["requests"].([]any) {
			if _, ok := r.(map[string]any)["replaceAllText"]; ok {
				rs = append(rs, map[string]any{"replaceAllText": map[string]any{"occurrencesChanged": 1}})
			} else {
				rs = append(rs, map[string]any{})
			}
		}
		return map[string]any{"replies": rs}, nil
	}
	f.tools[CalendarURL+" list_calendars"] = func(map[string]any) (any, error) {
		return map[string]any{"calendars": []any{map[string]any{"id": "me@example.org", "summary": "Me"},
			map[string]any{"id": "fam@group.calendar.google.com", "summary": "Family"}}}, nil
	}
	f.tools[CalendarURL+" suggest_time"] = func(map[string]any) (any, error) {
		return map[string]any{"timeSlots": []any{
			map[string]any{"start": map[string]any{"dateTime": "2026-12-07T08:00:00Z"}, "end": map[string]any{"dateTime": "2026-12-07T10:30:00Z"}},
			map[string]any{"start": map[string]any{"dateTime": "2026-12-08T14:00:00"}, "end": map[string]any{"dateTime": "2026-12-08T15:00:00"}}}}, nil
	}
	f.tools[CalendarURL+" list_events"] = func(a map[string]any) (any, error) {
		return map[string]any{"events": []any{
			map[string]any{"id": "e1", "summary": "Dentist", "location": "Str. Mare 1", "start": map[string]any{"dateTime": "2026-12-07T08:00:00Z"},
				"end": map[string]any{"dateTime": "2026-12-07T09:00:00Z"}},
			map[string]any{"id": "e2", "summary": "Holiday", "start": map[string]any{"date": "2026-12-08"}}}}, nil
	}
	f.tools[GmailURL+" search_threads"] = func(a map[string]any) (any, error) {
		if a["query"] == "withheld" {
			return map[string]any{"resultCountEstimate": "40", "omittedContent": map[string]any{"omittedReasonCounts": []any{
				map[string]any{"reason": "UNTRUSTED_CONTENT", "omittedCount": 3}}}}, nil
		}
		return map[string]any{"resultCountEstimate": "12", "threads": []any{map[string]any{"id": "th1", "messages": []any{
			map[string]any{"id": "m0", "threadId": "th1", "subject": "old"},
			map[string]any{"id": "m1", "threadId": "th1", "sender": "Ana <ana@example.org>", "subject": "Lunch?", "date": "Sat", "snippet": "tomorrow",
				"labelIds": []any{"INBOX", "UNREAD"}, "addressDisplayNames": []any{map[string]any{"address": "ana@example.org", "displayName": "Ana"}}}}}}}, nil
	}
	f.tools[GmailURL+" get_thread"] = func(a map[string]any) (any, error) {
		return map[string]any{"messages": []any{map[string]any{"id": "m1", "sender": "Ana", "toRecipients": []any{"me@example.org"}, "subject": "Lunch?", "date": "Sat", "plaintextBody": "At noon?"}}}, nil
	}
	f.tools[GmailURL+" create_draft"] = ok
	f.tools[SearchURL+" search_corpus"] = func(a map[string]any) (any, error) {
		return map[string]any{"items": []any{
			map[string]any{"driveResult": map[string]any{"title": "Budget", "contentSnippet": "2027", "viewUrl": "https://docs/x", "itemId": "d1"}},
			map[string]any{"gmailResult": map[string]any{"thread": map[string]any{"threadId": "th9", "messages": []any{map[string]any{"subject": "Re: budget", "sender": "Bo"}}}}}}}, nil
	}
	return g, f, seen
}

// Its tools answer as its process did, through Nina's facilities: the person's access token Nina's (her token
// facility; the module never reads the sign-in) on every server, Gmail, Calendar, Drive and Docs in the stateless form (where Google may ask the person to confirm a call), her local time with her zone's name, her agenda's and screen's JSON shapes.
// CONTROLS: a task not on the list is not removed; mail Gmail withheld is said, not "no mail"; a sign-in missing is
// said; a tool it has not is a failure.
func TestItsToolsAnswerAsTheProcessDid(t *testing.T) {
	g, f, seen := setup(t)
	for _, c := range []struct{ name, args, want string }{
		{"google_calendar_events", `{"days":3}`, "Mon 10:00 Dentist (Str. Mare 1)\nTue (all day) Holiday"},
		{"google_calendar_add", `{"summary":"Tea","start":"2026-12-06 17:00","end":"2026-12-06 18:00"}`, "added: Tea, 2026-12-06 17:00"},
		{"google_calendars", `{}`, "Me (me@example.org)\nFamily (fam@group.calendar.google.com)"},
		{"google_free_time", `{"days":3,"minutes":60,"from":"09:00","to":"18:00","weekdays":"true"}`, "free (the person's own calendar):\nMon 10:00-12:30\nTue 14:00-15:00"},
		{"google_docs_find", `{"words":"Ana's budget"}`, "Budget 2027 (changed 2026-12-01)\n  id d1\n  the plan for 2027"},
		{"google_docs_find", `{}`, "error: google_docs_find: words: what the document is about, or its title"},
		{"google_doc_read", `{"id":"d1"}`, "Budget 2027\n" + docWords + "\n\nRent 900\nFood 400"},
		{"google_doc_read", `{"id":"img"}`, "Beach.jpg: Drive gives no text for this kind of file (https://docs/img)"},
		{"google_tasks", `{}`, "milk (due 2026-12-06)\nbread (due 2026-12-07)"},
		{"google_task_lists", `{}`, "My Tasks\nGroceries"},
		{"google_task_add", `{"title":"eggs","due":"2026-12-09"}`, "added: eggs"},
		{"google_task_remove", `{"title":"milk"}`, "removed: milk"},
		{"google_task_remove", `{"title":"caviar"}`, `error: google_task_remove: no "caviar" on it`},
		{"google_search", `{"query":"budget"}`, "file: Budget\n  2027\n  https://docs/x\nmail: Re: budget · Bo\n  thread th9"},
		{"nina_mail_search", `{"query":"is:unread"}`, "1 found (about 12 match)\n[unread] Ana · Lunch? · Sat\n  tomorrow\n  thread th1, message m1"},
		{"nina_mail_search", `{"query":"withheld"}`, "error: nina_mail_search: mail withheld: Gmail withheld the 3 threads"},
		{"nina_mail_read", `{"thread":"th1"}`, "From Ana to me@example.org, Sat (message m1)\nSubject: Lunch?\nAt noon?"},
		{"nina_mail_draft", `{"reply_to":"m1","body":"Yes"}`, "drafted in Gmail (not sent: the person sends it from Gmail's Drafts)"},
		{"nina_mail_draft", `{"body":"Yes"}`, "error: nina_mail_draft: to: who it is for"},
		{"nina_agenda_names", `{}`, `{"Lists":[{"ID":"L1","Name":"My Tasks"},{"ID":"L2","Name":"Groceries"}],"Calendars":[{"ID":"primary","Name":"Google Calendar"}]}`},
		{"nina_agenda_items", `{"id":"L2"}`, `{"Items":["milk","bread"]}`},
		{"nina_agenda_items", `{"id":"L1"}`, `{"Items":[]}`},
		{"nina_agenda_events", `{"id":"primary","days":2}`, `{"Events":["Mon 10:00 Dentist (Str. Mare 1)","Tue (all day) Holiday"],"Dated":[` +
			`{"start":"2026-12-07T10:00:00+02:00","end":"2026-12-07T11:00:00+02:00","all_day":false,"summary":"Dentist","location":"Str. Mare 1"},` +
			`{"start":"2026-12-08","end":"2026-12-09","all_day":true,"summary":"Holiday","location":""}]}`},
		{"nina_agenda_events", `{"id":"primary","from":"2026-11-30","days":7,"n":50}`, `{"Events":[`}, // a week of her Calendar panel, a past one
		{"nina_agenda_events", `{"id":"primary","from":"30.11.2026"}`, `error: nina_agenda_events: "30.11.2026": from is a date, YYYY-MM-DD`},
		{"nina_agenda_event", `{"id":"primary","summary":"Tea","start":"2026-12-06 17:00:00","end":"2026-12-06 18:00:00"}`, `{}`},
		{"nina_videos_search", `{"words":"cats","n":3}`, `{"videos":[{"id":"v1","title":"Cats \"live\"","channel":"Ch"}]}`},
		{"nina_videos_playlist", `{"name":"morning music"}`, `{"id":"PLm","title":"morning music"}`},
		{"nina_videos_playlist", `{"name":"rain"}`, `{"id":"PLx","title":"Rain sounds"}`},
		{"nina_photos_new", `{}`, `{"ID":"ps1","URI":"https://photos.google.com/picker/ps1","Done":false,"Expires":"2026-12-05T17:00:00Z"}`},
		{"nina_photos_picking", `{"id":"ps1"}`, `"Done":true`},
		{"nina_photos_copy", `{"id":"ps1","album":"Nina"}`, `{"copied":1}`},
		{"nina_photos_album", `{"album":""}`, `{"album":"Nina’s Gallery","photos":["https://lh3/g1=w1600-h1600"]}`},
		{"nina_photos_album", `{"album":"the beach"}`, `error: nina_photos_album: no album "the beach"`},
		{"nope", `{}`, "error: nope: no tool nope"},
	} {
		got, err := g.Tool(c.name, []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) && !(strings.HasPrefix(c.want, `"`) && strings.Contains(got, c.want)) {
			t.Errorf("%s %s:\n got %q\nwant %q", c.name, c.args, got, c.want)
		}
	}
	calls := strings.Join(f.calls, "\n")
	for _, want := range []string{
		`list_events {"startTime":"2026-11-30T00:00:00","endTime":"2026-12-07T00:00:00","orderBy":"startTime","pageSize":50,"timeZone":"Europe/Bucharest"}`,                 // from a day's start
		`list_events {"startTime":"2026-12-05T16:30:00","endTime":"2026-12-09T00:00:00","orderBy":"startTime","pageSize":50,"timeZone":"Europe/Bucharest"} Bearer at1 true`, // whole days: to the end of the third day ahead
		`create_event {"summary":"Tea","startTime":"2026-12-06T17:00:00","endTime":"2026-12-06T18:00:00","notificationLevel":"NONE","timeZone":"Europe/Bucharest","description":"(set by Nina)"}`,
		`list_tasks {"filter":{"taskListId":"L2","state":"UNCOMPLETED"},"pageSize":100}`, // its settings' list, by title
		`create_task {"title":"eggs","taskListId":"L2","deadlineDate":"2026-12-09","timeZone":"Europe/Bucharest"}`,
		`complete_task {"taskId":"t1"} Bearer at1 false`, // Tasks in the session form; Gmail, Calendar, Drive, Docs stateless
		`list_calendars {"pageSize":250}`,
		`search_files {"query":"(title contains 'Ana\\'s budget' or fullText contains 'Ana\\'s budget') and trashed = false","pageSize":8,"snippetVerbosity":"BRIEF","orderBy":"modifiedTime desc"}`,
		`read_file_content {"fileId":"d1"} Bearer at1 true`,
		`suggest_time {"attendeeEmails":["primary"],"startTime":"2026-12-05T16:30:00","endTime":"2026-12-09T00:00:00","timeZone":"Europe/Bucharest","durationMinutes":60,"preferences":{"startHour":"09:00","endHour":"18:00","excludeWeekends":true,"pageSize":8}}`,
		`search_threads {"pageSize":10,"query":"is:unread"} Bearer at1 true`,
		`create_draft {"body":"Yes","replyToMessageId":"m1"} Bearer at1 true`,
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("no call %s in:\n%s", want, calls)
		}
	}
	all := strings.Join(*seen, "\n")
	if strings.Contains(all, "/token") || strings.Contains(all, "rt/1") || strings.Contains(strings.Join(f.read, " "), "google-token.json") {
		t.Errorf("the module reached for the sign-in itself (read %v):\n%s", f.read, all)
	}
	for _, s := range f.specs { // an access token, and the project its calls count on: nothing of the sign-in itself
		if s != "google" && s != "google project" {
			t.Errorf("asked Nina for %q", s)
		}
	}
	for _, want := range []string{"&key=yk", "GET /base/m1=d? Bearer at1", "POST /photos/uploads? Bearer at1 JPEG",
		`POST /photos/albums? Bearer at1 {"album":{"title":"Nina"}}`, `{"albumId":"al2","newMediaItems":[{"simpleMediaItem":{"uploadToken":"up-sea.jpg-JPEG","fileName":"sea.jpg"}}]}`,
		"DELETE /picker/sessions/ps1"} {
		if !strings.Contains(all, want) {
			t.Errorf("Google saw no %s:\n%s", want, all)
		}
	}

	g2 := New(&fake{t: t, files: map[string]string{}, env: map[string]string{}})
	if _, err := g2.Tool("google_tasks", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "not signed in to Google") {
		t.Errorf("CONTROL: no sign-in: %v", err)
	}
}

// The person's sign-in is Nina's: the module asks her for an access token, and when Google refuses one it asks her for
// a new one, once, and calls again. CONTROL: a new one refused too is said, not tried for ever.
func TestARefusedTokenIsRenewedByNina(t *testing.T) {
	g, f, seen := setup(t)
	f.access, f.renewTo = "stale", "at1"
	if got, err := g.Tool("nina_photos_new", []byte(`{}`)); err != nil || !strings.Contains(got, "ps1") {
		t.Fatalf("a picking with a stale token: %q %v", got, err)
	}
	if strings.Join(f.specs, ",") != "google,google project,google renew" {
		t.Errorf("asked Nina: %v", f.specs)
	}
	if all := strings.Join(*seen, "\n"); strings.Count(all, "POST /picker/sessions") != 2 || !strings.Contains(all, "Bearer at1") {
		t.Errorf("Google saw:\n%s", all)
	}
	f.access, f.renewTo = "stale", "stale"
	if _, err := g.Tool("nina_photos_new", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("CONTROL: still refused: %v", err)
	}
}

// Her world is told the next two days, the open tasks and the unread mail every period, the first a few seconds
// after it starts. CONTROL: with no sign-in, only that is said.
func TestHerWorldIsToldWhatIsComing(t *testing.T) {
	g, f, _ := setup(t)
	g.Start()
	t0 := time.Now()
	g.Tick(t0)
	if len(f.told) != 0 {
		t.Fatal("told before its first moment")
	}
	g.Tick(t0.Add(6 * time.Second))
	got := strings.Join(f.told, "\n")
	for _, want := range []string{
		`observe {"key":"google","line":"google: signed in (Calendar and Tasks)"}`,
		`observe {"key":"google_calendar","line":"calendar, the next two days: Mon 10:00 Dentist (Str. Mare 1); Tue (all day) Holiday"}`,
		`observe {"key":"google_tasks","line":"tasks open (2): milk (due 2026-12-06); bread (due 2026-12-07)"}`,
		`observe {"key":"google_mail","line":"mail: 12 unread in the inbox; the newest: Ana: Lunch?"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("not told %s:\n%s", want, got)
		}
	}
	// her calendar's embed, to her screens only (docs/design/google-panels.md)
	if want := `screen {"key":"google_calendar_embed","line":"https://calendar.google.com/calendar/embed?src=nina.office%40example.org&mode=WEEK&showPrint=0&showCalendars=0&showTz=0&ctz=Europe%2FBucharest"}`; !strings.Contains(got, want) {
		t.Errorf("not told %s:\n%s", want, got)
	}
	if strings.Contains(got, `observe {"key":"google_calendar_embed"`) {
		t.Error("CONTROL: the embed told her world")
	}
	g.Tick(t0.Add(time.Minute))
	if len(f.told) != 6 { // its four lines, the embed, and once that its link is well
		t.Errorf("told again before its period: %d", len(f.told))
	}
	g2 := New(&fake{t: t, files: map[string]string{}, env: map[string]string{}})
	if l := g2.Lines(); len(l) != 1 || !strings.Contains(l[0][1], "not signed in to Google") {
		t.Errorf("CONTROL: %v", l)
	}
}

// Her deeds on the person's desk (the maintainer, 2026-12-10): people invited to an event found by its title (and
// day), a new document, a Doc's text revised, a file trashed or shared with one person or a group, to read or comment.
// CONTROLS: an event not found or not one is no invitation; an address that is not one is refused; a replace of
// text not in the document writes nothing; Docs' failure in its replies is said; a file Drive keeps from her
// (drive.file) is said so; leave to edit (writer, owner) is never hers to give (her trust model: withheld(_, write)),
// and the call is never made; a document needs its words.
func TestHerDeedsOnTheDesk(t *testing.T) {
	g, f, _ := setup(t)
	for _, c := range []struct{ name, args, want string }{
		{"google_calendar_invite", `{"event":"dentist","emails":"ana@example.org, bo@example.org"}`,
			"invited to Dentist (2026-12-07 10:00): ana@example.org, bo@example.org; Google mails each one the invitation"},
		{"google_calendar_invite", `{"event":"i","emails":"ana@example.org"}`,
			"no one invited: several events have those words: Dentist (2026-12-07 10:00); Holiday (2026-12-08). Ask the person which one, then call again with its day (day YYYY-MM-DD)"},
		{"google_calendar_invite", `{"event":"i","day":"2026-12-08","emails":"ana@example.org"}`, "invited to Holiday (2026-12-08): ana@example.org"},
		{"google_calendar_invite", `{"event":"yoga","emails":"ana@example.org"}`, `no one invited: no event with "yoga" in the next 60 days`},
		{"google_calendar_invite", `{"event":"dentist","emails":"Ana"}`, `{"choose":{"pick":{"channel":"by_mail","subject":"person"},"options":[{"id":"g-`},
		{"google_calendar_invite", `{"event":"dentist"}`, "error: google_calendar_invite: emails:"},
		{"google_doc_write", `{"title":"Packing list","text":"socks\ntea"}`, "written in the person's Drive: Packing list\n  id n1\n  https://docs/n1"},
		{"google_doc_write", `{"title":"Packing list"}`, "error: google_doc_write: title and text"},
		{"google_doc_change", `{"id":"d1","replace":"Rent 900","with":"Rent 950"}`, "changed: replaced in 1 place"},
		{"google_doc_change", `{"id":"d1","add":"Gifts 200"}`, "changed: added at its end"},
		{"google_doc_change", `{"id":"d1","replace":"Rent 999","with":"Rent 1"}`, `error: google_doc_change: no "Rent 999" in it: nothing changed`},
		{"google_doc_change", `{"id":"d1"}`, "error: google_doc_change: replace (with with) or add"},
		{"google_doc_change", `{"id":"bad","add":"x"}`, "error: google_doc_change: Docs: invalid range"},
		{"google_doc_remove", `{"id":"n1"}`, "in the Drive trash: n1 (the person can bring it back"},
		{"google_doc_remove", `{"id":"theirs"}`, "error: google_doc_remove: google trash_file: 403"},
		{"google_doc_share", `{"id":"n1","email":"ana@example.org"}`, "shared with ana@example.org as reader: Google tells them"},
		{"google_doc_share", `{"id":"n1","email":"team@example.org","role":"Commenter"}`, "shared with team@example.org as commenter"},
		{"google_doc_share", `{"id":"n1","email":"ana@example.org","role":"Writer"}`, "error: google_doc_share: leave to change a document is not Nina's to give"},
		{"google_doc_share", `{"id":"n1","email":"ana@example.org","role":"owner"}`, "error: google_doc_share: leave to change a document is not Nina's to give"},
		{"google_doc_share", `{"id":"n1","email":"ana@example.org","role":"everyone"}`, "error: google_doc_share: role: reader or commenter"},
		{"google_doc_share", `{"id":"theirs","email":"ana@example.org"}`, "error: google_doc_share: google share_file: 403"},
	} {
		got, err := g.Tool(c.name, []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s %s:\n got %q\nwant %q", c.name, c.args, got, c.want)
		}
		if strings.Contains(c.args, "theirs") && !strings.Contains(got, "only a document she made, or one the person opened with her") {
			t.Errorf("CONTROL: %s %s: drive.file's refusal not said as hers: %q", c.name, c.args, got)
		}
	}
	calls := strings.Join(f.calls, "\n")
	for _, want := range []string{
		`update_event {"eventId":"e1","addedAttendees":[{"email":"ana@example.org"},{"email":"bo@example.org"}],"notificationLevel":"ALL"}`,
		`update_event {"eventId":"e2","addedAttendees":[{"email":"ana@example.org"}],"notificationLevel":"ALL"}`,
		`create_file {"title":"Packing list","textContent":"socks\ntea","contentMimeType":"text/plain"}`,
		`update_doc {"documentId":"d1","requests":[{"replaceAllText":{"replaceText":"Rent 950","containsText":{"text":"Rent 900","matchCase":true}}}]}`,
		`update_doc {"documentId":"d1","requests":[{"insertText":{"text":"\nGifts 200","endOfSegmentLocation":{}}}]}`,
		`trash_file {"fileId":"n1"}`,
		`share_file {"fileId":"n1","emailAddress":"ana@example.org","role":"reader"}`,
		`share_file {"fileId":"n1","emailAddress":"team@example.org","role":"commenter"}`,
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("no call %s in:\n%s", want, calls)
		}
	}
	if n := strings.Count(calls, "update_event "); n != 2 {
		t.Errorf("CONTROL: %d invitations sent, want 2:\n%s", n, calls)
	}
	if strings.Contains(calls, "Rent 999") || strings.Contains(calls, `"owner"`) || strings.Contains(calls, `"writer"`) {
		t.Errorf("CONTROL: a refused change reached Google:\n%s", calls)
	}
}

// TestSheTakesOnlyHerOwnEventOffTheCalendar: google_calendar_remove deletes an event she put there herself (it carries
// her mark), found by words of its title, and mails no one (nina-controller, 2026-12-12: "her own calendar only (never
// the person's)"; on Google the two are one calendar, so the mark tells them apart). CONTROLS: the person's own event,
// one with people invited, several with the words, none with them, and no words: nothing is deleted, and it is said.
// An event her task tool adds carries the mark, so she can take it off again.
func TestSheTakesOnlyHerOwnEventOffTheCalendar(t *testing.T) {
	g, f, _ := setup(t)
	f.tools[CalendarURL+" list_events"] = func(map[string]any) (any, error) {
		return map[string]any{"events": []any{
			map[string]any{"id": "e1", "summary": "Dentist", "start": map[string]any{"dateTime": "2026-12-07T08:00:00Z"}},
			map[string]any{"id": "e3", "summary": "Water the plants", "description": "(set by Nina)", "start": map[string]any{"dateTime": "2026-12-08T07:00:00Z"}},
			map[string]any{"id": "e4", "summary": "Water the garden", "description": "hose in the shed (set by Nina)", "start": map[string]any{"dateTime": "2026-12-09T07:00:00Z"}},
			map[string]any{"id": "e5", "summary": "Team lunch", "description": "(set by Nina)", "start": map[string]any{"dateTime": "2026-12-10T10:00:00Z"},
				"attendees": []any{map[string]any{"email": "ana@example.org"}}}}}, nil
	}
	f.tools[CalendarURL+" delete_event"] = func(a map[string]any) (any, error) { // Google's answer: the event, cancelled
		return map[string]any{"id": a["eventId"], "status": "cancelled"}, nil
	}
	for _, c := range []struct{ args, want string }{
		{`{"event":"plants"}`, "removed from the calendar: Water the plants (2026-12-08 09:00); no one was mailed"},
		{`{"event":"water","day":"2026-12-09"}`, "removed from the calendar: Water the garden (2026-12-09 09:00)"},
		// what it will not do is its answer, in words she can say: a failure reaches her tasks without its words
		{`{"event":"dentist"}`, "nothing removed: Dentist (2026-12-07 10:00) is the person's own event, not one Nina put there. The person removes it themselves"},
		{`{"event":"lunch"}`, "nothing removed: Team lunch (2026-12-10 12:00) has people invited; cancelling it is the person's"},
		{`{"event":"water"}`, "nothing removed: several events have those words: Water the plants (2026-12-08 09:00); Water the garden (2026-12-09 09:00). Ask the person which one, then call again with its day (day YYYY-MM-DD)"},
		{`{"event":"yoga"}`, `nothing removed: no event with "yoga" in the next 60 days`},
		{`{}`, "error: google_calendar_remove: event: words of the event's title"},                     // CONTROL: a malformed call is a failure still
		{`{"event":"dentist","calendar":"fam@group.calendar.google.com"}`, "nothing removed: Dentist"}, // no other calendar is reached
	} {
		got, err := g.Tool("google_calendar_remove", []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("google_calendar_remove %s:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
	var deleted []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "delete_event ") {
			deleted = append(deleted, c)
		}
		if strings.HasPrefix(c, "list_events ") && strings.Contains(c, "calendarId") {
			t.Errorf("CONTROL: another calendar was read: %s", c)
		}
	}
	want := []string{`delete_event {"eventId":"e3","notificationLevel":"NONE"}`, `delete_event {"eventId":"e4","notificationLevel":"NONE"}`}
	if len(deleted) != 2 || !strings.HasPrefix(deleted[0], want[0]) || !strings.HasPrefix(deleted[1], want[1]) {
		t.Errorf("deleted %q, want exactly %q (CONTROL: the person's event, the one with guests and the ambiguous ask delete nothing)", deleted, want)
	}
	// what her task tool adds carries her mark, beside a note of the task's own
	if _, err := g.Tool("google_calendar_add", []byte(`{"summary":"Tea","start":"2026-12-06 17:00","end":"2026-12-06 18:00","note":"bring cake"}`)); err != nil {
		t.Fatal(err)
	}
	if last := f.calls[len(f.calls)-1]; !strings.Contains(last, `"description":"bring cake (set by Nina)"`) {
		t.Errorf("her event is added without her mark: %s", last)
	}
}

// TestHerAgendaTakesOnlyHerOwnEventOff: her agenda's remove_cal (nina_agenda_unevent, nina-live's agenda host) is the
// task tool's one rule: the one event with the words, hers and with nobody invited, deleted on the calendar named,
// mailing no one; else left and said why, for her rules to say. CONTROLS: the person's own, one with guests, several,
// none and no words delete nothing.
func TestHerAgendaTakesOnlyHerOwnEventOff(t *testing.T) {
	g, f, _ := setup(t)
	f.tools[CalendarURL+" list_events"] = func(map[string]any) (any, error) {
		return map[string]any{"events": []any{
			map[string]any{"id": "e1", "summary": "Dentist", "start": map[string]any{"dateTime": "2026-12-07T08:00:00Z"}},
			map[string]any{"id": "e3", "summary": "Water the plants", "description": "(set by Nina)", "start": map[string]any{"dateTime": "2026-12-08T07:00:00Z"}},
			map[string]any{"id": "e4", "summary": "Water the garden", "description": "(set by Nina)", "start": map[string]any{"dateTime": "2026-12-09T07:00:00Z"}},
			map[string]any{"id": "e5", "summary": "Team lunch", "description": "(set by Nina)", "start": map[string]any{"dateTime": "2026-12-10T10:00:00Z"},
				"attendees": []any{map[string]any{"email": "ana@example.org"}}}}}, nil
	}
	f.tools[CalendarURL+" delete_event"] = func(a map[string]any) (any, error) { // Google's answer: the event, cancelled
		return map[string]any{"id": a["eventId"], "status": "cancelled"}, nil
	}
	for _, c := range []struct{ args, want string }{
		{`{"id":"primary","words":"plants","note":"(set by Nina)"}`, `{"event":"Water the plants (2026-12-08 09:00)"}`},
		{`{"id":"primary","words":"water","day":"2026-12-09"}`, `{"event":"Water the garden (2026-12-09 09:00)"}`},
		{`{"id":"primary","words":"dentist"}`, `{"left":"theirs","event":"Dentist (2026-12-07 10:00)"}`},
		{`{"id":"primary","words":"lunch"}`, `{"left":"shared","event":"Team lunch (2026-12-10 12:00)"}`},
		{`{"id":"primary","words":"water"}`, `{"left":"unclear","event":"Water the plants (2026-12-08 09:00); Water the garden (2026-12-09 09:00)"}`},
		{`{"id":"primary","words":"yoga"}`, `{"left":"unclear"}`},
		{`{"id":"primary"}`, "error: nina_agenda_unevent: words: words of the event's title"},
	} {
		chk, err := g.Tool("nina_agenda_unevent_check", []byte(c.args)) // its check first: the same answer, nothing removed
		if err != nil {
			chk = "error: " + strings.Replace(err.Error(), "nina_agenda_unevent_check", "nina_agenda_unevent", 1)
		}
		if chk != c.want {
			t.Errorf("nina_agenda_unevent_check %s:\n got %q\nwant %q", c.args, chk, c.want)
		}
		got, err := g.Tool("nina_agenda_unevent", []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if got != c.want {
			t.Errorf("nina_agenda_unevent %s:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
	var deleted []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "delete_event ") {
			deleted = append(deleted, c)
		}
	}
	if len(deleted) != 2 || !strings.HasPrefix(deleted[0], `delete_event {"eventId":"e3","notificationLevel":"NONE"}`) ||
		!strings.HasPrefix(deleted[1], `delete_event {"eventId":"e4","notificationLevel":"NONE"}`) {
		t.Errorf("deleted %q: only her own two, no one mailed (CONTROLS delete nothing)", deleted)
	}
}

// One day ahead is the rest of today and all of tomorrow: asked at nine in the morning what is on tomorrow, an
// event at ten tomorrow is within it (the window was 24 hours from now, and a task answered "nothing tomorrow").
// CONTROL: nothing in it is said with the day it ends on, not as "the next 1 days".
func TestADayAheadIsAllOfTomorrow(t *testing.T) {
	g, f, _ := setup(t)
	f.now = time.Date(2027, 3, 8, 9, 0, 0, 0, time.FixedZone("", 3600))
	var asked map[string]any
	f.tools[CalendarURL+" list_events"] = func(a map[string]any) (any, error) {
		asked = a
		if a["endTime"].(string) < "2027-03-09T10:00:00" {
			return map[string]any{"events": []any{}}, nil
		}
		return map[string]any{"events": []any{map[string]any{"id": "e1", "summary": "Dentist", "start": map[string]any{"dateTime": "2027-03-09T10:00:00+01:00"}}}}, nil
	}
	got, err := g.Tool("google_calendar_events", []byte(`{"days":"1"}`))
	if err != nil || !strings.Contains(got, "Dentist") {
		t.Fatalf("one day ahead at nine: %q, %v (asked to %v)", got, err, asked["endTime"])
	}
	if asked["startTime"] != "2027-03-08T09:00:00" || asked["endTime"] != "2027-03-10T00:00:00" {
		t.Fatalf("asked from %v to %v", asked["startTime"], asked["endTime"])
	}
	f.tools[CalendarURL+" list_events"] = func(map[string]any) (any, error) { return map[string]any{"events": []any{}}, nil }
	if got, _ := g.Tool("google_calendar_events", []byte(`{"days":"1"}`)); got != "no events from now to the end of Tue 9 Mar" {
		t.Fatalf("CONTROL: nothing in it: %q", got)
	}
	f.tools[CalendarURL+" suggest_time"] = func(a map[string]any) (any, error) { // her free time ends where her events do
		asked = a
		return map[string]any{"timeSlots": []any{}}, nil
	}
	if _, err := g.Tool("google_free_time", []byte(`{"days":"1"}`)); err != nil || asked["endTime"] != "2027-03-10T00:00:00" {
		t.Fatalf("free time one day ahead asked to %v (%v)", asked["endTime"], err)
	}
}

// TestHerCalendarWhenTheListsFail: task lists that fail (the Tasks API not enabled in the person's project) leave her
// no lists, said in Unreached; her calendar is still given (metis-releaser, Nina Pocket 2026-12-12: she said "no
// calendar is connected yet"). CONTROL: with the lists answering, no Unreached (TestItsToolsAnswerAsTheProcessDid).
func TestHerCalendarWhenTheListsFail(t *testing.T) {
	g, f, _ := setup(t)
	f.tools[TasksURL+" list_task_lists"] = func(map[string]any) (any, error) {
		return nil, errors.New("403: the Tasks API is not enabled")
	}
	got, err := g.Tool("nina_agenda_names", []byte(`{}`))
	if err != nil {
		t.Fatalf("an error, not the calendar: %v", err)
	}
	if !strings.HasPrefix(got, `{"Lists":[],"Calendars":[{"ID":"primary","Name":"Google Calendar"}],"Unreached":["task lists: `) ||
		!strings.Contains(got, "403") {
		t.Errorf("got %s", got)
	}
}

// Her Workspace MCP calls count on the person's own project (x-goog-user-project), her setup's tasks project where it
// turned their MCP APIs on, not on Nina's sign-in client's (the user, 2026-12-13: Gmail refused with "Gmail MCP API
// has not been used in project" Nina's own). A project just made that refuses it yet: the call again without it, in
// her log; any other refusal stands. None known, or an older Nina: no header, as before.
func TestHerMCPCallsCountOnThePersonsOwnProject(t *testing.T) {
	refuseProject, refuseAPI := false, false
	g, f, _ := setup(t)
	f.tools[CalendarURL+" list_events"] = func(a map[string]any) (any, error) {
		if a["_userProject"] != "" && refuseProject {
			return nil, errors.New(`mcp calendarmcp.googleapis.com: 403 Forbidden {"error":{"code":403,"message":"Caller does not have required permission to use project p-tasks. Grant the caller the roles/serviceusage.serviceUsageConsumer role, or a custom role with the serviceusage.services.use permission`)
		}
		if refuseAPI {
			return nil, errors.New(`mcp calendarmcp.googleapis.com: 403 Forbidden {"error":{"code":403,"message":"Google Calendar MCP API has not been used in project p-tasks before or it is disabled.","status":"PERMISSION_DENIED"`)
		}
		return map[string]any{"events": []any{}}, nil
	}
	events := func() error { _, err := g.Events("primary", time.Hour, 5); return err }
	last := func() string { return f.userProject[len(f.userProject)-1] }

	f.project = "p-tasks"
	if err := events(); err != nil || len(f.userProject) != 1 || last() != "p-tasks" {
		t.Fatalf("her call named %v as its project (%v), not the person's p-tasks", f.userProject, err)
	}
	refuseProject, f.userProject, f.logs = true, nil, nil
	if err := events(); err != nil || strings.Join(f.userProject, ",") != "p-tasks," {
		t.Fatalf("a project that refuses the quota yet: calls %q, %v (want it, then again without it)", f.userProject, err)
	}
	if len(f.logs) != 1 || !strings.Contains(f.logs[0], "project p-tasks cannot carry the call's quota yet") {
		t.Fatalf("sent again without the project, unsaid: %q", f.logs)
	}
	refuseProject, refuseAPI, f.userProject = false, true, nil
	if err := events(); err == nil || len(f.userProject) != 1 || !strings.Contains(err.Error(), "has not been used in project p-tasks") {
		t.Fatalf("a service off in the person's project is said, not hidden by a call on Nina's: calls %q, %v", f.userProject, err)
	}
	refuseAPI = false
	for _, c := range []struct {
		name    string
		project string
		old     bool
	}{{"none known", "", false}, {"an older Nina", "p-tasks", true}} {
		f.project, f.oldHost, f.userProject = c.project, c.old, nil
		if err := events(); err != nil || len(f.userProject) != 1 || last() != "" {
			t.Fatalf("%s: her call named %q, %v", c.name, f.userProject, err)
		}
	}
}

// Her Photos calls (the Library and the Picker: REST) count on the person's project too, where her setup turns their
// APIs on; the picked photo's download from Google's content host names none, nor does YouTube (its own key's
// project). A project just made that refuses it yet: again without it, said. CONTROL: none known, none named.
func TestHerPhotosCallsCountOnThePersonsOwnProject(t *testing.T) {
	g, f, seen := setup(t)
	f.project = "p-tasks"
	for _, c := range []struct{ name, args string }{{"nina_photos_new", `{}`}, {"nina_photos_copy", `{"id":"ps1","album":"Nina"}`},
		{"nina_photos_album", `{"album":""}`}, {"nina_videos_search", `{"words":"cats","n":3}`}} {
		if _, err := g.Tool(c.name, []byte(c.args)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	for _, l := range *seen {
		path := strings.SplitN(strings.SplitN(l, " ", 3)[1], "?", 2)[0]
		named := strings.HasSuffix(l, " project=p-tasks")
		switch {
		case strings.HasPrefix(path, "/photos/"), strings.HasPrefix(path, "/picker/"):
			if !named {
				t.Errorf("a Photos call named no project: %s", l)
			}
		case named:
			t.Errorf("a call named the person's project where it does not count (%s): %s", path, l)
		}
	}
	f.project, *seen, f.logs = "p-new", nil, nil
	if got, err := g.Tool("nina_photos_album", []byte(`{"album":""}`)); err != nil || !strings.Contains(got, "Gallery") {
		t.Fatalf("a project just made: %q %v", got, err)
	}
	if len(f.logs) == 0 || !strings.Contains(f.logs[0], "project p-new cannot carry the call's quota yet") {
		t.Fatalf("sent again without the project, unsaid: %q", f.logs)
	}
	f.project, *seen = "", nil
	if _, err := g.Tool("nina_photos_album", []byte(`{"album":""}`)); err != nil || strings.Contains(strings.Join(*seen, "\n"), "project=") {
		t.Fatalf("CONTROL none known: %v\n%s", err, strings.Join(*seen, "\n"))
	}
}

// Taking one of her events off, as Google's Calendar MCP answers (nina-controller's reading of it, 2026-12-13):
// a repeating event is asked about (one occurrence, by its day, or the whole series by its own id), and said which;
// the person listed among an event's attendees, or a room, is no guest; an event deleted already (410) is the outcome
// wanted and a 404 is said as gone or out of reach; a calendar she may only read is not touched; every page of events
// is read; done is only what Google answers as cancelled. CONTROLS in each: what must not be deleted is not.
func TestRemovingHerEventAsGoogleAnswersIt(t *testing.T) {
	g, f, _ := setup(t)
	mark := "(set by Nina)"
	ev := func(id, summary, at string, more ...any) map[string]any {
		e := map[string]any{"id": id, "summary": summary, "description": mark, "start": map[string]any{"dateTime": at}}
		for k := 0; k+1 < len(more); k += 2 {
			e[more[k].(string)] = more[k+1]
		}
		return e
	}
	pages := map[string]map[string]any{
		"": {"events": []any{
			ev("y1_20261208", "Yoga", "2026-12-08T07:00:00Z", "recurringEventId", "y1"),
			ev("y1_20261215", "Yoga", "2026-12-15T07:00:00Z", "recurringEventId", "y1"),
			ev("r1", "Read with Ana", "2026-12-09T07:00:00Z", "attendees", []any{map[string]any{"email": "me@example.org", "self": true},
				map[string]any{"email": "room-2@resource.example.org", "resource": true}}),
			ev("c1", "Call Bo", "2026-12-09T09:00:00Z", "attendees", []any{map[string]any{"email": "me@example.org", "self": true},
				map[string]any{"email": "bo@example.org"}}),
			ev("g1", "Gone already", "2026-12-10T09:00:00Z"),
			ev("n1", "Never there", "2026-12-10T10:00:00Z"),
			ev("s1", "Silent answer", "2026-12-10T11:00:00Z"),
		}, "nextPageToken": "p2"},
		"p2": {"events": []any{ev("late", "Pay the rent", "2027-01-20T09:00:00Z")}},
	}
	f.tools[CalendarURL+" list_events"] = func(a map[string]any) (any, error) {
		tok, _ := a["pageToken"].(string)
		return pages[tok], nil
	}
	f.tools[CalendarURL+" list_calendars"] = func(map[string]any) (any, error) {
		return map[string]any{"calendars": []any{map[string]any{"id": "team@group.calendar.google.com", "summary": "Team", "accessRole": "reader"},
			map[string]any{"id": "mine@group.calendar.google.com", "summary": "Mine", "accessRole": "owner"}}}, nil
	}
	f.tools[CalendarURL+" delete_event"] = func(a map[string]any) (any, error) {
		switch a["eventId"] {
		case "g1":
			return nil, errors.New(`410 {"error":{"code":410,"message":"Resource has been deleted","errors":[{"reason":"deleted"}]}}`)
		case "n1":
			return nil, errors.New(`404 {"error":{"code":404,"message":"Not Found","errors":[{"reason":"notFound"}]}}`)
		case "s1":
			return map[string]any{"id": "s1"}, nil // no status: not a receipt
		}
		return map[string]any{"id": a["eventId"], "status": "cancelled"}, nil
	}
	for _, c := range []struct{ args, want string }{
		{`{"event":"yoga"}`, "nothing removed: Yoga repeats (next 2026-12-08 09:00). Ask the person whether only one occurrence (call again with its day) or every occurrence (which: all)"},
		{`{"event":"yoga","day":"2026-12-15"}`, "removed from the calendar: Yoga (2026-12-15 09:00), that occurrence only: the rest of the series stays"},
		{`{"event":"yoga","which":"all"}`, "removed from the calendar: Yoga, every occurrence (the whole series)"},
		{`{"event":"read with ana"}`, "removed from the calendar: Read with Ana (2026-12-09 09:00); no one was mailed"},
		{`{"event":"call bo"}`, "nothing removed: Call Bo (2026-12-09 11:00) has people invited"},
		{`{"event":"gone already"}`, "removed from the calendar: Gone already"},
		{`{"event":"never there"}`, "error: google_calendar_remove: Google found no such event: it is gone already, or the calendar is out of her reach"},
		{`{"event":"silent answer"}`, `error: google_calendar_remove: Google did not say the event was cancelled (its status: "")`},
		{`{"event":"rent"}`, "removed from the calendar: Pay the rent (2027-01-20 11:00)"},
	} {
		got, err := g.Tool("google_calendar_remove", []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("google_calendar_remove %s:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
	for _, c := range []struct{ args, want string }{
		{`{"id":"team@group.calendar.google.com","words":"standup"}`, `{"left":"readonly"}`},
		{`{"id":"primary","words":"yoga"}`, `{"left":"repeating","event":"Yoga (2026-12-08 09:00); Yoga (2026-12-15 09:00)"}`},
		{`{"id":"primary","words":"yoga","day":"2026-12-08"}`, `{"event":"Yoga (2026-12-08 09:00)","scope":"one"}`},
		{`{"id":"mine@group.calendar.google.com","words":"yoga","which":"all"}`, `{"event":"Yoga (2026-12-08 09:00); Yoga (2026-12-15 09:00)","scope":"all"}`},
	} {
		chk, err := g.Tool("nina_agenda_unevent_check", []byte(c.args)) // its check first: the same answer, nothing removed
		if err != nil {
			chk = "error: " + strings.Replace(err.Error(), "nina_agenda_unevent_check", "nina_agenda_unevent", 1)
		}
		if chk != c.want {
			t.Errorf("nina_agenda_unevent_check %s:\n got %q\nwant %q", c.args, chk, c.want)
		}
		got, err := g.Tool("nina_agenda_unevent", []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if got != c.want {
			t.Errorf("nina_agenda_unevent %s:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
	var deleted []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "delete_event ") {
			id := strings.SplitN(strings.SplitN(c, `"eventId":"`, 2)[1], `"`, 2)[0]
			deleted = append(deleted, id)
		}
	}
	want := "y1_20261215 y1 r1 g1 n1 s1 late y1_20261208 y1"
	if strings.Join(deleted, " ") != want {
		t.Errorf("deleted %q\nwant    %q (CONTROLS: the ask about a series, the event with a guest and the read-only calendar delete nothing)", strings.Join(deleted, " "), want)
	}
}

// TestAnAddressHeardIsCheckedAgainstTheBook: every address she invites, drafts to or shares with is the person's
// contact book's (nina-controller and the user, 2026-12-13: an invite went to two addresses speech recognition had
// misheard, a dot dropped and a sound-alike, 2 and 4 characters off). Invented addresses of the same shapes. One the
// book has, however written or said, goes as the book has it; one close to an entry is asked as "did you mean", with
// no call to Google at all; one the book does not know is refused, and no "confirmed" lets it go (the user,
// 2026-12-13: "If the address is not in her address book, she doesn't send it"). CONTROLS: an address far from every
// entry, or close but on another domain, is never snapped to one; nothing misheard or unknown reaches update_event,
// create_draft or share_file; a book address goes, confirmed or not.
func TestAnAddressHeardIsCheckedAgainstTheBook(t *testing.T) {
	g, f, _ := setup(t)
	f.tools[GmailURL+" create_draft"] = func(map[string]any) (any, error) { return map[string]any{"id": "dr1"}, nil }
	for _, c := range []struct{ name, args, want string }{
		// misheard: a dot dropped and a sound-alike ("erin" heard "aaron"); a dot dropped and a letter put in
		{"google_calendar_invite", `{"event":"dentist","emails":"aaroncooper@example.net"}`,
			`{"choose":{"options":[{"id":"g-`},
		{"google_calendar_invite", `{"event":"dentist","emails":"kitoraf77b@example.net"}`,
			`{"choose":{"options":[{"id":"g-`},
		{"nina_mail_draft", `{"to":"aaroncooper@example.net","body":"Hi"}`, `{"choose":{"options":[{"id":"g-`},
		{"google_doc_share", `{"id":"n1","email":"kitoraf77b@example.net"}`, `{"choose":{"options":[{"id":"g-`},
		// unknown: refused, a yes or not
		{"google_calendar_invite", `{"event":"dentist","emails":"zed.quinn@example.net"}`,
			"no one invited: zed.quinn@example.net isn't in your contacts, so I won't send to it. Add them to your Google contacts first. Nothing was sent."},
		{"google_calendar_invite", `{"event":"dentist","emails":"erin.cooper@other.net"}`, "no one invited: erin.cooper@other.net isn't in your contacts"},
		{"nina_mail_draft", `{"to":"zed.quinn@example.net","subject":"Tea","body":"Hi"}`, "not drafted: zed.quinn@example.net isn't in your contacts"},
		{"google_doc_share", `{"id":"n1","email":"zed.quinn@example.net"}`, "not shared: zed.quinn@example.net isn't in your contacts"},
		{"google_calendar_invite", `{"event":"holiday","emails":"zed.quinn@example.net","confirmed":"zed.quinn@example.net"}`, "no one invited: zed.quinn@example.net isn't in your contacts"},
		{"google_doc_share", `{"id":"n1","email":"zed.quinn@example.net","confirmed":"zed.quinn@example.net"}`, "not shared: zed.quinn@example.net isn't in your contacts"},
		{"nina_mail_draft", `{"to":"zed.quinn@example.net","body":"Hi","confirmed":"zed.quinn@example.net"}`, "not drafted: zed.quinn@example.net isn't in your contacts"},
		// one of the book and one not: nobody invited
		{"google_calendar_invite", `{"event":"holiday","emails":"ana@example.org, zed.quinn@example.net"}`, "no one invited: zed.quinn@example.net isn't in your contacts"},
		// CONTROL: the book's own goes, with confirmed set too
		{"google_calendar_invite", `{"event":"holiday","emails":"team@example.org","confirmed":"team@example.org"}`, "invited to Holiday (2026-12-08): team@example.org"},
		// the book's own, however written or said: as the book has it
		{"google_calendar_invite", `{"event":"holiday","emails":"BO@example.org"}`, "invited to Holiday (2026-12-08): bo@example.org"},
		{"google_calendar_invite", `{"event":"holiday","emails":"ana at example dot org"}`, "invited to Holiday (2026-12-08): ana@example.org"},
		{"google_calendar_invite", `{"event":"holiday","emails":"patrivers@googlemail.com"}`, "invited to Holiday (2026-12-08): pat.rivers@gmail.com"},
		{"nina_mail_draft", `{"to":"Erin.Cooper@example.net","body":"Hi"}`, "drafted in Gmail"},
		// her book read
		{"google_contacts_find", `{"words":"erin"}`, "the person's contacts that answer to \"erin\":\nErin Cooper, erin.cooper@example.net (other contacts)"},
		// a misheard address is never resolved by the find (Pascal, 2026-12-13): the deed's own check asks the person
		{"google_contacts_find", `{"words":"aaroncooper@example.net"}`, "\"aaroncooper@example.net\" is not an address in the person's contacts, as it is. Do not pick a contact"},
		{"google_contacts_find", `{"words":"erin.cooper@example.net"}`, "the person's contacts that answer to \"erin.cooper@example.net\":\nErin Cooper, erin.cooper@example.net"},
		{"google_contacts_find", `{"words":"pat"}`, "the person's contacts that answer to \"pat\":\nPat Rivers, pat.rivers@gmail.com (contacts)"},
		{"google_contacts_find", `{"words":"Zed"}`, `no one in the person's contacts answers to "Zed": she sends to no one outside them`},
	} {
		got, err := g.Tool(c.name, []byte(c.args))
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s %s:\n got %q\nwant %q", c.name, c.args, got, c.want)
		}
		if strings.Contains(c.args, "zed.quinn") && (strings.Contains(got, "Did they mean") || strings.Contains(got, `"choose"`)) {
			t.Errorf("CONTROL: %s: an address far from every entry snapped to one: %q", c.args, got)
		}
	}
	calls := strings.Join(f.calls, "\n")
	for _, line := range f.calls {
		for _, bad := range []string{"aaroncooper", "kitoraf77b", "other.net"} {
			if strings.Contains(line, bad) {
				t.Errorf("CONTROL: a misheard address reached Google: %s", line)
			}
		}
		if strings.Contains(line, "zed.quinn") {
			t.Errorf("CONTROL: an address not in the book reached Google: %s", line)
		}
	}
	if n := strings.Count(calls, "update_event "); n != 4 {
		t.Errorf("%d invitations, want 4 (the book's own):\n%s", n, calls)
	}
	if n := strings.Count(calls, "create_draft "); n != 1 {
		t.Errorf("%d drafts, want 1:\n%s", n, calls)
	}
	if strings.Contains(calls, "share_file ") {
		t.Errorf("CONTROL: a share went to an address not in the book:\n%s", calls)
	}
}

// A near miss is the person's to choose (nina-live core/which.go: a card on her screens): the tool answers choose, an
// option for each contact it could be, whose args are the call's address list with that contact's address put in;
// the call made again with them goes. Two near misses: one card, then the next. CONTROLS: with an address the book
// does not know among them nothing is offered (refused in words); the choose names no address outside the book.
func TestANearMissIsAChoiceOfContacts(t *testing.T) {
	g, f, _ := setup(t)
	got, err := g.Tool("google_calendar_invite", []byte(`{"event":"holiday","emails":"ana@example.org, aaroncooper@example.net"}`))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Choose struct {
			What    string
			Options []struct {
				ID, Label, Detail string
				Args              map[string]string
			}
		}
	}
	if json.Unmarshal([]byte(got), &c) != nil || len(c.Choose.Options) != 1 || !strings.Contains(c.Choose.What, `"aaroncooper@example.net"`) {
		t.Fatalf("the choice: %q", got)
	}
	o := c.Choose.Options[0]
	if o.Label != "Erin Cooper" || o.Detail != "erin.cooper@example.net" || !strings.HasPrefix(o.ID, "g-") ||
		o.Args["emails"] != "ana@example.org, erin.cooper@example.net" {
		t.Fatalf("the option: %+v", o)
	}
	again, _ := json.Marshal(map[string]string{"event": "holiday", "emails": o.Args["emails"]})
	if got, err := g.Tool("google_calendar_invite", again); err != nil || !strings.HasPrefix(got, "invited to Holiday (2026-12-08): ana@example.org, erin.cooper@example.net") {
		t.Fatalf("the call again: %q %v", got, err)
	}
	got, _ = g.Tool("google_calendar_invite", []byte(`{"event":"holiday","emails":"aaroncooper@example.net, kitoraf77b@example.net"}`))
	json.Unmarshal([]byte(got), &c)
	if len(c.Choose.Options) != 1 || c.Choose.Options[0].Args["emails"] != "erin.cooper@example.net, kitoraf77b@example.net" {
		t.Fatalf("two near misses, the first card: %q", got)
	}
	again, _ = json.Marshal(map[string]string{"event": "holiday", "emails": c.Choose.Options[0].Args["emails"]})
	got, _ = g.Tool("google_calendar_invite", again)
	json.Unmarshal([]byte(got), &c)
	if len(c.Choose.Options) != 1 || c.Choose.Options[0].Args["emails"] != "erin.cooper@example.net, kit.ora77b@example.net" {
		t.Fatalf("two near misses, the next card: %q", got)
	}
	if got, _ := g.Tool("google_calendar_invite", []byte(`{"event":"holiday","emails":"aaroncooper@example.net, zed.quinn@example.net"}`)); strings.Contains(got, `"choose"`) ||
		!strings.Contains(got, "zed.quinn@example.net isn't in your contacts") {
		t.Errorf("CONTROL: an unknown among them: %q", got)
	}
	for _, line := range f.calls {
		if strings.Contains(line, "aaroncooper") || strings.Contains(line, "kitoraf77b") || strings.Contains(line, "zed.quinn") {
			t.Errorf("CONTROL: reached Google: %s", line)
		}
	}
}

// Her contacts facility (nina-live app/contacts.go, the People card): the book's entries as JSON, each with an id of
// its own (g-…, no address in it); with no words only the person's favourites (starred in Google Contacts), by name and
// marked so (the user, 2026-12-14: "if contacts from the calendar we display only favorites, and mark them like
// favorite contacts"); a name's entries with words, from the whole book; one read by its id. CONTROLS: a contact in
// another group (myContacts), one in none and an other contact are not listed, but found by name, unmarked; an id it
// never gave reads nothing; two addresses have two ids; an address written otherwise has the same one.
func TestHerContactsFacilityReadsTheBook(t *testing.T) {
	g, _, _ := setup(t)
	all, err := g.Tool("nina_contacts_find", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Entries []struct {
			ID, Name, Mail, Source string
			Favourite              bool
		}
	}
	if err := json.Unmarshal([]byte(all), &got); err != nil {
		t.Fatalf("%v: %s", err, all)
	}
	var names []string
	ids := map[string]bool{}
	for _, e := range got.Entries {
		names = append(names, e.Name+" "+e.Mail+" "+strconv.FormatBool(e.Favourite))
		if !strings.HasPrefix(e.ID, "g-") || len(e.ID) != 12 || strings.Contains(e.ID, "@") || ids[e.ID] {
			t.Errorf("an entry's id: %+v", e)
		}
		ids[e.ID] = true
	}
	if strings.Join(names, "|") != "Ana Example ana@example.org true|Pat Rivers pat.rivers@gmail.com true" {
		t.Errorf("the person's favourites by name, marked: %v", names)
	}
	erin, _ := g.Tool("nina_contacts_find", []byte(`{"words":"erin"}`))
	if strings.Count(erin, `"id"`) != 1 || !strings.Contains(erin, `"name":"Erin Cooper","mail":"erin.cooper@example.net"`) || strings.Contains(erin, "favourite") {
		t.Errorf("CONTROL: a name's entries, from the whole book (an other contact, not a favourite): %s", erin)
	}
	if bo, _ := g.Tool("nina_contacts_find", []byte(`{"words":"bo"}`)); !strings.Contains(bo, `"name":"Bo Example"`) || strings.Contains(bo, "favourite") {
		t.Errorf("CONTROL: a contact in another group is found by name, not a favourite: %s", bo)
	}
	if ana, _ := g.Tool("nina_contacts_find", []byte(`{"words":"ana"}`)); !strings.Contains(ana, `"mail":"ana@example.org","source":"contacts","favourite":true`) {
		t.Errorf("a favourite found by name is marked: %s", ana)
	}
	id := erin[strings.Index(erin, `"id":"`)+6:]
	id = id[:strings.Index(id, `"`)]
	if one, err := g.Tool("nina_contacts_read", []byte(`{"id":"`+id+`"}`)); err != nil || !strings.Contains(one, `"mail":"erin.cooper@example.net"`) {
		t.Errorf("read by its id: %s %v", one, err)
	}
	if _, err := g.Tool("nina_contacts_read", []byte(`{"id":"g-0000000000"}`)); err == nil {
		t.Error("CONTROL: an id it never gave read something")
	}
	if contactID(Contact{Address: "Erin.Cooper@Example.net"}) != id || contactID(Contact{Address: "ana@example.org"}) == id {
		t.Error("CONTROL: an id is its address's, as the book compares them")
	}
}

// Her Tasks panel's tools (nina-live docs/design/google-panels.md): the lists and a list's open tasks as JSON (its
// config's list the default), a typed task added, a tick completing one open task by its id. CONTROLS: an id not open
// on that list is refused and nothing completed; no title, nothing added.
func TestHerTasksPanelsTools(t *testing.T) {
	g, f, _ := setup(t)
	out, err := g.Tool("nina_tasks_read", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"list":"L2","lists":[{"id":"L1","title":"My Tasks"},{"id":"L2","title":"Groceries"}],"items":[{"id":"t1","title":"milk","due":"2026-12-06","done":false},{"id":"t2","title":"bread","due":"2026-12-07","done":false}]}`; out != want {
		t.Errorf("read:\n got %s\nwant %s", out, want)
	}
	if out, _ := g.Tool("nina_tasks_read", []byte(`{"list":"L1"}`)); !strings.Contains(out, `"list":"L1"`) || !strings.Contains(out, `"items":[]`) {
		t.Errorf("another list: %s", out)
	}
	if _, err := g.Tool("nina_task_add", []byte(`{"list":"L2","title":"eggs"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Tool("nina_task_done", []byte(`{"list":"L2","id":"t2"}`)); err != nil {
		t.Fatal(err)
	}
	n := len(f.calls)
	if _, err := g.Tool("nina_task_done", []byte(`{"list":"L2","id":"t9"}`)); err == nil {
		t.Error("CONTROL: an id not open on the list was completed")
	}
	if _, err := g.Tool("nina_task_add", []byte(`{"list":"L2","title":" "}`)); err == nil {
		t.Error("CONTROL: a task without a title was added")
	}
	calls := strings.Join(f.calls, "\n")
	if !strings.Contains(calls, `create_task {"title":"eggs","taskListId":"L2"`) || !strings.Contains(calls, `complete_task {"taskId":"t2"}`) {
		t.Errorf("calls:\n%s", calls)
	}
	for _, c := range f.calls[n:] {
		if strings.HasPrefix(c, "complete_task") || strings.HasPrefix(c, "create_task") {
			t.Errorf("CONTROL: %s", c)
		}
	}
}

// Her calendar's name under her Calendar panel, as Google's embed heads it (the user, 2026-12-18: "show her name"): the
// name given the calendar; a calendar named only by its address, the account's own name. CONTROL: neither read, "Google
// Calendar", and read again the next time.
func TestHerCalendarsNameIsGoogles(t *testing.T) {
	cal, me := `{"id":"pero@example.org","summary":"Invented Pero"}`, `{"names":[{"displayName":"Invented Owner"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/calapi/users/me/calendarList/primary":
			w.Write([]byte(cal))
		case "/people/people/me":
			w.Write([]byte(me))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, c := range []struct{ cal, me, want string }{
		{`{"id":"pero@example.org","summary":"Invented Pero"}`, me, "Invented Pero"},
		{`{"id":"pero@example.org","summary":"pero@example.org","summaryOverride":"Invented Home"}`, me, "Invented Home"},
		{`{"id":"pero@example.org","summary":"pero@example.org"}`, me, "Invented Owner"},
		{`{"id":"pero@example.org","summary":"pero@example.org"}`, `{}`, "Google Calendar"},
	} {
		g, _, _ := setup(t)
		g.CalendarAPI, g.PeopleURL = srv.URL+"/calapi", srv.URL+"/people"
		cal, me = c.cal, c.me
		if got := g.CalendarName(); got != c.want {
			t.Errorf("%s / %s: %q, want %q", c.cal, c.me, got, c.want)
		}
		if c.want == "Google Calendar" {
			me = `{"names":[{"displayName":"Invented Later"}]}`
			if got := g.CalendarName(); got != "Invented Later" {
				t.Errorf("CONTROL: not read again: %q", got)
			}
		}
	}
}

// A name where an address goes is the person's to choose among the addresses the book has for it (a pick: nina-live
// core/pick.go asks her rules): a choose that says pick by_mail, each option the call's list with one address in the
// name's place; one address is a pick of one, no one a pick of none. CONTROLS: nothing is drafted, invited or shared
// before the choice; an address said aloud ("ana at example dot org") is an address, not a name.
func TestANameIsAPickOfTheirAddresses(t *testing.T) {
	g, f, _ := setup(t)
	drafted := 0
	f.tools[GmailURL+" create_draft"] = func(map[string]any) (any, error) { drafted++; return map[string]any{"id": "dr1"}, nil }
	type pick struct {
		Choose struct {
			What    string
			Pick    struct{ Channel, Subject string }
			Options []struct {
				ID, Label, Detail string
				Args              map[string]string
			}
		}
	}
	of := func(name, args string) pick {
		t.Helper()
		got, err := g.Tool(name, []byte(args))
		var p pick
		if err != nil || json.Unmarshal([]byte(got), &p) != nil || p.Choose.Pick.Channel != "by_mail" || p.Choose.Pick.Subject != "person" {
			t.Fatalf("%s %s: not a pick: %q %v", name, args, got, err)
		}
		return p
	}
	if p := of("nina_mail_draft", `{"to":"Example","body":"Hi"}`); len(p.Choose.Options) != 2 || p.Choose.Options[0].Args["to"] == p.Choose.Options[1].Args["to"] ||
		!strings.Contains(p.Choose.What, "which address of Example") {
		t.Errorf("several: %+v", p)
	}
	if p := of("google_calendar_invite", `{"event":"dentist","emails":"bo@example.org, Pat"}`); len(p.Choose.Options) != 1 ||
		p.Choose.Options[0].Args["emails"] != "bo@example.org, pat.rivers@gmail.com" {
		t.Errorf("one, in a list: %+v", p)
	}
	if p := of("google_doc_share", `{"id":"n1","email":"Zed"}`); len(p.Choose.Options) != 0 {
		t.Errorf("no one: %+v", p)
	}
	if drafted != 0 || strings.Contains(strings.Join(f.calls, "\n"), "share_file") || strings.Contains(strings.Join(f.calls, "\n"), "patch") {
		t.Errorf("CONTROL: done before the choice: drafted %d, %v", drafted, f.calls)
	}
	if got, err := g.Tool("google_calendar_invite", []byte(`{"event":"holiday","emails":"ana at example dot org"}`)); err != nil || !strings.HasPrefix(got, "invited to Holiday") {
		t.Errorf("CONTROL: an address said aloud: %q %v", got, err)
	}
}

// Her lines never carry Google's error (her screens show them: the user, 2026-12-18, "we don't need API error in the
// user interface"): a read that failed is "not read just now", its error in her log. CONTROL: a read that works is
// told as before.
func TestHerLinesCarryNoGoogleError(t *testing.T) {
	g, f, _ := setup(t)
	f.tools[CalendarURL+" list_events"] = func(map[string]any) (any, error) {
		return nil, errors.New("Post: dial tcp: lookup calendarmcp.googleapis.com: no such host")
	}
	var cal string
	for _, l := range g.Lines() {
		if l[0] == "google_calendar" {
			cal = l[1]
		}
		if strings.Contains(l[1], "no such host") || strings.Contains(l[1], "dial tcp") {
			t.Errorf("Google's error in her line: %q", l[1])
		}
	}
	if cal != "calendar: not read just now" {
		t.Errorf("the calendar's line: %q", cal)
	}
	if !strings.Contains(strings.Join(f.logs, "\n"), "no such host") {
		t.Errorf("the error not in her log: %v", f.logs)
	}
}
