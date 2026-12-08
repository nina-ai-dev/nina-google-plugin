package google

// A Gemini key made in the person's own Google Cloud project by her setup, with the person's sign-in (the
// cloud-platform scope), so nobody copies a key from AI Studio (the user, 2026-12-05: "I cannot ask the user
// to enter the Google AI Studio API key"; subject s-5621d2ba). PROTOTYPE: Google's docs say a Gemini key must be
// restricted to the Gemini API and, since 2026-05-28, AI Studio binds new keys to a service account; whether an
// API Keys API key restricted to generativelanguage.googleapis.com is accepted by the Live API is what
// cmd/nina-gemini-key tries.
//
//	serviceusage  POST v1/projects/N/services:batchEnable  {serviceIds}       → an operation, polled
//	apikeys       POST v2/projects/N/locations/global/keys {displayName, restrictions.apiTargets} → an operation, polled: keyString
//	apikeys       GET  v2/…/keys (a key named so already: GET …/keys/ID/keyString, no second key)

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// KeyMaker makes API keys in one project with an OAuth access token (scope cloud-platform).
type KeyMaker struct {
	HTTP    *http.Client
	Token   string // an access token (Bearer)
	Project string // the project's number (an OAuth client id's prefix) or id ("": calls on no project's quota: projects made, found)
	Poll    time.Duration
	Base    map[string]string // the services' base URLs (a test's server); nil: Google's
	// Waits: the waits before a call Google refuses while what was just made settles (403, 404, a per-minute 429,
	// 5xx: Settling) is tried again (nil: Settle, three retries); a real refusal (Refused: terms, sign-in, billing,
	// quota, a bad request): at once. Sleep: how they are waited (nil: a real sleep; a test's clock)
	Waits []time.Duration
	Sleep Sleeper
	// Logf: a call sent again without x-goog-user-project (nil: none)
	Logf func(format string, args ...any)
}

func (k *KeyMaker) base(svc string) string {
	if u := k.Base[svc]; u != "" {
		return u
	}
	return "https://" + svc + ".googleapis.com"
}

// do is one call. With a project, x-goog-user-project names it (its quota); a project just made refuses that for a
// few minutes (403: the caller lacks serviceusage.services.use on it while the owner's permission propagates; or its
// Service Usage API is not on yet): the same call is sent again without the header, its quota then the sign-in client's
// project's (Nina's: only these one-time setup calls), and said in the log (live, 2026-12-05).
func (k *KeyMaker) do(ctx context.Context, method, url string, body any, out any) error {
	err := k.do1(ctx, method, url, body, out, k.Project != "")
	if k.Project != "" && UserProjectRefused(err) {
		if k.Logf != nil {
			k.Logf("google: %s %s: project %s cannot carry the call's quota yet (%s): sent again without x-goog-user-project",
				method, strings.SplitN(url, "?", 2)[0], k.Project, reasonOf(err))
		}
		err = k.do1(ctx, method, url, body, out, false)
	}
	return err
}

func (k *KeyMaker) do1(ctx context.Context, method, url string, body any, out any, userProject bool) error {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+k.Token)
	if userProject {
		req.Header.Set("x-goog-user-project", k.Project)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := k.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return apiError(method, url, resp.StatusCode, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

type operation struct {
	Name     string                    `json:"name"`
	Done     bool                      `json:"done"`
	Error    *struct{ Message string } `json:"error"`
	Response json.RawMessage           `json:"response"`
}

// wait polls an operation of the service until done (2 minutes at most).
func (k *KeyMaker) wait(ctx context.Context, svc, version string, op operation) (operation, error) {
	poll := k.Poll
	if poll == 0 {
		poll = 2 * time.Second
	}
	deadline := time.Now().Add(2 * time.Minute)
	for !op.Done {
		if op.Name == "" || strings.Contains(op.Name, "DONE_OPERATION") {
			op.Done = true
			break
		}
		if time.Now().After(deadline) {
			return op, fmt.Errorf("%s: %s is not done after 2 minutes", svc, op.Name)
		}
		select {
		case <-ctx.Done():
			return op, ctx.Err()
		case <-time.After(poll):
		}
		if err := k.do(ctx, "GET", k.base(svc)+"/"+version+"/"+op.Name, nil, &op); err != nil {
			return op, err
		}
	}
	if op.Error != nil {
		return op, fmt.Errorf("%s: %s", svc, op.Error.Message)
	}
	return op, nil
}

// Enable turns the APIs on in the project (those on already: no change).
func (k *KeyMaker) Enable(ctx context.Context, services ...string) error {
	return k.retry(ctx, "the APIs of "+k.Project, func() error {
		var op operation
		err := k.do(ctx, "POST", k.base("serviceusage")+"/v1/projects/"+k.Project+"/services:batchEnable",
			map[string]any{"serviceIds": services}, &op)
		if err != nil {
			return err
		}
		_, err = k.wait(ctx, "serviceusage", "v1", op)
		return err
	})
}

// Key is the project's key named name, restricted to the service (made if there is none): its string.
func (k *KeyMaker) Key(ctx context.Context, name, service string) (string, error) {
	keys := k.base("apikeys") + "/v2/projects/" + k.Project + "/locations/global/keys"
	var list struct {
		Keys []struct {
			Name         string `json:"name"`
			DisplayName  string `json:"displayName"`
			Restrictions struct {
				APITargets []struct {
					Service string `json:"service"`
				} `json:"apiTargets"`
			} `json:"restrictions"`
		} `json:"keys"`
	}
	if err := k.retry(ctx, "the keys of "+k.Project, func() error { return k.do(ctx, "GET", keys, nil, &list) }); err != nil { // the API just enabled: a while
		return "", err
	}
	for _, key := range list.Keys {
		if key.DisplayName != name {
			continue
		}
		var s struct {
			KeyString string `json:"keyString"`
		}
		if err := k.retry(ctx, "the key "+name, func() error {
			return k.do(ctx, "GET", k.base("apikeys")+"/v2/"+key.Name+"/keyString", nil, &s)
		}); err != nil {
			return "", err
		}
		return s.KeyString, nil
	}
	var op operation
	if err := k.retry(ctx, "the key "+name+"'s making", func() error {
		return k.do(ctx, "POST", keys, map[string]any{
			"displayName":  name,
			"restrictions": map[string]any{"apiTargets": []map[string]any{{"service": service}}},
		}, &op)
	}); err != nil {
		return "", err
	}
	// the key enrolled: its operation polled, again when Google does not show it yet
	if err := k.retry(ctx, "the key "+name, func() (err error) {
		op, err = k.wait(ctx, "apikeys", "v2", op)
		return err
	}); err != nil {
		return "", err
	}
	var key struct {
		KeyString string `json:"keyString"`
	}
	json.Unmarshal(op.Response, &key)
	if key.KeyString == "" {
		return "", fmt.Errorf("apikeys: the new key came without its string")
	}
	return key.KeyString, nil
}

// ProjectOfClient: an OAuth client id's project number (its prefix before the first '-').
func ProjectOfClient(clientID string) string {
	n, _, _ := strings.Cut(clientID, "-")
	for _, c := range n {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return n
}
