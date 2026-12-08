package google

// The person's own Google Cloud projects for Nina (PROTOTYPE, s-5621d2ba "gemini-without-paste"): with a sign-in that
// allows Google Cloud (cloud-platform), her setup makes two projects in the person's account, one for her voice
// (Gemini Live) and one for her tasks and search (Gemini Flash, and the Workspace APIs the person chose: their quota
// there, never Nina's sign-in project's), and a Gemini key in each, restricted to generativelanguage.googleapis.com.
// A second run finds them again by their label (nina=voice, nina=tasks) and the keys by their names: nothing is made
// twice.
//
//	cloudresourcemanager  GET  v3/projects:search?query=labels.nina:ROLE   (active ones)
//	cloudresourcemanager  POST v3/projects {projectId, displayName, labels} → an operation, polled: the project
//	then KeyMaker: Enable, Key (apikey.go)

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// APIError is a Google API's refusal: its code, status, message and reason (ErrorInfo), and a precondition's
// violations' types (a project's terms of service not accepted: "TOS").
type APIError struct {
	Method, URL     string
	Code            int
	Status, Message string
	Reason          string
	Violations      []string
	call            string // the HTTP status line, for Client's calls (their error said as it always was)
}

func (e *APIError) Error() string {
	if e.call != "" { // a Calendar, Tasks or Photos call's (Client.call)
		return fmt.Sprintf("google: %s %s: %s %s", e.Method, e.URL, e.call, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("%s %s: %d %s: %s", e.Method, e.URL, e.Code, e.Status, e.Message)
	}
	return fmt.Sprintf("%s %s: %d", e.Method, e.URL, e.Code)
}

func apiError(method, u string, code int, b []byte) error {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Details []struct {
				Reason     string `json:"reason"`
				Violations []struct {
					Type string `json:"type"`
				} `json:"violations"`
			} `json:"details"`
		} `json:"error"`
	}
	json.Unmarshal(b, &e)
	out := &APIError{Method: method, URL: strings.SplitN(u, "?", 2)[0], Code: code, Status: e.Error.Status, Message: e.Error.Message}
	for _, d := range e.Error.Details {
		if d.Reason != "" && out.Reason == "" {
			out.Reason = d.Reason
		}
		for _, v := range d.Violations {
			out.Violations = append(out.Violations, v.Type)
		}
	}
	return out
}

// TermsNotAccepted: Google refused because the account has not accepted Google Cloud's terms of service yet (an
// account that never opened the console): the person accepts them on https://console.cloud.google.com/, then again.
func TermsNotAccepted(err error) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	for _, v := range e.Violations {
		if v == "TOS" {
			return true
		}
	}
	m := strings.ToLower(e.Message)
	return strings.Contains(m, "terms of service") || strings.Contains(m, "terms of use")
}

// UserProjectRefused: Google refused x-goog-user-project's project as the call's quota project: a project just made,
// whose owner's serviceusage.services.use has not propagated yet ("Caller does not have required permission to use
// project X … Propagation of the new permission may take a few minutes"), or whose Service Usage API is not on.
func UserProjectRefused(err error) bool {
	var e *APIError
	if !errors.As(err, &e) || e.Code != 403 {
		return false
	}
	return strings.Contains(e.Message, "serviceusage.services.use") || e.Reason == "USER_PROJECT_DENIED" ||
		(e.Reason == "SERVICE_DISABLED" && strings.Contains(e.Message, "serviceusage"))
}

func reasonOf(err error) string {
	var e *APIError
	if errors.As(err, &e) {
		if e.Reason != "" {
			return e.Reason
		}
		return e.Status
	}
	return err.Error()
}

// Settle: the waits before each try again of a call that depends on what was just made (a project, its APIs, a key):
// three retries, 2 s, 5 s, 10 s (nina-live setup.Settle; the maintainer, 2026-12-08). Each operation is polled to done
// first: what is left is Google's propagation of the new project's owner and of the service's state, seen live at 1
// to 3 s (2026-12-05), "a few minutes" in Google's words at worst: past these the step says what is not ready yet,
// and Check runs it again (nothing made twice: her projects remembered, her keys found by their names).
var Settle = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

