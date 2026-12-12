package gmod

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Her screen's videos and her albums' picker: the plugin's only calls outside Google's MCP servers (neither has one):
// YouTube's Data API with its key, Google Photos' Picker and Library APIs with the person's sign-in.

// Video is a search's result.
type Video struct{ ID, Title, Channel string }

func (g *G) youtube(q string) (doc, error) {
	if g.YouTubeKey == "" {
		return doc{}, errors.New("no YouTube here (its API key: the plugin's settings)")
	}
	status, b, err := g.get([]string{"GET " + g.YouTubeURL + "/search?" + q + "&key=" + esc(g.YouTubeKey)}, nil)
	if err != nil {
		return doc{}, errors.New("youtube: " + err.Error())
	}
	if status != 200 {
		return doc{}, errors.New("youtube: " + strconv.Itoa(status) + ": " + doc{g.H, b}.s("error.message"))
	}
	return doc{g.H, b}, nil
}

// SearchVideos: up to n videos for the words that may be embedded (her player is YouTube's embedded one).
func (g *G) SearchVideos(words string, n int) ([]Video, error) {
	r, err := g.youtube("part=snippet&type=video&videoEmbeddable=true&safeSearch=moderate&maxResults=" + strconv.Itoa(n) + "&q=" + esc(words))
	if err != nil {
		return nil, err
	}
	var out []Video
	for k := 0; k < r.n("items"); k++ {
		it := i("items", k)
		if id := r.s(it + ".id.videoId"); id != "" {
			out = append(out, Video{id, r.s(it + ".snippet.title"), r.s(it + ".snippet.channelTitle")})
		}
	}
	return out, nil
}

// Playlist: a playlist's id by name: hers first (its settings, a name contained either way, any case), then a public
// one found by search; its title.
func (g *G) Playlist(name string) (string, string, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	for k, v := range g.Playlists {
		if k := strings.ToLower(k); k == n || strings.Contains(n, k) || strings.Contains(k, n) {
			return v, name, nil
		}
	}
	r, err := g.youtube("part=snippet&type=playlist&maxResults=1&q=" + esc(name))
	if err != nil {
		return "", "", err
	}
	if r.n("items") == 0 {
		return "", "", errors.New("no playlist " + strconv.Quote(name))
	}
	return r.s("items.0.id.playlistId"), r.s("items.0.snippet.title"), nil
}

// ---- the Photos picker: the person picks in Google's own picker; Nina copies the photos into her album.

// Session is one picking: the link the person opens, and whether they have finished.
type Session struct {
	ID, URI string
	Done    bool
	Expires time.Time
}

// api: a call of one of Google's REST APIs with the person's token (Photos and its picker); its answer. Like her MCP
// calls (call), it counts on the person's own project when Nina knows one (x-goog-user-project: her setup turns the
// Photos Library and Picker APIs on there), sent again without it while that project refuses to carry it.
func (g *G) api(method, u string, body []byte) (doc, error) {
	tok, err := g.token()
	if err != nil {
		return doc{}, err
	}
	head := []string{method + " " + u, "Authorization: Bearer " + tok}
	if body != nil {
		head = append(head, "Content-Type: application/json")
	}
	project := g.project()
	if project != "" {
		head = append(head, "x-goog-user-project: "+project)
	}
	status, b, err := g.get(head, body)
	if err == nil && project != "" && quotaRefused(status, b) {
		g.H.Log("google " + method + " " + strings.SplitN(u, "?", 2)[0] + ": project " + project +
			" cannot carry the call's quota yet: sent again without x-goog-user-project")
		head = head[:len(head)-1]
		status, b, err = g.get(head, body)
	}
	if err == nil && status == 401 { // the token refused: a new one from her, once
		if tok, err = g.renew(); err != nil {
			return doc{}, err
		}
		head[1] = "Authorization: Bearer " + tok
		status, b, err = g.get(head, body)
	}
	if err != nil {
		return doc{}, errors.New("google: " + method + " " + strings.SplitN(u, "?", 2)[0] + ": " + err.Error())
	}
	if status >= 300 {
		return doc{}, g.apiErr(method+" "+strings.SplitN(u, "?", 2)[0], status, b)
	}
	return doc{g.H, b}, nil
}

