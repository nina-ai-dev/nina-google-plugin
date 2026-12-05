package gmod

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// The person's sign-in: the file nina-google-auth writes into its data folder (google-token.json: their OAuth client
// and refresh token, mode 600). Its access tokens are fetched here as they expire; nothing is written back.

const tokenFile = "google-token.json"

// token: an access token now.
func (g *G) token() (string, error) {
	now := time.Now()
	if g.access != "" && now.Before(g.until) {
		return g.access, nil
	}
	n, err := g.H.DataGet(tokenFile, ansBuf[:])
	if err != nil || n == 0 {
		return "", errors.New("no Google sign-in yet (" + tokenFile + " in its data folder: run nina-google-auth and put its file there)")
	}
	f := doc{g.H, append([]byte(nil), ansBuf[:n]...)}
	id, secret, refresh := f.s("client_id"), f.s("client_secret"), f.s("refresh_token")
	if refresh == "" {
		return "", errors.New(tokenFile + " is not a sign-in file (nina-google-auth's)")
	}
	form := "grant_type=refresh_token&refresh_token=" + esc(refresh) + "&client_id=" + esc(id) + "&client_secret=" + esc(secret)
	status, b, err := g.get([]string{"POST " + g.TokenURL, "Content-Type: application/x-www-form-urlencoded"}, []byte(form))
	if err != nil {
		return "", errors.New("google: the token: " + err.Error())
	}
	r := doc{g.H, b}
	access := r.s("access_token")
	if status != 200 || access == "" {
		return "", errors.New("google: the token: " + strconv.Itoa(status) + " " + strings.TrimSpace(r.s("error")+" "+r.s("error_description")))
	}
	secs, _ := strconv.Atoi(r.s("expires_in"))
	g.access, g.until = access, now.Add(time.Duration(max(secs-60, 30))*time.Second)
	return access, nil
}
