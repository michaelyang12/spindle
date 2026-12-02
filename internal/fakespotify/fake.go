// Package fakespotify is an in-memory Spotify Web API and accounts service
// for tests. It serves the February 2026 development-mode shapes from JSON
// fixtures in testdata, builds paging objects the way Spotify documents them,
// and rejects limits above each endpoint's maximum.
package fakespotify

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed testdata/*.json
var fixtures embed.FS

func Fixture(name string) []byte {
	b, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

const MeID = "spindletester"

// Well-known fixture IDs.
const (
	TrackMaria    = "6Ga9n1uOhK1T1F1oTeNFMw"
	TrackFriday   = "2V5VQIpKLaIAuuKfWcl9Sq"
	TrackKerala   = "1ZFQgnSr4abu0fHJLOMLHj"
	TrackBreak    = "3S5eKRWXcfIL9YjbjJ1QVD"
	TrackPromises = "0pVsvOsbYxPw7spcIjGOVY"
	TrackTexasSun = "1qXKhCIy1mwxIvYgJcTrSr"
	TrackCSide    = "6PbmsVzfsVQjjvJsGxzEKy"
	TrackComing   = "1fbntrz3KdbfAT9u4z0X4K"
	TrackLoveSong = "4uLU6hMCjMI75M1A2tKUQC"

	ArtistKhruangbin = "2mVVjNmdjXZZDvhgQWiakk"
	ArtistBonobo     = "0cmWgDlu9CwTgxPhf403hb"
	ArtistFloating   = "3gW3l3vHMBGsVVBN3SwUnA"
	ArtistLeon       = "3qnGvpP8Yth1AqSBMqON5x"
	ArtistPharoah    = "6bU3gRq7fdkzgRvb4hmA4p"
	ArtistNala       = "1d0Xq4yzLzDdqVEgcEXgXJ"

	AlbumConTodo   = "5YSNyCdYCjdz6cAJ8ZnrsS"
	AlbumMigration = "7tWn7Qv1Fr1JYM5qTdljOs"
	AlbumPromises  = "3VRmGo4u1Jd8Hm7SVDMNi8"

	EpisodeURI = "spotify:episode:512ojhOuo1ktJprKbVcKyQ"
	LocalURI   = "spotify:local:Me:Demos:Bedroom+Demo:181"
)

type Saved struct {
	ID      string
	AddedAt string
}

type Item struct {
	URI     string
	AddedAt string
	AddedBy string
}

type Playlist struct {
	ID            string
	Name          string
	Description   string
	OwnerID       string
	Public        bool
	Collaborative bool
	Collaborators []string
	Snapshot      string
	Items         []Item
	// Unfollowed means the user removed it from their library (what
	// deleting a playlist does): it still exists and reads by ID, but
	// GET /me/playlists no longer lists it.
	Unfollowed bool

	// lagged is what reads serve while lagLeft > 0 (see Server.StaleReads).
	lagged  *lagView
	lagLeft int
}

type lagView struct {
	snapshot string
	items    []Item
}

// view is what a read of p sees: its stale copy while one is due, else p.
func (p *Playlist) view() (string, []Item) {
	if p.lagLeft > 0 {
		return p.lagged.snapshot, p.lagged.items
	}
	return p.Snapshot, p.Items
}

type Play struct {
	TrackID    string
	PlayedAt   time.Time
	ContextURI string
}

// Response is a canned reply queued for one request.
type Response struct {
	Status int
	Body   string
	Header map[string]string
}

type Server struct {
	*httptest.Server
	mu sync.Mutex

	Tracks   map[string]json.RawMessage
	Artists  map[string]json.RawMessage
	Albums   map[string]json.RawMessage
	Episode  json.RawMessage
	Local    json.RawMessage
	Me       json.RawMessage
	MeUserID string

	SavedTracks []Saved // newest first
	SavedAlbums []Saved // newest first
	Followed    []string
	Playlists   []*Playlist
	Plays       []Play
	Top         map[string][]string // "tracks/short_term" -> ids, best first
	// ArtistGenresEmpty makes GET /artists/{id} return "genres": [] to mimic
	// development mode possibly dropping genres.
	ArtistGenresEmpty bool
	// StaleReads makes the next StaleReads GET /playlists/{id} after a change
	// (and the item pages read meanwhile) show the playlist as it was before
	// the change, as Spotify's reads can lag its writes.
	StaleReads int

	AccessToken  string
	RefreshToken string
	Refreshes    int
	// RotateRefresh makes each refresh issue a new refresh token and revoke
	// the old one, as Spotify may do for PKCE clients.
	RotateRefresh bool
	Requests      []string
	// OnRequest, if set, runs (with the lock held) after each request is
	// logged and before it is answered; tests use it to change state mid-sync.
	OnRequest   func(method, path string)
	queued      map[string][]Response
	snapCounter int
}

// New starts a fake seeded with the fixture catalog and an empty library.
func New() *Server {
	s := &Server{
		Tracks:       indexByID(Fixture("tracks.json")),
		Artists:      indexByID(Fixture("artists.json")),
		Albums:       indexByID(Fixture("albums.json")),
		Episode:      Fixture("episode.json"),
		Local:        Fixture("local_track.json"),
		Me:           Fixture("me.json"),
		MeUserID:     MeID,
		Top:          map[string][]string{},
		AccessToken:  "access-0",
		RefreshToken: "refresh-0",
		queued:       map[string][]Response{},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func indexByID(data []byte) map[string]json.RawMessage {
	var list []json.RawMessage
	if err := json.Unmarshal(data, &list); err != nil {
		panic(err)
	}
	out := map[string]json.RawMessage{}
	for _, raw := range list {
		var obj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			panic(err)
		}
		out[obj.ID] = raw
	}
	return out
}

func (s *Server) APIURL() string      { return s.URL + "/v1" }
func (s *Server) AccountsURL() string { return s.URL }

// Lock exposes the mutex so tests can mutate state while the server runs.
func (s *Server) Lock()   { s.mu.Lock() }
func (s *Server) Unlock() { s.mu.Unlock() }

// Queue makes the next request to "METHOD /v1/path" return r instead.
func (s *Server) Queue(method, path string, r Response) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := method + " " + path
	s.queued[key] = append(s.queued[key], r)
}

func (s *Server) RequestLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.Requests)
}

// CountRequests counts logged requests starting with prefix ("GET /v1/artists/").
func (s *Server) CountRequests(prefix string) int {
	n := 0
	for _, r := range s.RequestLog() {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (s *Server) NewSnapshot() string {
	s.snapCounter++
	return fmt.Sprintf("AAAAB%04dRmFrZVNuYXBzaG90", s.snapCounter)
}

func (s *Server) Playlist(id string) *Playlist {
	for _, p := range s.Playlists {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"status": status, "message": msg}})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests = append(s.Requests, r.Method+" "+r.URL.RequestURI())
	if s.OnRequest != nil {
		s.OnRequest(r.Method, r.URL.Path)
	}
	key := r.Method + " " + r.URL.Path
	if q := s.queued[key]; len(q) > 0 {
		s.queued[key] = q[1:]
		for k, v := range q[0].Header {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(q[0].Status)
		w.Write([]byte(q[0].Body))
		return
	}
	if r.URL.Path == "/api/token" {
		s.token(w, r)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+s.AccessToken {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write(Fixture("error_401.json"))
		return
	}
	s.route(w, r, strings.TrimPrefix(r.URL.Path, "/v1"))
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	if r.Form.Get("client_id") == "" {
		writeJSON(w, 400, map[string]string{"error": "invalid_client", "error_description": "Invalid client"})
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		if r.Form.Get("code") == "" || r.Form.Get("code_verifier") == "" || r.Form.Get("redirect_uri") == "" {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "Invalid authorization code"})
			return
		}
	case "refresh_token":
		if r.Form.Get("refresh_token") != s.RefreshToken {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "Refresh token revoked"})
			return
		}
		s.Refreshes++
		if s.RotateRefresh {
			s.RefreshToken = fmt.Sprintf("refresh-%d", s.Refreshes)
		}
	default:
		writeJSON(w, 400, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	s.AccessToken = fmt.Sprintf("access-%d", s.Refreshes+1)
	if r.Form.Get("grant_type") == "authorization_code" {
		s.AccessToken = "access-login"
	}
	var tok map[string]any
	json.Unmarshal(Fixture("token.json"), &tok)
	tok["access_token"] = s.AccessToken
	tok["refresh_token"] = s.RefreshToken
	writeJSON(w, 200, tok)
}

func intParam(q url.Values, name string, def int) (int, bool) {
	v := q.Get(name)
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

// page writes a Spotify paging object over items, enforcing maxLimit.
func (s *Server) page(w http.ResponseWriter, r *http.Request, items []any, defLimit, maxLimit int) (map[string]any, bool) {
	q := r.URL.Query()
	limit, ok1 := intParam(q, "limit", defLimit)
	offset, ok2 := intParam(q, "offset", 0)
	if !ok1 || !ok2 || limit < 1 || limit > maxLimit || offset < 0 {
		apiError(w, 400, "Invalid limit")
		return nil, false
	}
	end := min(offset+limit, len(items))
	pageItems := []any{}
	if offset < len(items) {
		pageItems = items[offset:end]
	}
	link := func(off int) any {
		u := *r.URL
		u.Scheme, u.Host = "http", r.Host
		qq := u.Query()
		qq.Set("offset", strconv.Itoa(off))
		qq.Set("limit", strconv.Itoa(limit))
		u.RawQuery = qq.Encode()
		return u.String()
	}
	var next, prev any
	if offset+limit < len(items) {
		next = link(offset + limit)
	}
	if offset > 0 {
		prev = link(max(0, offset-limit))
	}
	self := *r.URL
	self.Scheme, self.Host = "http", r.Host
	return map[string]any{
		"href": self.String(), "items": pageItems, "limit": limit, "next": next,
		"offset": offset, "previous": prev, "total": len(items),
	}, true
}

func (s *Server) route(w http.ResponseWriter, r *http.Request, path string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == "GET" && path == "/me":
		w.Header().Set("Content-Type", "application/json")
		w.Write(s.Me)
	case r.Method == "GET" && path == "/me/tracks":
		s.savedList(w, r, s.SavedTracks, "track", s.Tracks)
	case r.Method == "GET" && path == "/me/albums":
		s.savedList(w, r, s.SavedAlbums, "album", s.Albums)
	case r.Method == "GET" && path == "/me/following":
		s.following(w, r)
	case r.Method == "GET" && path == "/me/playlists":
		s.myPlaylists(w, r)
	case r.Method == "GET" && path == "/me/player/recently-played":
		s.recentlyPlayed(w, r)
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "me" && parts[1] == "top":
		s.top(w, r, parts[2])
	case r.Method == "GET" && path == "/search":
		s.search(w, r)
	case len(parts) == 2 && parts[0] == "artists" && r.Method == "GET":
		s.artist(w, parts[1])
	case len(parts) == 2 && parts[0] == "tracks" && r.Method == "GET":
		raw, ok := s.Tracks[parts[1]]
		if !ok {
			apiError(w, 404, "Resource not found")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(raw)
	case len(parts) == 2 && parts[0] == "playlists" && r.Method == "GET":
		s.getPlaylist(w, parts[1])
	case len(parts) == 2 && parts[0] == "playlists" && r.Method == "PUT":
		s.changeDetails(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "playlists" && parts[2] == "items":
		s.playlistItems(w, r, parts[1])
	case r.Method == "POST" && path == "/me/playlists":
		s.createPlaylist(w, r)
	case (r.Method == "DELETE" || r.Method == "PUT") && path == "/me/library":
		s.library(w, r)
	default:
		apiError(w, 404, "Service not found")
	}
}

func (s *Server) savedList(w http.ResponseWriter, r *http.Request, saved []Saved, key string, objs map[string]json.RawMessage) {
	items := make([]any, len(saved))
	for i, sv := range saved {
		items[i] = map[string]any{"added_at": sv.AddedAt, key: objs[sv.ID]}
	}
	p, ok := s.page(w, r, items, 20, 50)
	if ok {
		writeJSON(w, 200, p)
	}
}

func (s *Server) following(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("type") != "artist" {
		apiError(w, 400, "type must be artist")
		return
	}
	limit, ok := intParam(q, "limit", 20)
	if !ok || limit < 1 || limit > 50 {
		apiError(w, 400, "Invalid limit")
		return
	}
	ids := slices.Clone(s.Followed)
	sort.Strings(ids)
	start := 0
	if after := q.Get("after"); after != "" {
		start = sort.SearchStrings(ids, after)
		if start < len(ids) && ids[start] == after {
			start++
		}
	}
	end := min(start+limit, len(ids))
	items := []any{}
	for _, id := range ids[start:end] {
		items = append(items, s.artistObject(id))
	}
	var next, after any
	if end < len(ids) {
		after = ids[end-1]
		next = fmt.Sprintf("http://%s/v1/me/following?type=artist&after=%s&limit=%d", r.Host, ids[end-1], limit)
	}
	writeJSON(w, 200, map[string]any{"artists": map[string]any{
		"href": "http://" + r.Host + r.URL.RequestURI(), "items": items, "limit": limit, "next": next,
		"cursors": map[string]any{"after": after}, "total": len(ids),
	}})
}

func (s *Server) artistObject(id string) json.RawMessage {
	raw := s.Artists[id]
	if !s.ArtistGenresEmpty {
		return raw
	}
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["genres"] = []string{}
	b, _ := json.Marshal(m)
	return b
}

func (s *Server) artist(w http.ResponseWriter, id string) {
	if _, ok := s.Artists[id]; !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		w.Write(Fixture("error_404.json"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(s.artistObject(id))
}

func (s *Server) playlistMeta(p *Playlist, host string) map[string]any {
	snapshot, items := p.view()
	m := map[string]any{
		"collaborative": p.Collaborative,
		"description":   p.Description,
		"external_urls": map[string]string{"spotify": "https://open.spotify.com/playlist/" + p.ID},
		"href":          "http://" + host + "/v1/playlists/" + p.ID,
		"id":            p.ID,
		"images":        []any{},
		"name":          p.Name,
		"owner": map[string]any{
			"display_name": p.OwnerID, "external_urls": map[string]string{"spotify": "https://open.spotify.com/user/" + p.OwnerID},
			"href": "http://" + host + "/v1/users/" + p.OwnerID, "id": p.OwnerID, "type": "user", "uri": "spotify:user:" + p.OwnerID,
		},
		"public":      p.Public,
		"snapshot_id": snapshot,
		"type":        "playlist",
		"uri":         "spotify:playlist:" + p.ID,
	}
	// Only playlists the user owns or collaborates on carry items.
	if !s.canRead(p) {
		return m
	}
	m["items"] = map[string]any{"href": "http://" + host + "/v1/playlists/" + p.ID + "/items", "total": len(items)}
	return m
}

func (s *Server) canRead(p *Playlist) bool {
	return p.OwnerID == s.MeUserID || (p.Collaborative && slices.Contains(p.Collaborators, s.MeUserID))
}

func (s *Server) myPlaylists(w http.ResponseWriter, r *http.Request) {
	items := []any{}
	for _, p := range s.Playlists {
		if !p.Unfollowed {
			items = append(items, s.playlistMeta(p, r.Host))
		}
	}
	page, ok := s.page(w, r, items, 20, 50)
	if ok {
		writeJSON(w, 200, page)
	}
}

func (s *Server) getPlaylist(w http.ResponseWriter, id string) {
	p := s.Playlist(id)
	if p == nil {
		apiError(w, 404, "Resource not found")
		return
	}
	writeJSON(w, 200, s.playlistMeta(p, s.Listener.Addr().String()))
	if p.lagLeft > 0 {
		p.lagLeft--
	}
}

func (s *Server) itemObject(uri string) json.RawMessage {
	switch {
	case uri == EpisodeURI:
		return s.Episode
	case strings.HasPrefix(uri, "spotify:local:"):
		return s.Local
	case strings.HasPrefix(uri, "spotify:track:"):
		if raw, ok := s.Tracks[strings.TrimPrefix(uri, "spotify:track:")]; ok {
			return raw
		}
	}
	return json.RawMessage("null")
}

func (s *Server) playlistItems(w http.ResponseWriter, r *http.Request, id string) {
	p := s.Playlist(id)
	if p == nil {
		apiError(w, 404, "Resource not found")
		return
	}
	if !s.canRead(p) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(403)
		w.Write(Fixture("error_403_playlist.json"))
		return
	}
	switch r.Method {
	case "GET":
		_, view := p.view()
		items := make([]any, len(view))
		for i, it := range view {
			var addedBy any
			if it.AddedBy != "" {
				addedBy = map[string]any{"id": it.AddedBy, "type": "user", "uri": "spotify:user:" + it.AddedBy,
					"href": "http://" + r.Host + "/v1/users/" + it.AddedBy, "external_urls": map[string]string{"spotify": "https://open.spotify.com/user/" + it.AddedBy}}
			}
			var addedAt any
			if it.AddedAt != "" {
				addedAt = it.AddedAt
			}
			items[i] = map[string]any{
				"added_at": addedAt, "added_by": addedBy,
				"is_local": strings.HasPrefix(it.URI, "spotify:local:"),
				"item":     s.itemObject(it.URI),
			}
		}
		page, ok := s.page(w, r, items, 20, 50)
		if ok {
			writeJSON(w, 200, page)
		}
	case "POST":
		s.beforeChange(p)
		s.addItems(w, r, p)
	case "DELETE":
		s.beforeChange(p)
		s.removeItems(w, r, p)
	case "PUT":
		s.beforeChange(p)
		s.reorderItems(w, r, p)
	default:
		apiError(w, 405, "Method not allowed")
	}
}

func (s *Server) recentlyPlayed(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, ok := intParam(q, "limit", 20)
	if !ok || limit < 1 || limit > 50 {
		apiError(w, 400, "Invalid limit")
		return
	}
	var after int64
	if v := q.Get("after"); v != "" {
		after, _ = strconv.ParseInt(v, 10, 64)
	}
	plays := slices.Clone(s.Plays)
	sort.Slice(plays, func(i, j int) bool { return plays[i].PlayedAt.After(plays[j].PlayedAt) })
	var sel []Play
	for _, p := range plays {
		if p.PlayedAt.UnixMilli() > after {
			sel = append(sel, p)
		}
	}
	if after > 0 && len(sel) > limit {
		sel = sel[len(sel)-limit:]
	} else if len(sel) > limit {
		sel = sel[:limit]
	}
	items := []any{}
	for _, p := range sel {
		var ctx any
		if p.ContextURI != "" {
			kind, _, _ := strings.Cut(strings.TrimPrefix(p.ContextURI, "spotify:"), ":")
			ctx = map[string]any{"type": kind, "uri": p.ContextURI, "href": nil, "external_urls": map[string]string{}}
		}
		items = append(items, map[string]any{"track": s.Tracks[p.TrackID], "played_at": p.PlayedAt.UTC().Format("2006-01-02T15:04:05.000Z"), "context": ctx})
	}
	cursors := any(nil)
	if len(sel) > 0 {
		cursors = map[string]string{
			"after":  strconv.FormatInt(sel[0].PlayedAt.UnixMilli(), 10),
			"before": strconv.FormatInt(sel[len(sel)-1].PlayedAt.UnixMilli(), 10),
		}
	}
	writeJSON(w, 200, map[string]any{"href": "http://" + r.Host + r.URL.RequestURI(), "items": items, "limit": limit, "next": nil, "cursors": cursors})
}

func (s *Server) top(w http.ResponseWriter, r *http.Request, kind string) {
	tr := r.URL.Query().Get("time_range")
	if tr == "" {
		tr = "medium_term"
	}
	if tr != "short_term" && tr != "medium_term" && tr != "long_term" {
		apiError(w, 400, "Invalid time range")
		return
	}
	var items []any
	for _, id := range s.Top[kind+"/"+tr] {
		switch kind {
		case "tracks":
			items = append(items, s.Tracks[id])
		case "artists":
			items = append(items, s.artistObject(id))
		default:
			apiError(w, 400, "Invalid type")
			return
		}
	}
	page, ok := s.page(w, r, items, 20, 50)
	if ok {
		writeJSON(w, 200, page)
	}
}

// search matches q case-insensitively against "artist title" of fixture
// tracks, honouring track:/artist: field filters loosely.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("type") != "track" {
		apiError(w, 400, "Only type=track is faked")
		return
	}
	terms := strings.Fields(strings.ToLower(q.Get("q")))
	for i, t := range terms {
		_, after, found := strings.Cut(t, ":")
		if found {
			terms[i] = after
		}
		terms[i] = strings.Trim(terms[i], `"`)
	}
	ids := make([]string, 0, len(s.Tracks))
	for id := range s.Tracks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var items []any
	for _, id := range ids {
		var t struct {
			Name    string `json:"name"`
			Artists []struct {
				Name string `json:"name"`
			} `json:"artists"`
		}
		json.Unmarshal(s.Tracks[id], &t)
		hay := strings.ToLower(t.Name)
		for _, a := range t.Artists {
			hay += " " + strings.ToLower(a.Name)
		}
		match := len(terms) > 0
		for _, term := range terms {
			if term != "" && !strings.Contains(hay, term) {
				match = false
			}
		}
		if match {
			items = append(items, s.Tracks[id])
		}
	}
	page, ok := s.page(w, r, items, 5, 10)
	if ok {
		writeJSON(w, 200, map[string]any{"tracks": page})
	}
}

// AddSynthTracks adds n generated tracks, each by its own generated artist,
// to the catalog and returns their IDs. Used to exercise pagination.
func (s *Server) AddSynthTracks(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var base map[string]any
	json.Unmarshal(s.Tracks[TrackMaria], &base)
	var baseArtist map[string]any
	json.Unmarshal(s.Artists[ArtistKhruangbin], &baseArtist)
	start := len(s.Tracks)
	ids := make([]string, n)
	for i := range n {
		num := start + i
		id := fmt.Sprintf("synthtrack%012d", num)
		aid := fmt.Sprintf("synthartist%011d", num)
		artist := map[string]any{"id": aid, "name": fmt.Sprintf("Synth Artist %d", num), "type": "artist", "uri": "spotify:artist:" + aid,
			"href": "https://api.spotify.com/v1/artists/" + aid, "external_urls": map[string]string{"spotify": "https://open.spotify.com/artist/" + aid}}
		t := map[string]any{}
		for k, v := range base {
			t[k] = v
		}
		t["id"], t["name"], t["uri"] = id, fmt.Sprintf("Synth Track %d", num), "spotify:track:"+id
		t["artists"] = []any{artist}
		t["external_ids"] = map[string]string{"isrc": fmt.Sprintf("QZSYN%07d", num)}
		raw, _ := json.Marshal(t)
		s.Tracks[id] = raw
		full := map[string]any{}
		for k, v := range baseArtist {
			full[k] = v
		}
		for k, v := range artist {
			full[k] = v
		}
		full["genres"] = []string{"synthwave"}
		rawA, _ := json.Marshal(full)
		s.Artists[aid] = rawA
		ids[i] = id
	}
	return ids
}

// SynthArtistID is the artist AddSynthTracks created for a synthetic track.
func SynthArtistID(trackID string) string {
	return "synthartist" + strings.TrimPrefix(trackID, "synthtrack")[1:]
}