// Refused: a refusal waiting does not change (said at once): the terms not accepted, the sign-in (401, a scope not
// granted, consent withdrawn), billing, a quota spent (not a per-minute rate), a bad request.
func Refused(err error) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	if TermsNotAccepted(err) {
		return true
	}
	switch e.Reason {
	case "ACCESS_TOKEN_SCOPE_INSUFFICIENT", "BILLING_DISABLED", "ACCESS_TOKEN_EXPIRED", "CREDENTIALS_MISSING":
		return true
	}
	m := strings.ToLower(e.Message)
	switch {
	case e.Code == 401, strings.Contains(m, "insufficient authentication scopes"), strings.Contains(m, "billing"),
		strings.Contains(m, "consent"):
		return true
	case e.Code == 429 || e.Status == "RESOURCE_EXHAUSTED":
		return e.Reason != "RATE_LIMIT_EXCEEDED" && !strings.Contains(m, "per minute") && !strings.Contains(m, "rate")
	case e.Code == 400:
		return e.Reason != "API_KEY_INVALID"
	}
	return false
}

// Settling: a refusal Google gives while what was just made settles (403 a project's owner or a service not
// everywhere yet, SERVICE_DISABLED, 404 not seen yet; a per-minute rate; 5xx): worth another try a little later.
func Settling(err error) bool {
	var e *APIError
	if !errors.As(err, &e) || Refused(err) {
		return false
	}
	return e.Code == 403 || e.Code == 404 || e.Code == 429 || e.Code >= 500
}

// Sleeper waits d, or less when ctx ends first (its error then).
type Sleeper func(ctx context.Context, d time.Duration) error

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retry calls f; while it fails Settling, it waits each of k.Waits (nil: Settle) and calls it again: three retries
// at most. A real refusal is returned at once.
func (k *KeyMaker) retry(ctx context.Context, what string, f func() error) error {
	waits, sl := k.Waits, k.Sleep
	if waits == nil {
		waits = Settle
	}
	if sl == nil {
		sl = sleep
	}
	err := f()
	for _, w := range waits {
		if err == nil || !Settling(err) {
			return err
		}
		if k.Logf != nil {
			k.Logf("google: %s not ready yet (%s): again in %v", what, reasonOf(err), w)
		}
		if e := sl(ctx, w); e != nil {
			return err
		}
		err = f()
	}
	return err
}

// Project is one of the person's Google Cloud projects.
type Project struct {
	Name        string            `json:"name"` // projects/NUMBER
	ProjectID   string            `json:"projectId"`
	DisplayName string            `json:"displayName"`
	State       string            `json:"state"`
	Labels      map[string]string `json:"labels"`
	CreateTime  string            `json:"createTime"` // RFC 3339: the oldest of several is hers
}

// Label is the label her projects carry (nina: voice, nina: tasks).
const Label = "nina"

// FindProjects are the person's active projects labelled nina=role. Resource Manager's search is eventually
// consistent: a project made seconds ago may not be in it yet (live, 2026-12-05: a duplicate made): the one made is
// remembered by her setup and asked for by id first (EnsureProject).
func (k *KeyMaker) FindProjects(ctx context.Context, role string) ([]Project, error) {
	var r struct {
		Projects []Project `json:"projects"`
	}
	u := k.base("cloudresourcemanager") + "/v3/projects:search?query=" + url.QueryEscape("labels."+Label+":"+role)
	if err := k.do(ctx, "GET", u, nil, &r); err != nil {
		return nil, err
	}
	var out []Project
	for _, p := range r.Projects {
		if (p.State == "" || p.State == "ACTIVE") && p.Labels[Label] == role {
			out = append(out, p)
		}
	}
	return out, nil
}

// GetProject is a project by its id (nil: not there, not hers, or being deleted).
func (k *KeyMaker) GetProject(ctx context.Context, id string) (*Project, error) {
	p, err := k.getProject(ctx, id)
	var e *APIError
	if errors.As(err, &e) && (e.Code == 403 || e.Code == 404) {
		return nil, nil
	}
	return p, err
}

// getProject: GetProject with Google's refusal kept (403, 404: not seen, not hers or not there); nil: not active
func (k *KeyMaker) getProject(ctx context.Context, id string) (*Project, error) {
	var p Project
	if err := k.do(ctx, "GET", k.base("cloudresourcemanager")+"/v3/projects/"+url.PathEscape(id), nil, &p); err != nil {
		return nil, err
	}
	if p.State != "" && p.State != "ACTIVE" {
		return nil, nil
	}
	if p.ProjectID == "" {
		p.ProjectID = id
	}
	return &p, nil
}

// ValidDisplayName: Google takes a project's display name of letters, digits, spaces and hyphens here (live: "Nina
// (voice)" refused, "display name contains invalid characters"), 4 to 30 of them.
func ValidDisplayName(name string) bool {
	if len(name) < 4 || len(name) > 30 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ' ' || c == '-') {
			return false
		}
	}
	return true
}