func (g *G) session(method, u string) (Session, error) {
	var body []byte
	if method == "POST" {
		body = []byte("{}")
	}
	r, err := g.api(method, u, body)
	if err != nil {
		return Session{}, err
	}
	s := Session{ID: r.s("id"), URI: r.s("pickerUri"), Done: r.s("mediaItemsSet") == "true"}
	s.Expires, _ = time.Parse(time.RFC3339, r.s("expireTime"))
	return s, nil
}

// NewPicking opens a picking session: its URI is what the person opens.
func (g *G) NewPicking() (Session, error) { return g.session("POST", g.PickerURL+"/sessions") }

// Picking is the session now (Done once the person pressed Done in the picker).
func (g *G) Picking(id string) (Session, error) {
	return g.session("GET", g.PickerURL+"/sessions/"+esc(id))
}

// album: her album's id by title, made when she has none of that name.
func (g *G) album(title string) (string, error) {
	tok := ""
	for k := 0; k < 20; k++ {
		u := g.PhotosURL + "/albums?pageSize=50"
		if tok != "" {
			u += "&pageToken=" + esc(tok)
		}
		r, err := g.api("GET", u, nil)
		if err != nil {
			return "", err
		}
		for a := 0; a < r.n("albums"); a++ {
			if strings.EqualFold(r.s(i("albums", a)+".title"), title) {
				return r.s(i("albums", a) + ".id"), nil
			}
		}
		if tok = r.s("nextPageToken"); tok == "" {
			break
		}
	}
	r, err := g.api("POST", g.PhotosURL+"/albums", obj("album=", string(obj("title", title))))
	if err != nil {
		return "", err
	}
	return r.s("id"), nil
}

// CopyPicked puts a finished session's photos into her album (made if needed) and ends the session: each photo
// relayed from the picker into her library through Nina, never in the module's memory. → how many were copied.
func (g *G) CopyPicked(id, title string) (int, error) {
	type picked struct{ id, name, url string }
	var items []picked
	page := ""
	for k := 0; k < 50; k++ {
		u := g.PickerURL + "/mediaItems?pageSize=100&sessionId=" + esc(id)
		if page != "" {
			u += "&pageToken=" + esc(page)
		}
		r, err := g.api("GET", u, nil)
		if err != nil {
			return 0, err
		}
		for m := 0; m < r.n("mediaItems"); m++ {
			it := i("mediaItems", m)
			if r.s(it+".type") == "PHOTO" || strings.HasPrefix(r.s(it+".mediaFile.mimeType"), "image/") {
				items = append(items, picked{r.s(it + ".id"), r.s(it + ".mediaFile.filename"), r.s(it + ".mediaFile.baseUrl")})
			}
		}
		if page = r.s("nextPageToken"); page == "" {
			break
		}
	}
	n := 0
	if len(items) > 0 {
		album, err := g.album(title)
		if err != nil {
			return 0, err
		}
		for _, p := range items {
			tok, err := g.token()
			if err != nil {
				return n, err
			}
			name := p.name
			if name == "" {
				name = p.id + ".jpg"
			}
			from := "GET " + p.url + "=d\nAuthorization: Bearer " + tok + "\n\n" // Google's content host: no quota to name
			to := func(project string) []byte {
				h := "POST " + g.PhotosURL + "/uploads\nAuthorization: Bearer " + tok + "\nContent-Type: application/octet-stream\n" +
					"X-Goog-Upload-Protocol: raw\nX-Goog-Upload-File-Name: " + name + "\n"
				if project != "" {
					h += "x-goog-user-project: " + project + "\n"
				}
				return []byte(h + "\n")
			}
			project := g.project()
			status, m, err := g.H.Relay([]byte(from), to(project), ansBuf[:])
			if err == nil && project != "" && quotaRefused(status, ansBuf[:m]) {
				g.H.Log("google the photo's upload: project " + project + " cannot carry the call's quota yet: sent again without x-goog-user-project")
				status, m, err = g.H.Relay([]byte(from), to(""), ansBuf[:])
			}
			if err != nil {
				return n, errors.New("google: the picked photo " + name + ": " + err.Error())
			}
			if status >= 300 {
				return n, errors.New("google: the photo's upload: " + strconv.Itoa(status))
			}
			upload := string(ansBuf[:m])
			item := obj("simpleMediaItem=", string(obj("uploadToken", upload, "fileName", name)))
			if _, err := g.api("POST", g.PhotosURL+"/mediaItems:batchCreate", obj("albumId", album, "newMediaItems=", "["+string(item)+"]")); err != nil {
				return n, err
			}
			n++
		}
	}
	_, err := g.api("DELETE", g.PickerURL+"/sessions/"+esc(id), nil)
	return n, err
}

