// nina-gemini-key: PROTOTYPE (s-5621d2ba). Makes a Gemini API key in the person's own Google Cloud project from
// a sign-in, then tries it on what Nina uses: a generateContent call (her tasks) and a Live session's setup (her
// voice). The person signs in; it is never run for them. Nothing of the token or the key is printed: the key is
// written to -out (chmod 600).
//
//	nina-gemini-key -from ~/.local/share/nina/plugins-data/google-services/google-token.json -out KEYFILE
//	nina-gemini-key -key KEYFILE            (only the tries, with a key made before)
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nina-ai-dev/nina-google-plugin/google"
)

const (
	cloudPlatform = "https://www.googleapis.com/auth/cloud-platform"
	gemini        = "generativelanguage.googleapis.com"
)

func main() {
	from := flag.String("from", "", "a file with the OAuth client's client_id and client_secret (her google-token.json, or a client JSON)")
	out := flag.String("out", "gemini.key", "where the key is written (chmod 600)")
	keyFile := flag.String("key", "", "only try this key file")
	port := flag.Int("port", 8765, "the loopback port of the redirect (http://localhost:PORT/)")
	name := flag.String("name", "Nina (Gemini)", "the key's display name in the project")
	task := flag.String("task-model", "gemini-3.8-flash", "her tasks' model")
	live := flag.String("live-model", "gemini-3.1-flash-live-preview", "her voice's model")
	flag.Parse()
	ctx := context.Background()

	if *keyFile == "" {
		id, secret := client(*from)
		project := google.ProjectOfClient(id)
		if project == "" {
			log.Fatal("the client id has no project number")
		}
		tok := signIn(id, secret, *port)
		km := &google.KeyMaker{Token: tok, Project: project}
		log.Printf("project %s: enabling the Gemini and API Keys APIs", project)
		if err := km.Enable(ctx, gemini, "apikeys.googleapis.com"); err != nil {
			log.Fatalf("enable: %v", err)
		}
		log.Printf("making (or finding) the key %q, restricted to %s", *name, gemini)
		key, err := km.Key(ctx, *name, gemini)
		if err != nil {
			log.Fatalf("key: %v", err)
		}
		if err := os.WriteFile(*out, []byte(key+"\n"), 0600); err != nil {
			log.Fatal(err)
		}
		log.Printf("the key written to %s (%d characters)", *out, len(key))
		*keyFile = *out
	}
	b, err := os.ReadFile(*keyFile)
	if err != nil {
		log.Fatal(err)
	}
	key := strings.TrimSpace(string(b))
	tryTask(key, *task)
	tryLive(key, *live)
}

func client(path string) (string, string) {
	b, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("-from: %v", err)
	}
	var f struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Installed    *struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"installed"`
		Web *struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"web"`
	}
	json.Unmarshal(b, &f)
	switch {
	case f.Installed != nil:
		return f.Installed.ClientID, f.Installed.ClientSecret
	case f.Web != nil:
		return f.Web.ClientID, f.Web.ClientSecret
	case f.ClientID != "":
		return f.ClientID, f.ClientSecret
	}
	log.Fatal("-from has no OAuth client")
	return "", ""
}