// CreateProject makes a project nina-ROLE-XXXXXX labelled nina=role (an id taken: another), its operation polled.
func (k *KeyMaker) CreateProject(ctx context.Context, role, display string) (Project, error) {
	if !ValidDisplayName(display) {
		return Project{}, fmt.Errorf("the display name %q: only letters, digits, spaces and hyphens (4 to 30)", display)
	}
	var err error
	for try := 0; try < 3; try++ {
		b := make([]byte, 3)
		rand.Read(b)
		id := "nina-" + role + "-" + hex.EncodeToString(b)
		var op operation
		err = k.do(ctx, "POST", k.base("cloudresourcemanager")+"/v3/projects",
			map[string]any{"projectId": id, "displayName": display, "labels": map[string]string{Label: role}}, &op)
		var e *APIError
		if errors.As(err, &e) && e.Code == 409 { // ALREADY_EXISTS: somebody's id
			continue
		}
		if err != nil {
			return Project{}, err
		}
		// made from here on: its id returned even on a failure further on (her setup remembers it: Check asks for it
		// by id, never makes a second one)
		made := Project{ProjectID: id, DisplayName: display, Labels: map[string]string{Label: role}}
		if err := k.retry(ctx, "the project "+id+"'s creation", func() (err error) {
			op, err = k.wait(ctx, "cloudresourcemanager", "v3", op)
			return err
		}); err != nil {
			return made, err
		}
		var p Project
		json.Unmarshal(op.Response, &p)
		if p.ProjectID == "" {
			p.ProjectID = id
		}
		// done, but not yet everywhere: the steps after it (its APIs, its keys) wait until Google shows it to its owner
		if err := k.retry(ctx, "the project "+id, func() error {
			_, err := k.getProject(ctx, id)
			return err
		}); err != nil && k.Logf != nil {
			k.Logf("google: the project %s is made but not seen yet (%s): its next steps wait in turn", id, reasonOf(err))
		}
		return p, nil
	}
	return Project{}, err
}

// EnsureProject is the person's project for role: the one remembered (known: its id, kept by her setup) if it is
// still there; else the one found by its label (several: the one that has her key keyName already, else the oldest);
// else a new one. made: it was made now.
func (k *KeyMaker) EnsureProject(ctx context.Context, role, display, known, keyName string) (p Project, made bool, err error) {
	if known != "" {
		// a project remembered may be one made a moment ago, not seen yet (403, 404): asked again before it is called
		// gone (gone too early, the lagging search would make a second one)
		var got *Project
		err := k.retry(ctx, "the project "+known, func() (err error) {
			got, err = k.getProject(ctx, known)
			return err
		})
		var e *APIError
		if err != nil && !(errors.As(err, &e) && (e.Code == 403 || e.Code == 404)) {
			return Project{}, false, err
		}
		if got != nil {
			return *got, false, nil
		}
		if k.Logf != nil {
			k.Logf("google: the %s project remembered (%s) is gone: looked for by its label", role, known)
		}
	}
	found, err := k.FindProjects(ctx, role)
	if err != nil {
		return Project{}, false, err
	}
	switch len(found) {
	case 0:
		n, err := k.CreateProject(ctx, role, display)
		return n, n.ProjectID != "", err // made, even when a step after its creation failed
	case 1:
		return found[0], false, nil
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].CreateTime < found[j].CreateTime })
	for _, c := range found {
		if (&KeyMaker{HTTP: k.HTTP, Token: k.Token, Project: c.ProjectID, Poll: k.Poll, Base: k.Base, Waits: k.Waits, Sleep: k.Sleep, Logf: k.Logf}).hasKey(ctx, keyName) {
			return c, false, nil
		}
	}
	return found[0], false, nil
}

// hasKey: the project has a key named name (any refusal: no)
func (k *KeyMaker) hasKey(ctx context.Context, name string) bool {
	var list struct {
		Keys []struct {
			DisplayName string `json:"displayName"`
		} `json:"keys"`
	}
	if k.do(ctx, "GET", k.base("apikeys")+"/v2/projects/"+k.Project+"/locations/global/keys", nil, &list) != nil {
		return false
	}
	for _, x := range list.Keys {
		if x.DisplayName == name {
			return true
		}
	}
	return false
}

// Gemini is the Gemini API's service.
const Gemini = "generativelanguage.googleapis.com"

