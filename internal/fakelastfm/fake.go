// Package fakelastfm is an httptest stand-in for the Last.fm API methods
// spindle uses, rendering responses in Last.fm's JSON shapes.
package fakelastfm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

type Tag struct {
	Name  string
	Count int
}

type Similar struct {
	Artist string
	Track  string
	Match  float64
}

type Server struct {
	*httptest.Server
	mu sync.Mutex

	APIKey string
	// Keys are lower-cased artist names, or "artist\ttrack" for tracks.
	ArtistTags   map[string][]Tag
	TrackTags    map[string][]Tag
	ArtistSim    map[string][]Similar
	TrackSim     map[string][]Similar
	Corrections  map[string]string // lower-cased name -> Last.fm spelling
	Requests     []string
	FailNext     []int    // Last.fm error codes to return, in order
	RawNext      []string // bodies to return as they are, after FailNext
	SingleObject bool     // render one-element lists as a bare object
}

func New() *Server {
	s := &Server{
		APIKey:      "lfm-key",
		ArtistTags:  map[string][]Tag{},
		TrackTags:   map[string][]Tag{},
		ArtistSim:   map[string][]Similar{},
		TrackSim:    map[string][]Similar{},
		Corrections: map[string]string{},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func (s *Server) BaseURL() string { return s.URL + "/2.0/" }

func (s *Server) Lock()   { s.mu.Lock() }
func (s *Server) Unlock() { s.mu.Unlock() }

func (s *Server) RequestLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Requests...)
}

// CountMethod counts requests for a Last.fm method, e.g. "artist.getTopTags".
func (s *Server) CountMethod(method string) int {
	n := 0
	for _, r := range s.RequestLog() {
		if strings.HasPrefix(r, method+" ") {
			n++
		}
	}
	return n
}

func Key(artist string) string { return strings.ToLower(strings.TrimSpace(artist)) }

func TrackKey(artist, track string) string { return Key(artist) + "\t" + Key(track) }

var messages = map[int]string{
	6:  "The artist you supplied could not be found",
	10: "Invalid API key - You must be granted a valid key by last.fm",
	11: "Service Offline - This service is temporarily offline. Try again later.",
	29: "Rate Limit Exceeded - Your IP has made too many requests in a short period",
}

