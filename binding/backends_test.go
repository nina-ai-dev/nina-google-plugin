package binding

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nina-ai-dev/nina-google-plugin/creds"
	"github.com/nina-ai-dev/nina-live/plugin"
)

func env(dir string, cfg map[string]any, chosen []any) plugin.Env {
	e := plugin.Env{Name: Name, Config: cfg, Expand: func(p string) string { return p }}
	if chosen != nil {
		e.Last = func(stream, kind string) map[string]any {
			if stream == "setup" && kind == "services" {
				return map[string]any{"services": chosen}
			}
			return nil
		}
	}
	return e
}

// The services chosen in her setup put the agenda and the albums on Google at her start, only with a sign-in kept
// and only where her config names no backend; nothing chosen: as before; the config's google needs a sign-in.
func TestChoiceTurnsGoogleOn(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "google-token.json")
	ctx := context.Background()
	var w plugin.Wiring
	if err := New().Wire(ctx, env(dir, map[string]any{"token": tok}, []any{"calendar", "photos"}), &w); err != nil || w.Agenda != nil || w.Photos != nil {
		t.Fatalf("no sign-in: %+v %v", w, err)
	}
	if w.Videos == nil {
		t.Fatal("YouTube's playlists are hers without a key")
	}
	if err := New().Wire(ctx, env(dir, map[string]any{"token": tok, "agenda": "google"}, nil), &w); err == nil {
		t.Fatal("the agenda on Google without a sign-in")
	}
	if err := creds.Open(tok).Save(creds.Token{ClientID: "id", ClientSecret: "s", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	w = plugin.Wiring{}
	if err := New().Wire(ctx, env(dir, map[string]any{"token": tok}, []any{"calendar", "photos"}), &w); err != nil {
		t.Fatal(err)
	}
	if w.Agenda == nil || w.Photos == nil || w.Albums == nil || w.AgendaHandles["my_tasks"] != "@default" || len(w.Lines) != 2 {
		t.Fatalf("chosen: %+v", w)
	}
	if c := w.Lists.Calendars(); len(c) != 1 || c[0].ID != "primary" {
		t.Fatalf("by choice, her primary calendar: %v", c)
	}
	w = plugin.Wiring{}
	New().Wire(ctx, env(dir, map[string]any{"token": tok}, []any{"tasks"}), &w)
	if w.Photos != nil || w.Agenda == nil {
		t.Fatalf("tasks only: %+v", w)
	}
	w = plugin.Wiring{}
	New().Wire(ctx, env(dir, map[string]any{"token": tok, "agenda": "ha"}, []any{"calendar"}), &w)
	if w.Agenda != nil {
		t.Fatal("her config names another: kept")
	}
	w = plugin.Wiring{}
	New().Wire(ctx, env(dir, map[string]any{"token": tok}, nil), &w)
	if w.Agenda != nil || w.Photos != nil {
		t.Fatal("nothing chosen: as before")
	}
	w = plugin.Wiring{}
	if err := New().Wire(ctx, env(dir, map[string]any{"token": tok, "photos": "google"}, nil), &w); err != nil || w.Photos == nil {
		t.Fatalf("the config's photos on Google: %v", err)
	}
}
