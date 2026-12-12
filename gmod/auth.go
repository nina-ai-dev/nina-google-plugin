package gmod

import (
	"errors"
	"strings"
)

// The person's sign-in is Nina's (her token facility, plugin.yaml module: signin: [google]): the refresh token, the
// OAuth client's secret and a phone's own sign-in (Google Play services) stay in her; the module asks her for an access
// token each time it calls Google (her store keeps it for its hour and refreshes it near its end) and never reads the
// sign-in's file (google-token.json: nina-google-auth's, or her setup's; her data_get refuses it to this module).

// token: an access token now.
func (g *G) token() (string, error) { return g.tok("google") }

// renew: a new access token (Google refused the last one: revoked, or it ended early).
func (g *G) renew() (string, error) { return g.tok("google renew") }

// project: the person's own Google Cloud project her calls count on (x-goog-user-project): her setup's tasks project,
// as Nina keeps it with the sign-in (`google project`); "" none known (a sign-in from before that step), or a Nina that
// does not say (her token facility refuses the request): her calls then count on the sign-in client's project.
func (g *G) project() string {
	n, err := g.H.Token("google project", valBuf[:])
	if err != nil || n == 0 {
		return ""
	}
	return strings.TrimSpace(string(valBuf[:n]))
}

func (g *G) tok(spec string) (string, error) {
	n, err := g.H.Token(spec, valBuf[:])
	if err != nil {
		return "", errors.New(strings.TrimPrefix(err.Error(), "token: "))
	}
	if n == 0 {
		return "", errors.New("no Google sign-in yet (her setup's, or nina-google-auth's file in its data folder)")
	}
	return string(valBuf[:n]), nil
}