// signIn: the person's sign-in with cloud-platform only (loopback, a short-lived access token; nothing kept).
func signIn(id, secret string, port int) string {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		log.Fatal(err)
	}
	redirect := fmt.Sprintf("http://localhost:%d/", port)
	sb := make([]byte, 16)
	rand.Read(sb)
	state := hex.EncodeToString(sb)
	q := url.Values{"client_id": {id}, "redirect_uri": {redirect}, "response_type": {"code"}, "scope": {cloudPlatform},
		"state": {state}, "prompt": {"consent"}}
	fmt.Printf("Sign in (the project's owner), and allow the Google Cloud permission:\n\nhttps://accounts.google.com/o/oauth2/v2/auth?%s\n\n", q.Encode())
	codes := make(chan string, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "not this sign-in", 400)
			return
		}
		if e := r.URL.Query().Get("error"); e != "" {
			fmt.Fprintf(w, "Google said: %s. Close this tab.", e)
			codes <- ""
			return
		}
		fmt.Fprint(w, "Signed in. Close this tab.")
		codes <- r.URL.Query().Get("code")
	})}
	go srv.Serve(ln)
	var code string
	select {
	case code = <-codes:
	case <-time.After(10 * time.Minute):
		log.Fatal("no sign-in within 10 minutes")
	}
	srv.Close()
	if code == "" {
		os.Exit(1)
	}
	resp, err := http.PostForm("https://oauth2.googleapis.com/token", url.Values{"code": {code}, "client_id": {id},
		"client_secret": {secret}, "redirect_uri": {redirect}, "grant_type": {"authorization_code"}})
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	var t struct {
		Access string `json:"access_token"`
		Scope  string `json:"scope"`
		Error  string `json:"error"`
		Desc   string `json:"error_description"`
	}
	json.NewDecoder(resp.Body).Decode(&t)
	if t.Access == "" {
		log.Fatalf("no access token: %s %s %s", resp.Status, t.Error, t.Desc)
	}
	if !strings.Contains(t.Scope, cloudPlatform) {
		log.Fatalf("the sign-in did not grant the Google Cloud permission (granted: %s)", t.Scope)
	}
	return t.Access
}

// tryTask: a 503 (Gemini in high demand: live, 2026-12-05, the first try) is tried again after 2 s, 4 s: the key is good
func tryTask(key, model string) {
	for i, wait := range []time.Duration{2 * time.Second, 4 * time.Second, 0} {
		if tryTask1(key, model, i) != 503 || wait == 0 {
			return
		}
		time.Sleep(wait)
	}
}

func tryTask1(key, model string, try int) int {
	body := `{"contents":[{"parts":[{"text":"Say OK."}]}]}`
	req, _ := http.NewRequest("POST", "https://generativelanguage.googleapis.com/v1beta/models/"+model+":generateContent", strings.NewReader(body))
	req.Header.Set("x-goog-api-key", key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("TASK %s: %v", model, err)
		return 0
	}
	defer resp.Body.Close()
	var r struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&r)
	if resp.StatusCode == 503 {
		log.Printf("TASK %s: BUSY (503, try %d: the key is good, Google is busy): %s", model, try+1, r.Error.Message)
		return 503
	}
	if resp.StatusCode != 200 {
		log.Printf("TASK %s: FAIL %d %s: %s", model, resp.StatusCode, r.Error.Status, r.Error.Message)
		return resp.StatusCode
	}
	text := ""
	if len(r.Candidates) > 0 && len(r.Candidates[0].Content.Parts) > 0 {
		text = r.Candidates[0].Content.Parts[0].Text
	}
	log.Printf("TASK %s: OK (%q)", model, strings.TrimSpace(text))
	return 200
}

func tryLive(key, model string) {
	u := "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	h := http.Header{"x-goog-api-key": {key}}
	c, resp, err := websocket.DefaultDialer.Dial(u, h)
	if err != nil {
		st := ""
		if resp != nil {
			st = resp.Status
		}
		log.Printf("LIVE %s: FAIL connecting: %v %s", model, err, st)
		return
	}
	defer c.Close()
	setup := map[string]any{"setup": map[string]any{"model": "models/" + model,
		"generationConfig": map[string]any{"responseModalities": []string{"AUDIO"}}}}
	if err := c.WriteJSON(setup); err != nil {
		log.Printf("LIVE %s: FAIL setup: %v", model, err)
		return
	}
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, msg, err := c.ReadMessage()
	if err != nil {
		log.Printf("LIVE %s: FAIL (no setupComplete): %v", model, err)
		return
	}
	if strings.Contains(string(msg), "setupComplete") {
		log.Printf("LIVE %s: OK (setupComplete)", model)
		return
	}
	log.Printf("LIVE %s: unexpected first message (%d bytes)", model, len(msg))
}
