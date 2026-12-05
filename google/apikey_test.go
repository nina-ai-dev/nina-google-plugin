package google

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The APIs enabled, a key made restricted to Gemini after its operation is polled, and the same key found again
// (no second key). CONTROL: Google's refusal is said with its reason; an id without a number is no project.
func TestAKeyIsMadeInThePersonsProject(t *testing.T) {
	var made, polls int32
	var restricted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("x-goog-user-project") != "123" {
			http.Error(w, `{"error":{"status":"UNAUTHENTICATED","message":"who"}}`, 401)
			return
		}
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/v1/projects/123/services:batchEnable"):
			w.Write([]byte(`{"name":"operations/noop.DONE_OPERATION"}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/v2/projects/123/locations/global/keys"):
			if atomic.LoadInt32(&made) == 0 {
				w.Write([]byte(`{"keys":[{"name":"projects/123/locations/global/keys/other","displayName":"YouTube"}]}`))
			} else {
				w.Write([]byte(`{"keys":[{"name":"projects/123/locations/global/keys/k1","displayName":"Nina (Gemini)"}]}`))
			}
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/v2/projects/123/locations/global/keys"):
			var b struct {
				Restrictions struct {
					APITargets []struct{ Service string } `json:"apiTargets"`
				} `json:"restrictions"`
			}
			json.NewDecoder(r.Body).Decode(&b)
			if len(b.Restrictions.APITargets) == 1 {
				restricted = b.Restrictions.APITargets[0].Service
			}
			atomic.StoreInt32(&made, 1)
			w.Write([]byte(`{"name":"operations/akmf.1","done":false}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/v2/operations/akmf.1"):
			if atomic.AddInt32(&polls, 1) < 2 {
				w.Write([]byte(`{"name":"operations/akmf.1","done":false}`))
				return
			}
			w.Write([]byte(`{"name":"operations/akmf.1","done":true,"response":{"keyString":"AIza-new"}}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/keys/k1/keyString"):
			w.Write([]byte(`{"keyString":"AIza-new"}`))
		default:
			http.Error(w, `{"error":{"status":"PERMISSION_DENIED","message":"API Keys API has not been used"}}`, 403)
		}
	}))
	defer srv.Close()
	base := map[string]string{"serviceusage": srv.URL, "apikeys": srv.URL}
	k := &KeyMaker{Token: "tok", Project: "123", Poll: time.Millisecond, Base: base}
	ctx := context.Background()
	if err := k.Enable(ctx, "generativelanguage.googleapis.com", "apikeys.googleapis.com"); err != nil {
		t.Fatal(err)
	}
	key, err := k.Key(ctx, "Nina (Gemini)", "generativelanguage.googleapis.com")
	if err != nil || key != "AIza-new" || restricted != "generativelanguage.googleapis.com" || polls < 2 {
		t.Fatalf("key %q %v, restricted to %q, polls %d", key, err, restricted, polls)
	}
	again, err := k.Key(ctx, "Nina (Gemini)", "generativelanguage.googleapis.com")
	if err != nil || again != "AIza-new" || made != 1 {
		t.Fatalf("again %q %v", again, err)
	}
	bad := &KeyMaker{Token: "tok", Project: "999", Base: base}
	if err := bad.Enable(ctx, "x"); err == nil || !strings.Contains(err.Error(), "UNAUTHENTICATED: who") {
		t.Errorf("CONTROL: %v", err)
	}
	if ProjectOfClient("603685944233-abc.apps.googleusercontent.com") != "603685944233" || ProjectOfClient("abc-def") != "" {
		t.Error("ProjectOfClient")
	}
}