// albumKey: an album's name as said: lower case, no apostrophes, single spaces ("Nina's Gallery", "ninas gallery").
func albumKey(t string) string {
	t = strings.ToLower(strings.NewReplacer("'", "", "\u2019", "", "\u2018", "", "`", "").Replace(t))
	return strings.Join(strings.Fields(t), " ")
}

// AlbumPhotos: the photos of her album named (as said; "" her gallery) for her screens' slideshow, as URLs sized
// for a screen (an hour each), and the album's own title. Her own albums only: the Library API shows an app the
// photos it uploaded (the picker's copies). (The user, 2026-12-07: the gallery showed her 26 scenes, the album's
// listing lost when Google became a plugin.)
func (g *G) AlbumPhotos(said string, max int) (string, []string, error) {
	if said == "" {
		said = "Nina's gallery"
	}
	k := albumKey(said)
	type al struct{ id, title string }
	var all []al
	tok := ""
	for p := 0; p < 20; p++ {
		u := g.PhotosURL + "/albums?pageSize=50"
		if tok != "" {
			u += "&pageToken=" + esc(tok)
		}
		r, err := g.api("GET", u, nil)
		if err != nil {
			return "", nil, err
		}
		for a := 0; a < r.n("albums"); a++ {
			all = append(all, al{r.s(i("albums", a) + ".id"), r.s(i("albums", a) + ".title")})
		}
		if tok = r.s("nextPageToken"); tok == "" {
			break
		}
	}
	var found *al
	for n := range all {
		if albumKey(all[n].title) == k {
			found = &all[n]
			break
		}
	}
	for n := range all { // "the gallery" for "Nina's gallery"
		if found == nil && k != "" && strings.Contains(albumKey(all[n].title), k) {
			found = &all[n]
		}
	}
	if found == nil {
		return "", nil, errors.New("no album \"" + said + "\"")
	}
	var urls []string
	tok = ""
	for p := 0; p < 20 && len(urls) < max; p++ {
		body := obj("albumId", found.id, "pageSize=", "100")
		if tok != "" {
			body = obj("albumId", found.id, "pageSize=", "100", "pageToken", tok)
		}
		r, err := g.api("POST", g.PhotosURL+"/mediaItems:search", body)
		if err != nil {
			return found.title, nil, err
		}
		for m := 0; m < r.n("mediaItems") && len(urls) < max; m++ {
			it := i("mediaItems", m)
			if strings.HasPrefix(r.s(it+".mimeType"), "image/") && r.s(it+".baseUrl") != "" {
				urls = append(urls, r.s(it+".baseUrl")+"=w1600-h1600") // at most 1600 px a side
			}
		}
		if tok = r.s("nextPageToken"); tok == "" {
			break
		}
	}
	return found.title, urls, nil
}
