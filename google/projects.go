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
}

func (e *APIError) Error() string {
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

// transient: a refusal worth another try a little later (a project or an API just made is not everywhere yet)
func transient(err error) bool {
	var e *APIError
	if !errors.As(err, &e) || TermsNotAccepted(err) {
		return false
	}
	return e.Code == 403 || e.Code == 404 || e.Code == 429 || e.Code >= 500
}

// retry calls f until it works, fails for good, or RetryFor is over.
func (k *KeyMaker) retry(ctx context.Context, f func() error) error {
	until := k.RetryFor
	if until == 0 {
		until = 90 * time.Second
	}
	deadline := time.Now().Add(until)
	wait := k.Poll
	if wait == 0 {
		wait = 2 * time.Second
	}
	for {
		err := f()
		if err == nil || !transient(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if wait < 10*time.Second && k.Poll == 0 {
			wait *= 2
		}
	}
}

// Project is one of the person's Google Cloud projects.
type Project struct {
	Name        string            `json:"name"` // projects/NUMBER
	ProjectID   string            `json:"projectId"`
	DisplayName string            `json:"displayName"`
	State       string            `json:"state"`
	Labels      map[string]string `json:"labels"`
}

// Label is the label her projects carry (nina: voice, nina: tasks).
const Label = "nina"

// FindProject is the person's active project labelled nina=role (nil: none).
func (k *KeyMaker) FindProject(ctx context.Context, role string) (*Project, error) {
	var r struct {
		Projects []Project `json:"projects"`
	}
	u := k.base("cloudresourcemanager") + "/v3/projects:search?query=" + url.QueryEscape("labels."+Label+":"+role)
	if err := k.do(ctx, "GET", u, nil, &r); err != nil {
		return nil, err
	}
	for _, p := range r.Projects {
		if (p.State == "" || p.State == "ACTIVE") && p.Labels[Label] == role {
			return &p, nil
		}
	}
	return nil, nil
}

// CreateProject makes a project nina-ROLE-XXXXXX labelled nina=role (an id taken: another), its operation polled.
func (k *KeyMaker) CreateProject(ctx context.Context, role, display string) (Project, error) {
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
		if op, err = k.wait(ctx, "cloudresourcemanager", "v3", op); err != nil {
			return Project{}, err
		}
		var p Project
		json.Unmarshal(op.Response, &p)
		if p.ProjectID == "" {
			p.ProjectID = id
		}
		return p, nil
	}
	return Project{}, err
}

// EnsureProject is the person's project for role: the one found by its label, else a new one.
func (k *KeyMaker) EnsureProject(ctx context.Context, role, display string) (Project, bool, error) {
	p, err := k.FindProject(ctx, role)
	if err != nil {
		return Project{}, false, err
	}
	if p != nil {
		return *p, false, nil
	}
	n, err := k.CreateProject(ctx, role, display)
	return n, true, err
}

// Gemini is the Gemini API's service.
const Gemini = "generativelanguage.googleapis.com"

// Provision makes (or finds) her two projects and their keys.
type Provision struct {
	Token string
	HTTP  *http.Client
	Poll  time.Duration
	Base  map[string]string
	// RetryFor: KeyMaker's (0: 90 s)
	RetryFor time.Duration
	// TasksAPIs: what the tasks project enables beyond Gemini (the Workspace APIs the person chose: their quota there)
	TasksAPIs []string
	// YouTube: a YouTube Data API key too, in the tasks project
	YouTube bool
	// Progress: each step as it begins (her screens, her narration)
	Progress func(step string)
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
		return &KeyMaker{HTTP: p.HTTP, Token: p.Token, Project: project, Poll: p.Poll, Base: p.Base, RetryFor: p.RetryFor}
	}
	none := km("")
	say("finding or making the voice project")
	voice, made, err := none.EnsureProject(ctx, "voice", "Nina voice")
	if err != nil {
		return out, fmt.Errorf("the voice project: %w", err)
	}
	if made {
		out.Made = append(out.Made, voice.ProjectID)
	}
	out.VoiceProject = voice.ProjectID
	say("finding or making the tasks project")
	tasks, made, err := none.EnsureProject(ctx, "tasks", "Nina tasks")
	if err != nil {
		return out, fmt.Errorf("the tasks project: %w", err)
	}
	if made {
		out.Made = append(out.Made, tasks.ProjectID)
	}
	out.TasksProject = tasks.ProjectID

	say("enabling Gemini in the voice project")
	v := km(voice.ProjectID)
	if err := v.Enable(ctx, Gemini, "apikeys.googleapis.com"); err != nil {
		return out, fmt.Errorf("the voice project's APIs: %w", err)
	}
	say("making the voice key")
	if out.VoiceKey, err = v.Key(ctx, VoiceKeyName, Gemini); err != nil {
		return out, fmt.Errorf("the voice key: %w", err)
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