// Provision makes (or finds) her two projects and their keys.
type Provision struct {
	Token string
	HTTP  *http.Client
	Poll  time.Duration
	Base  map[string]string
	// Waits, Sleep: KeyMaker's (nil: Settle, a real sleep)
	Waits []time.Duration
	Sleep Sleeper
	// TasksAPIs: what the tasks project enables beyond Gemini (the Workspace APIs the person chose: their quota there)
	TasksAPIs []string
	// YouTube: a YouTube Data API key too, in the tasks project
	YouTube bool
	// NoVoice: no voice project and key (her voice not wanted: her tasks' project and key alone)
	NoVoice bool
	// Progress: each step as it begins (her screens, her narration)
	Progress func(step string)
	// Known: the projects her setup made or found before (role → id): asked for first. Remember: each one as soon as
	// it is made or found (kept by her setup: a later run, or this one failing further on, finds it again)
	Known    map[string]string
	Remember func(role, id string)
	// Logf: what was done differently (a call without x-goog-user-project, a remembered project gone)
	Logf func(format string, args ...any)
}

// Provisioned is what Provision made or found (the keys: secrets, never logged).
type Provisioned struct {
	VoiceProject, TasksProject     string // their ids
	Made                           []string
	VoiceKey, TasksKey, YouTubeKey string
}

// Key names in the projects (found again by them).
const (
	VoiceKeyName   = "Nina (voice)"
	TasksKeyName   = "Nina (tasks)"
	YouTubeKeyName = "Nina (YouTube)"
)

// Run makes the projects (or finds them), enables their APIs, and makes (or finds) the keys.
func (p *Provision) Run(ctx context.Context) (Provisioned, error) {
	var out Provisioned
	say := func(s string) {
		if p.Progress != nil {
			p.Progress(s)
		}
	}
	km := func(project string) *KeyMaker {
		return &KeyMaker{HTTP: p.HTTP, Token: p.Token, Project: project, Poll: p.Poll, Base: p.Base, Waits: p.Waits, Sleep: p.Sleep, Logf: p.Logf}
	}
	none := km("")
	var voice *Project
	if !p.NoVoice {
		say("finding or making the voice project")
		v, made, err := none.EnsureProject(ctx, "voice", "Nina voice", p.Known["voice"], VoiceKeyName)
		if p.Remember != nil && v.ProjectID != "" { // even when a step after its creation failed: Check finds it by id
			p.Remember("voice", v.ProjectID)
		}
		if err != nil {
			return out, fmt.Errorf("the voice project: %w", err)
		}
		if made {
			out.Made = append(out.Made, v.ProjectID)
		}
		out.VoiceProject, voice = v.ProjectID, &v
	}
	say("finding or making the tasks project")
	tasks, made, err := none.EnsureProject(ctx, "tasks", "Nina tasks", p.Known["tasks"], TasksKeyName)
	if p.Remember != nil && tasks.ProjectID != "" {
		p.Remember("tasks", tasks.ProjectID)
	}
	if err != nil {
		return out, fmt.Errorf("the tasks project: %w", err)
	}
	if made {
		out.Made = append(out.Made, tasks.ProjectID)
	}
	out.TasksProject = tasks.ProjectID

	if voice != nil {
		say("enabling Gemini in the voice project")
		v := km(voice.ProjectID)
		if err := v.Enable(ctx, Gemini, "apikeys.googleapis.com"); err != nil {
			return out, fmt.Errorf("the voice project's APIs: %w", err)
		}
		say("making the voice key")
		if out.VoiceKey, err = v.Key(ctx, VoiceKeyName, Gemini); err != nil {
			return out, fmt.Errorf("the voice key: %w", err)
		}
	}
	say("enabling Gemini and your services in the tasks project")
	t := km(tasks.ProjectID)
	apis := append([]string{Gemini, "apikeys.googleapis.com"}, p.TasksAPIs...)
	if p.YouTube {
		apis = append(apis, "youtube.googleapis.com")
	}
	if err := t.Enable(ctx, dedup(apis)...); err != nil {
		return out, fmt.Errorf("the tasks project's APIs: %w", err)
	}
	say("making the tasks key")
	if out.TasksKey, err = t.Key(ctx, TasksKeyName, Gemini); err != nil {
		return out, fmt.Errorf("the tasks key: %w", err)
	}
	if p.YouTube {
		say("making the YouTube key")
		if out.YouTubeKey, err = t.Key(ctx, YouTubeKeyName, "youtube.googleapis.com"); err != nil {
			return out, fmt.Errorf("the YouTube key: %w", err)
		}
	}
	return out, nil
}

func dedup(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
