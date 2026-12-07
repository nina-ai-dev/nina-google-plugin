package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nina-ai-dev/nina-google-plugin/google"
	"github.com/nina-ai-dev/nina-google-plugin/youtube"
)

// Her screen's videos and her albums' picker (nina-live app/procmedia.go; plugin.yaml process: media: [videos, photos]):
// Nina's own tools on this server (nina_*: never her tasks'). These two are the plugin's only calls outside Google's MCP
// servers (the user, 2026-12-04: YouTube needs its API key, Photos its own API; neither has an MCP server): YouTube's
// Data API with the key, Google Photos' Picker and Library APIs with the person's sign-in.

// Videos is YouTube as her screen uses it (youtube.Client; tests: a fake).
type Videos interface {
	Search(ctx context.Context, words string, n int) ([]youtube.Video, error)
	Playlist(ctx context.Context, name string) (id, title string, err error)
}

// Photos is her albums' picker (google.Client; tests: a fake).
type Photos interface {
	NewPicking(ctx context.Context) (google.PickerSession, error)
	Picking(ctx context.Context, id string) (google.PickerSession, error)
	CopyPicked(ctx context.Context, id, album string) (int, error)
	AlbumPhotos(ctx context.Context, said string, max int) (string, []string, error)
}

// youTube: the key (its settings' youtube_key, else NINA_PLUGIN_DATA/youtube.key) and her playlists ("Name=ID, …").
func youTube(cfg map[string]any, keyFile string) *youtube.Client {
	str := func(k string) string { v, _ := cfg[k].(string); return strings.TrimSpace(v) }
	pl := map[string]string{}
	for _, x := range strings.Split(str("playlists"), ",") {
		if n, id, ok := strings.Cut(x, "="); ok && strings.TrimSpace(n) != "" && strings.TrimSpace(id) != "" {
			pl[strings.TrimSpace(n)] = strings.TrimSpace(id)
		}
	}
	if k := str("youtube_key"); k != "" {
		return &youtube.Client{Key: k, Playlists: pl}
	}
	yt, _ := youtube.Load(keyFile, pl)
	return yt
}

func (s *Server) setMedia(v Videos, p Photos) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v != nil {
		s.videos = v
	}
	if p != nil {
		s.photos = p
	}
}

// mediaTools: hers, by the names nina-live calls.
func (s *Server) mediaTools() []tool {
	text := func(v any, err error) (string, error) {
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(v)
		return string(b), nil
	}
	vid := func() (Videos, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.videos == nil {
			return nil, errors.New("no YouTube here (its API key: the plugin's settings)")
		}
		return s.videos, nil
	}
	pho := func() (Photos, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.photos == nil {
			return nil, errors.New("no Google sign-in yet: no photos")
		}
		return s.photos, nil
	}
	return []tool{
		{"nina_videos_search", "Nina's screen: YouTube videos for words (hers, not her tasks').",
			props([]string{"words"}, map[string]string{"words": "what to find", "n": "how many"}),
			func(ctx context.Context, _ Agenda, a map[string]any) (string, error) {
				v, err := vid()
				if err != nil {
					return "", err
				}
				n := 10
				if x, ok := a["n"].(float64); ok {
					n = int(x)
				}
				vs, err := v.Search(ctx, str(a, "words"), max(1, min(n, 25)))
				if vs == nil {
					vs = []youtube.Video{}
				}
				return text(map[string]any{"videos": vs}, err)
			}},
		{"nina_videos_playlist", "Nina's screen: a playlist by name.", props([]string{"name"}, map[string]string{"name": "its name"}),
			func(ctx context.Context, _ Agenda, a map[string]any) (string, error) {
				v, err := vid()
				if err != nil {
					return "", err
				}
				id, title, err := v.Playlist(ctx, str(a, "name"))
				return text(map[string]string{"id": id, "title": title}, err)
			}},
		{"nina_photos_new", "Nina's albums: a new picking session.", props(nil, nil),
			func(ctx context.Context, _ Agenda, a map[string]any) (string, error) {
				p, err := pho()
				if err != nil {
					return "", err
				}
				return text(p.NewPicking(ctx))
			}},
		{"nina_photos_picking", "Nina's albums: a picking session now.", props([]string{"id"}, map[string]string{"id": "the session"}),
			func(ctx context.Context, _ Agenda, a map[string]any) (string, error) {
				p, err := pho()
				if err != nil {
					return "", err
				}
				return text(p.Picking(ctx, str(a, "id")))
			}},
		{"nina_photos_album", "Nina's screen: the photos of one of her albums for the slideshow (URLs for an hour).",
			props(nil, map[string]string{"album": "the album's name (\"\" her gallery)"}),
			func(ctx context.Context, _ Agenda, a map[string]any) (string, error) {
				p, err := pho()
				if err != nil {
					return "", err
				}
				t, urls, err := p.AlbumPhotos(ctx, str(a, "album"), 300)
				if urls == nil {
					urls = []string{}
				}
				return text(map[string]any{"album": t, "photos": urls}, err)
			}},
		{"nina_photos_copy", "Nina's albums: a finished session's photos into an album.",
			props([]string{"id", "album"}, map[string]string{"id": "the session", "album": "the album's name"}),
			func(ctx context.Context, _ Agenda, a map[string]any) (string, error) {
				p, err := pho()
				if err != nil {
					return "", err
				}
				n, err := p.CopyPicked(ctx, str(a, "id"), str(a, "album"))
				return text(map[string]int{"copied": n}, err)
			}},
	}
}

// callMedia: one of hers; ok false when name is not.
func (s *Server) callMedia(ctx context.Context, name string, args map[string]any) (string, bool, bool) {
	for _, t := range s.mediaTools() {
		if t.Name == name {
			text, err := t.call(ctx, nil, args)
			if err != nil {
				return fmt.Sprintf("%s: %v", name, err), true, true
			}
			return text, false, true
		}
	}
	return "", false, false
}