func writeError(w http.ResponseWriter, code int) {
	status := http.StatusOK
	switch code {
	case 10:
		status = http.StatusForbidden
	case 29:
		status = http.StatusTooManyRequests
	case 11:
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": code, "message": messages[code], "links": []any{}})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	method := q.Get("method")
	artist, track := q.Get("artist"), q.Get("track")
	s.Requests = append(s.Requests, method+" "+artist+"|"+track)
	if q.Get("api_key") != s.APIKey {
		writeError(w, 10)
		return
	}
	if q.Get("format") != "json" {
		http.Error(w, "xml not faked", http.StatusBadRequest)
		return
	}
	if len(s.FailNext) > 0 {
		code := s.FailNext[0]
		s.FailNext = s.FailNext[1:]
		writeError(w, code)
		return
	}
	if len(s.RawNext) > 0 {
		body := s.RawNext[0]
		s.RawNext = s.RawNext[1:]
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
		return
	}
	name := artist
	if c, ok := s.Corrections[Key(artist)]; ok && q.Get("autocorrect") == "1" {
		name = c
	}
	var body any
	switch method {
	case "artist.getTopTags":
		tags, ok := s.ArtistTags[Key(name)]
		if !ok {
			writeError(w, 6)
			return
		}
		body = map[string]any{"toptags": map[string]any{"tag": s.many(renderTags(tags)), "@attr": map[string]string{"artist": name}}}
	case "track.getTopTags":
		tags, ok := s.TrackTags[TrackKey(name, track)]
		if !ok {
			writeError(w, 6)
			return
		}
		body = map[string]any{"toptags": map[string]any{"tag": s.many(renderTags(tags)), "@attr": map[string]string{"artist": name, "track": track}}}
	case "artist.getSimilar":
		sim, ok := s.ArtistSim[Key(name)]
		if !ok {
			writeError(w, 6)
			return
		}
		var items []any
		for _, a := range sim {
			items = append(items, map[string]any{
				"name": a.Artist, "mbid": "", "match": jsonFloatString(a.Match),
				"url":   "https://www.last.fm/music/" + strings.ReplaceAll(a.Artist, " ", "+"),
				"image": []any{map[string]string{"#text": "", "size": "small"}}, "streamable": "0",
			})
		}
		body = map[string]any{"similarartists": map[string]any{"artist": s.many(items), "@attr": map[string]string{"artist": name}}}
	case "track.getSimilar":
		sim, ok := s.TrackSim[TrackKey(name, track)]
		if !ok {
			writeError(w, 6)
			return
		}
		var items []any
		for _, t := range sim {
			items = append(items, map[string]any{
				"name": t.Track, "playcount": 1000, "mbid": "", "match": t.Match,
				"url":        "https://www.last.fm/music/" + strings.ReplaceAll(t.Artist, " ", "+") + "/_/" + strings.ReplaceAll(t.Track, " ", "+"),
				"streamable": map[string]string{"#text": "0", "fulltrack": "0"}, "duration": 200,
				"artist": map[string]string{"name": t.Artist, "mbid": "", "url": "https://www.last.fm/music/" + strings.ReplaceAll(t.Artist, " ", "+")},
				"image":  []any{},
			})
		}
		body = map[string]any{"similartracks": map[string]any{"track": s.many(items), "@attr": map[string]string{"artist": name}}}
	default:
		writeError(w, 3)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

func renderTags(tags []Tag) []any {
	out := make([]any, 0, len(tags))
	for _, t := range tags {
		out = append(out, map[string]any{"count": t.Count, "name": t.Name, "url": "https://www.last.fm/tag/" + strings.ReplaceAll(t.Name, " ", "+")})
	}
	return out
}

// many renders a list, or with SingleObject a lone element as an object.
func (s *Server) many(items []any) any {
	if items == nil {
		return []any{}
	}
	if s.SingleObject && len(items) == 1 {
		return items[0]
	}
	return items
}

// jsonFloatString renders match the way artist.getSimilar does: as a string.
func jsonFloatString(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

// Seed fills tags and similarity data for the fakespotify fixture artists.
func (s *Server) Seed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ArtistTags[Key("Khruangbin")] = []Tag{{"psychedelic", 100}, {"funk", 71}, {"Psychedelic Rock", 52}, {"seen live", 3}}
	s.ArtistTags[Key("Bonobo")] = []Tag{{"electronic", 100}, {"downtempo", 92}, {"chillout", 80}, {"trip-hop", 61}}
	s.ArtistTags[Key("Leon Bridges")] = []Tag{{"soul", 100}, {"rnb", 60}}
	s.ArtistTags[Key("Floating Points")] = []Tag{{"electronic", 100}, {"jazz", 55}}
	s.ArtistTags[Key("Pharoah Sanders")] = []Tag{{"jazz", 100}, {"spiritual jazz", 90}, {"free jazz", 70}}
	s.ArtistTags[Key("Men I Trust")] = []Tag{{"dream pop", 100}, {"indie pop", 64}}
	s.ArtistTags[Key("Tycho")] = []Tag{{"chillwave", 100}, {"electronic", 85}}
	s.ArtistSim[Key("Khruangbin")] = []Similar{{Artist: "Men I Trust", Match: 1}, {Artist: "Leon Bridges", Match: 0.82}, {Artist: "Bonobo", Match: 0.61}, {Artist: "Tycho", Match: 0.4}}
	s.ArtistSim[Key("Bonobo")] = []Similar{{Artist: "Tycho", Match: 1}, {Artist: "Four Tet", Match: 0.9}, {Artist: "Khruangbin", Match: 0.3}}
	s.ArtistSim[Key("Pharoah Sanders")] = []Similar{{Artist: "Alice Coltrane", Match: 1}, {Artist: "Floating Points", Match: 0.7}}
	s.TrackSim[TrackKey("Khruangbin", "Maria También")] = []Similar{{Artist: "Men I Trust", Track: "Show Me How", Match: 1}, {Artist: "Khruangbin", Track: "Texas Sun", Match: 0.74}}
	s.TrackTags[TrackKey("Khruangbin", "Maria También")] = []Tag{{"psychedelic", 100}, {"summer", 40}}
}
