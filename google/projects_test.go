package google

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCloud is Google Cloud as her setup's cloud step sees it: Resource Manager's projects (searched by label, made by
// an operation), Service Usage's batchEnable, API Keys' keys (made by an operation). PROTOTYPE s-5621d2ba.
type fakeCloud struct {
	mu        sync.Mutex
	projects  map[string]Project           // by id
	keys      map[string]map[string]string // project id → key name → key string
	enabled   map[string][]string          // project id → services
	creates   int
	taken     int             // the next creates refused as ALREADY_EXISTS
	tos       bool            // the account has not accepted the terms of service
	denyUP    map[string]bool // projects whose own Service Usage call refuses them as the user project (once)
	flaky     map[string]int  // project id → API Keys calls refused as SERVICE_DISABLED first
	userProj  []string        // the x-goog-user-project of each call
	opPolls   int
	keyString func(project, name string) string
}

func newFakeCloud() *fakeCloud {
	return &fakeCloud{projects: map[string]Project{}, keys: map[string]map[string]string{}, enabled: map[string][]string{},
		denyUP: map[string]bool{}, flaky: map[string]int{},
		keyString: func(p, n string) string { return "AIza-" + p + "-" + strings.ToLower(strings.Fields(n)[1]) }}
}

func (f *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"who"}}`)
		return
	}
	up := r.Header.Get("x-goog-user-project")
	f.userProj = append(f.userProj, up)
	p := r.URL.Path
	fail := func(code int, status, msg, extra string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"error":{"code":%d,"status":%q,"message":%q%s}}`, code, status, msg, extra)
	}
	switch {
	case r.Method == "GET" && p == "/v3/projects:search":
		q := r.URL.Query().Get("query") // labels.nina:ROLE
		role := strings.TrimPrefix(q, "labels.nina:")
		var out []Project
		for _, pr := range f.projects {
			if pr.Labels["nina"] == role {
				out = append(out, pr)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"projects": out})
	case r.Method == "POST" && p == "/v3/projects":
		if f.tos {
			fail(400, "FAILED_PRECONDITION", "Callers must accept Terms of Service", `,"details":[{"@type":"type.googleapis.com/google.rpc.PreconditionFailure","violations":[{"type":"TOS","subject":"x"}]}]`)
			return
		}
		var b Project
		json.NewDecoder(r.Body).Decode(&b)
		if f.taken > 0 {
			f.taken--
			fail(409, "ALREADY_EXISTS", "Requested entity already exists", "")
			return
		}
		f.creates++
		b.Name, b.State = fmt.Sprintf("projects/%d", 1000+f.creates), "ACTIVE"
		f.projects[b.ProjectID] = b
		fmt.Fprintf(w, `{"name":"operations/cp.%s","done":false}`, b.ProjectID)
	case r.Method == "GET" && strings.HasPrefix(p, "/v3/operations/cp."):
		f.opPolls++
		id := strings.TrimPrefix(p, "/v3/operations/cp.")
		b, _ := json.Marshal(f.projects[id])
		fmt.Fprintf(w, `{"name":"operations/cp.%s","done":true,"response":%s}`, id, b)
	case r.Method == "POST" && strings.HasPrefix(p, "/v1/projects/") && strings.HasSuffix(p, "/services:batchEnable"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/v1/projects/"), "/services:batchEnable")
		if f.denyUP[id] && up != "" {
			fail(403, "PERMISSION_DENIED", "Service Usage API has not been used in project "+id+" (serviceusage.googleapis.com)",
				`,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED"}]`)
			return
		}
		var b struct{ ServiceIds []string }
		json.NewDecoder(r.Body).Decode(&b)
		f.enabled[id] = append(f.enabled[id], b.ServiceIds...)
		w.Write([]byte(`{"name":"operations/noop.DONE_OPERATION"}`))
	case strings.HasPrefix(p, "/v2/projects/") && strings.HasSuffix(p, "/locations/global/keys"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/v2/projects/"), "/locations/global/keys")
		if f.flaky[id] > 0 {
			f.flaky[id]--
			fail(403, "PERMISSION_DENIED", "API Keys API has not been used in project "+id+" before or it is disabled",
				`,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED"}]`)
			return
		}
		if r.Method == "GET" {
			var out []map[string]any
			for n := range f.keys[id] {
				out = append(out, map[string]any{"name": "projects/" + id + "/locations/global/keys/" + strings.ReplaceAll(n, " ", "_"), "displayName": n})
			}
			json.NewEncoder(w).Encode(map[string]any{"keys": out})
			return
		}
		var b struct {
			DisplayName  string
			Restrictions struct {
				APITargets []struct{ Service string } `json:"apiTargets"`
			}
		}
		json.NewDecoder(r.Body).Decode(&b)
		if len(b.Restrictions.APITargets) != 1 {
			fail(400, "INVALID_ARGUMENT", "unrestricted", "")
			return
		}
		if f.keys[id] == nil {
			f.keys[id] = map[string]string{}
		}
		k := f.keyString(id, b.DisplayName)
		f.keys[id][b.DisplayName] = k + "@" + b.Restrictions.APITargets[0].Service
		fmt.Fprintf(w, `{"name":"operations/akmf.%s","done":true,"response":{"keyString":%q}}`, id, k)
	case r.Method == "GET" && strings.HasSuffix(p, "/keyString"):
		parts := strings.Split(p, "/") // /v2/projects/ID/locations/global/keys/NAME/keyString
		id, name := parts[3], strings.ReplaceAll(parts[7], "_", " ")
		k, _, _ := strings.Cut(f.keys[id][name], "@")
		fmt.Fprintf(w, `{"keyString":%q}`, k)
	default:
		fail(404, "NOT_FOUND", "no "+r.Method+" "+p, "")
	}
}

// PROTOTYPE (s-5621d2ba). Her two projects made in the person's account (an id already taken: another; their
// operations polled), Gemini and the chosen APIs enabled (a new project that cannot carry its own Service Usage call:
// the call again without x-goog-user-project), a key in each restricted to Gemini (API Keys not ready at once: tried
// again), YouTube's in the tasks project. A second run finds the projects by their label and the keys by their names:
// nothing made twice. CONTROL: an account without Google Cloud's terms accepted: TermsNotAccepted, at once, nothing made.
func TestHerProjectsAndKeysMadeInThePersonsAccount(t *testing.T) {
	f := newFakeCloud()
	f.taken = 1
	srv := httptest.NewServer(f)
	defer srv.Close()
	base := map[string]string{"cloudresourcemanager": srv.URL, "serviceusage": srv.URL, "apikeys": srv.URL}
	var steps []string
	run := func() (Provisioned, error) {
		p := &Provision{Token: "tok", Base: base, Poll: time.Millisecond, RetryFor: 2 * time.Second,
			TasksAPIs: []string{"calendar-json.googleapis.com", "tasks.googleapis.com", Gemini}, YouTube: true,
			Progress: func(s string) { steps = append(steps, s) }}
		return p.Run(context.Background())
	}
	f.keyString = func(p, n string) string { // the projects' ids are random: the keys named by role
		return "AIza-" + strings.SplitN(p, "-", 3)[1] + "-" + strings.ToLower(strings.Trim(strings.Fields(n)[1], "()"))
	}
	out, err := run()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.VoiceProject, "nina-voice-") || !strings.HasPrefix(out.TasksProject, "nina-tasks-") || len(out.Made) != 2 || f.creates != 2 {
		t.Fatalf("projects: %+v, creates %d", out, f.creates)
	}
	if out.VoiceKey != "AIza-voice-voice" || out.TasksKey != "AIza-tasks-tasks" || out.YouTubeKey != "AIza-tasks-youtube" {
		t.Fatalf("keys: %q %q %q", out.VoiceKey, out.TasksKey, out.YouTubeKey)
	}
	if r := f.keys[out.VoiceProject][VoiceKeyName]; !strings.HasSuffix(r, "@"+Gemini) {
		t.Errorf("the voice key's restriction: %q", r)
	}
	if r := f.keys[out.TasksProject][YouTubeKeyName]; !strings.HasSuffix(r, "@youtube.googleapis.com") {
		t.Errorf("the YouTube key's restriction: %q", r)
	}
	en := append([]string(nil), f.enabled[out.TasksProject]...)
	sort.Strings(en)
	if fmt.Sprint(en) != "[apikeys.googleapis.com calendar-json.googleapis.com generativelanguage.googleapis.com tasks.googleapis.com youtube.googleapis.com]" {
		t.Errorf("the tasks project's APIs: %v", en)
	}
	if fmt.Sprint(f.enabled[out.VoiceProject]) != "[generativelanguage.googleapis.com apikeys.googleapis.com]" {
		t.Errorf("the voice project's APIs: %v", f.enabled[out.VoiceProject])
	}
	if f.opPolls != 2 || len(steps) < 6 {
		t.Errorf("operations polled %d, steps %v", f.opPolls, steps)
	}
	// the second run: found, not made
	creates := f.creates
	again, err := run()
	if err != nil || again.VoiceProject != out.VoiceProject || again.TasksProject != out.TasksProject || len(again.Made) != 0 ||
		f.creates != creates || again.VoiceKey != out.VoiceKey || again.TasksKey != out.TasksKey {
		t.Fatalf("again: %+v %v, creates %d", again, err, f.creates)
	}
	// CONTROL: the terms not accepted
	g := newFakeCloud()
	g.tos = true
	srv2 := httptest.NewServer(g)
	defer srv2.Close()
	b2 := map[string]string{"cloudresourcemanager": srv2.URL, "serviceusage": srv2.URL, "apikeys": srv2.URL}
	t0 := time.Now()
	_, err = (&Provision{Token: "tok", Base: b2, Poll: time.Millisecond, RetryFor: 5 * time.Second}).Run(context.Background())
	if !TermsNotAccepted(err) || time.Since(t0) > time.Second || g.creates != 0 {
		t.Fatalf("CONTROL: %v (%v), creates %d", err, time.Since(t0), g.creates)
	}
}

// A project just made whose own Service Usage call is refused as the quota project: enabled again without
// x-goog-user-project; API Keys refused at first (SERVICE_DISABLED: just enabled): tried again until it answers.
func TestANewProjectsFirstCalls(t *testing.T) {
	f := newFakeCloud()
	f.denyUP["p1"] = true
	f.flaky["p1"] = 2
	srv := httptest.NewServer(f)
	defer srv.Close()
	k := &KeyMaker{Token: "tok", Project: "p1", Poll: time.Millisecond, RetryFor: 2 * time.Second,
		Base: map[string]string{"serviceusage": srv.URL, "apikeys": srv.URL}}
	if err := k.Enable(context.Background(), Gemini, "apikeys.googleapis.com"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.userProj) != "[p1 ]" {
		t.Errorf("the user project of each call: %q", f.userProj)
	}
	key, err := k.Key(context.Background(), VoiceKeyName, Gemini)
	if err != nil || key == "" || f.flaky["p1"] != 0 {
		t.Fatalf("key %q %v, refusals left %d", key, err, f.flaky["p1"])
	}
}
