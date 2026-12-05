package binding

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nina-ai-dev/nina-google-plugin/creds"
	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-google-plugin/youtube"
	"github.com/nina-ai-dev/nina-live/agenda"
	"github.com/nina-ai-dev/nina-live/plugin"
)

// Config is the plugin's config (nina.yaml plugins: [{name: google-services, config: {…}}]); a deployment's
// services: and youtube: sections give the same (the app's compatibility: Pascal, the Pi and the tablet keep
// their configs).
//
//	agenda: google        her agenda and the read tools' lists and calendars on Google ("": by the person's choice)
//	photos: google        her albums and the Picker on Google Photos ("": by the person's choice)
//	token: FILE           her credential (default ~/.config/nina/google-token.json)
//	calendars: {id: name} the calendars the read tools show (by choice: primary, "your calendar")
//	endpoint: URL         one base for Google's APIs (the SITL's fake: /token, /calendar, /tasks, /photos, /picker)
//	youtube_key: FILE     YouTube's key (default ~/.config/nina/youtube.key); playlists: {name: id}
type Config struct {
	Agenda, Photos, Token, Endpoint, YouTubeKey string
	Calendars, Playlists                        map[string]string
}

// ConfigOf reads the plugin's config map.
func ConfigOf(m map[string]any) Config {
	str := func(k string) string { s, _ := m[k].(string); return s }
	strs := func(k string) map[string]string {
		out := map[string]string{}
		switch v := m[k].(type) {
		case map[string]string:
			for a, b := range v {
				out[a] = b
			}
		case map[string]any:
			for a, b := range v {
				out[a] = fmt.Sprint(b)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return Config{Agenda: str("agenda"), Photos: str("photos"), Token: str("token"), Endpoint: strings.TrimRight(str("endpoint"), "/"),
		YouTubeKey: str("youtube_key"), Calendars: strs("calendars"), Playlists: strs("playlists")}
}

// Wire is her Google backends: by her config, or by the services the person chose in her setup (kept in her
// log), only with a sign-in kept. It is the one credential for the plugin's setup and backends.
func (g *Google) Wire(ctx context.Context, env plugin.Env, w *plugin.Wiring) error {
	c := ConfigOf(env.Config)
	tok := c.Token
	if tok == "" {
		tok = "~/.config/nina/google-token.json"
	}
	st := creds.Open(env.Expand(tok))
	if c.Endpoint != "" { // the SITL's fake Google
		st.TokenURL, st.RevokeURL = c.Endpoint+"/token", c.Endpoint+"/revoke"
	}
	st.Platform = platformAuth() // a sign-in through her phone's Google Play services renews there
	g.UseCreds(st)
	if env.Last != nil {
		if d := env.Last("setup", "services"); d != nil {
			var ids []string
			if l, ok := d["services"].([]any); ok {
				for _, x := range l {
					ids = append(ids, fmt.Sprint(x))
				}
			}
			if ids != nil {
				if err := g.Choose(ids); err != nil && env.Logf != nil {
					env.Logf("google: the services kept: %v", err)
				}
			}
		}
	}
	yt, err := youtube.Load(env.Expand(firstOf(c.YouTubeKey, "~/.config/nina/youtube.key")), c.Playlists)
	if err != nil && env.Logf != nil {
		env.Logf("youtube: no API key (%v): her own playlists only, no search", err)
	}
	w.Videos = videos{yt}

	chose := map[string]bool{}
	for _, id := range g.Chosen() {
		chose[id] = true
	}
	signedIn := st.Token() != nil
	agendaOn := c.Agenda == "google" || (c.Agenda == "" && signedIn && (chose["calendar"] || chose["tasks"]) && env.Last != nil && env.Last("setup", "services") != nil)
	photosOn := c.Photos == "google" || (c.Photos == "" && signedIn && chose["photos"] && env.Last != nil && env.Last("setup", "services") != nil)
	if !agendaOn && !photosOn {
		return nil
	}
	if !signedIn {
		return fmt.Errorf("google: not signed in (%s): her setup's Google sign-in", st.Path)
	}
	gc := google.FromSource(st)
	if c.Endpoint != "" {
		gc.CalendarURL, gc.TasksURL, gc.PhotosURL, gc.PickerURL = c.Endpoint+"/calendar", c.Endpoint+"/tasks", c.Endpoint+"/photos", c.Endpoint+"/picker"
	}
	if photosOn {
		w.Albums, w.Photos = gc.AlbumTitles, photos{gc}
	}
	if agendaOn {
		cals := c.Calendars
		if len(cals) == 0 && c.Agenda == "" { // by choice: her primary calendar
			cals = map[string]string{"primary": "your calendar"}
		}
		l := &lists{gc, cals}
		w.Agenda, w.Lists = gc, l
		w.Lines = append(w.Lines, l.agendaLines, l.listLines)
		if c.Agenda == "" {
			w.AgendaHandles = agenda.GoogleDefault
		}
	}
	return nil
}

// lists: her Google task lists and calendars for the read tools, and their lines for her silent context.
type lists struct {
	g    *google.Client
	cals map[string]string
}

func short() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func (l *lists) Lists() []plugin.Named {
	ctx, cancel := short()
	defer cancel()
	ls, err := l.g.TaskLists(ctx)
	if err != nil {
		return nil
	}
	var out []plugin.Named
	for _, x := range ls {
		out = append(out, plugin.Named{ID: x.ID, Name: x.Title})
	}
	return out
}

func (l *lists) Items(ctx context.Context, id, status string) ([]string, error) {
	return l.g.Items(ctx, id)
}

func (l *lists) Calendars() []plugin.Named {
	var out []plugin.Named
	for id, n := range l.cals {
		out = append(out, plugin.Named{ID: id, Name: n})
	}
	return out
}

func (l *lists) Events(ctx context.Context, id string, window time.Duration, n int) ([]string, error) {
	return l.g.Events(ctx, id, window, n)
}

// agendaLines: each calendar's coming week, as Home Assistant's observer words a calendar.
func (l *lists) agendaLines(ctx context.Context) []plugin.Line {
	var out []plugin.Line
	for id, name := range l.cals {
		evs, err := l.g.Events(ctx, id, 7*24*time.Hour, 5)
		if err != nil {
			continue
		}
		t := name + ": nothing in the coming week"
		if len(evs) > 0 {
			t = name + ", the coming week: " + strings.Join(evs, "; ")
		}
		out = append(out, plugin.Line{Key: "calendar:" + id, Text: t})
	}
	return out
}

// listLines: every task list with its open items, as Home Assistant's observer words a to-do list.
func (l *lists) listLines(ctx context.Context) []plugin.Line {
	ls, err := l.g.TaskLists(ctx)
	if err != nil {
		return nil
	}
	var out []plugin.Line
	for _, x := range ls {
		ts, err := l.g.Tasks(ctx, x.ID)
		if err != nil {
			continue
		}
		var items []string
		its := []plugin.Item{} // her screens' numbered list (empty: the list is there, with nothing on it)
		for _, k := range ts {
			items = append(items, k.Title)
			its = append(its, plugin.Item{Text: k.Title, At: k.Updated, Due: k.Due})
		}
		t := x.Title + ": empty"
		if len(items) > 0 {
			t = x.Title + ": " + strings.Join(items, ", ")
		}
		out = append(out, plugin.Line{Key: "list:" + x.ID, Text: t, Items: its})
	}
	return out
}

// photos: her albums with Google Photos' Picker, in the registry's terms.
type photos struct{ g *google.Client }

func (p photos) NewPicking(ctx context.Context) (plugin.PickerSession, error) {
	s, err := p.g.NewPicking(ctx)
	return plugin.PickerSession(s), err
}

func (p photos) Picking(ctx context.Context, id string) (plugin.PickerSession, error) {
	s, err := p.g.Picking(ctx, id)
	return plugin.PickerSession(s), err
}

func (p photos) CopyPicked(ctx context.Context, id, album string) (int, error) {
	return p.g.CopyPicked(ctx, id, album)
}

// videos: YouTube's search and her own playlists, in the registry's terms.
type videos struct{ y *youtube.Client }

func (v videos) Search(ctx context.Context, words string, n int) ([]plugin.Video, error) {
	vs, err := v.y.Search(ctx, words, n)
	out := make([]plugin.Video, len(vs))
	for i, x := range vs {
		out[i] = plugin.Video(x)
	}
	return out, err
}

func (v videos) Playlist(ctx context.Context, name string) (string, string, error) {
	return v.y.Playlist(ctx, name)
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
