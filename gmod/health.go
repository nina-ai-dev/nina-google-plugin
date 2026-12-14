package gmod

import (
	"strings"
	"time"
)

// Its own self-check (nina-live wasmplug/ABI.md tell("plugin_health"), docs/design/plugin-health.md; the user,
// 2026-12-11: "the person, the director, everybody knows the state of the plugin", and 2026-12-14: "plugins should
// report their state"). Its link is what each push of her
// world's lines says (Lines: the calendar, the tasks, the mail):
//
//   - well: Google answered one of them;
//   - unset: no Google sign-in is held: not set up, no news to the person;
//   - unsigned: Google no longer takes the sign-in (invalid_grant, a 401 after a renewed token);
//   - refused: Google refuses all three (403: an API off, no permission);
//   - unreachable: no answer twice in a row; after the first it asks again in twenty seconds.

const (
	again     = 20 * time.Second
	fixSetUp  = "sign in with Google on her Settings, Google"
	fixSignIn = "sign in with Google again on her Settings, Google"
	fixAPIs   = "check on her Settings, Google, that its services are on and allowed for this account"
	fixReach  = "check her internet connection; she asks Google again by herself"
)

// heard: what a push's calls say (no sign-in: its token's error alone).
func (g *G) heard(errs ...error) {
	var why string
	signedOut, refused := false, true
	for _, err := range errs {
		if err == nil {
			g.misses, g.check.now = 0, health{link: "well"}
			return
		}
		m := err.Error()
		if why == "" {
			why = m
		}
		switch {
		case strings.Contains(m, "not signed in") || strings.Contains(m, "no Google sign-in") || strings.Contains(m, "Nina holds no"):
			g.misses, g.check.now = 0, health{"unset", "no Google sign-in yet", fixSetUp}
			return
		case strings.Contains(m, "invalid_grant") || strings.Contains(m, "sign in again") || strings.Contains(m, "401"):
			signedOut = true
		case !strings.Contains(m, "403") && !strings.Contains(m, "PERMISSION_DENIED") && !strings.Contains(m, "insufficient authentication scopes"):
			refused = false
		}
	}
	switch {
	case signedOut:
		g.misses, g.check.now = 0, health{"unsigned", "Google no longer accepts the sign-in", fixSignIn}
	case refused:
		g.misses, g.check.now = 0, health{"refused", why, fixAPIs}
	default:
		if g.misses++; g.misses >= 2 {
			g.check.now = health{"unreachable", why, fixReach}
		} else {
			g.soon = true
		}
	}
}

// health is its link as Nina is told it (tell plugin_health): well, unset, unsigned, unreachable or refused ("" not
// known yet), why, and what the person does about it.
type health struct{ link, why, fix string }

// selfCheck is its link now, and as she was last told it.
type selfCheck struct {
	now, told    health
	after        time.Time // not told again before
	unsetRefused bool      // a Nina from before the value unset: she is told nothing of it
}

// tell tells Nina the link when it is not what she was last told. She is starting ("tell again"): at the next tick. A
// Nina from before plugin_health refuses it: logged once, asked again a minute on; of unset, not asked again at all.
func (c *selfCheck) tell(now time.Time, tell func(string, []byte) error, log func(string)) {
	if c.now.link == "" || c.now == c.told || now.Before(c.after) || c.now.link == "unset" && c.unsetRefused {
		return
	}
	err := tell("plugin_health", obj("link", c.now.link, "why", c.now.why, "fix", c.now.fix))
	switch {
	case err == nil:
		c.told, c.after = c.now, time.Time{}
	case strings.Contains(err.Error(), "tell again"):
	case c.now.link == "unset":
		c.unsetRefused = true
		log("not set up, and she does not take that word yet (an older Nina): not told (" + err.Error() + ")")
	default:
		if c.after.IsZero() {
			log("its state not told (" + c.now.link + "): " + err.Error())
		}
		c.after = now.Add(time.Minute)
	}
}
