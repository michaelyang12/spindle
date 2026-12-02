package fakespotify

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (s *Server) validURI(uri string) bool {
	id, ok := strings.CutPrefix(uri, "spotify:track:")
	if ok {
		_, found := s.Tracks[id]
		return found
	}
	return uri == EpisodeURI
}

func (s *Server) changed(p *Playlist) {
	p.Snapshot = s.NewSnapshot()
	if s.StaleReads > 0 && p.lagged != nil {
		p.lagLeft = s.StaleReads
	}
}

// beforeChange records the view reads keep serving after a change when
// StaleReads is set; a stale view already due is kept.
func (s *Server) beforeChange(p *Playlist) {
	if s.StaleReads > 0 && p.lagLeft == 0 {
		p.lagged = &lagView{snapshot: p.Snapshot, items: slices.Clone(p.Items)}
	}
}

func (s *Server) addItems(w http.ResponseWriter, r *http.Request, p *Playlist) {
	var body struct {
		URIs     []string `json:"uris"`
		Position *int     `json:"position"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, 400, "Error parsing JSON.")
		return
	}
	if len(body.URIs) == 0 || len(body.URIs) > 100 {
		apiError(w, 400, "You can add a maximum of 100 items per request.")
		return
	}
	var add []Item
	now := time.Now().UTC().Format(time.RFC3339)
	for _, u := range body.URIs {
		if !s.validURI(u) {
			apiError(w, 400, "Payload contains a non-existing ID")
			return
		}
		add = append(add, Item{URI: u, AddedAt: now, AddedBy: s.MeUserID})
	}
	pos := len(p.Items)
	if body.Position != nil {
		if *body.Position < 0 || *body.Position > len(p.Items) {
			apiError(w, 400, "Index out of bounds")
			return
		}
		pos = *body.Position
	}
	p.Items = slices.Insert(p.Items, pos, add...)
	s.changed(p)
	writeJSON(w, 201, map[string]string{"snapshot_id": p.Snapshot})
}

func (s *Server) removeItems(w http.ResponseWriter, r *http.Request, p *Playlist) {
	var body struct {
		Items []struct {
			URI string `json:"uri"`
		} `json:"items"`
		SnapshotID string `json:"snapshot_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, 400, "Error parsing JSON.")
		return
	}
	if len(body.Items) == 0 || len(body.Items) > 100 {
		apiError(w, 400, "You can remove a maximum of 100 items per request.")
		return
	}
	drop := map[string]bool{}
	for _, it := range body.Items {
		drop[it.URI] = true
	}
	p.Items = slices.DeleteFunc(p.Items, func(it Item) bool { return drop[it.URI] })
	s.changed(p)
	writeJSON(w, 200, map[string]string{"snapshot_id": p.Snapshot})
}

func (s *Server) reorderItems(w http.ResponseWriter, r *http.Request, p *Playlist) {
	var body struct {
		URIs         []string `json:"uris"`
		RangeStart   *int     `json:"range_start"`
		InsertBefore *int     `json:"insert_before"`
		RangeLength  *int     `json:"range_length"`
		SnapshotID   string   `json:"snapshot_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, 400, "Error parsing JSON.")
		return
	}
	if body.URIs != nil {
		if body.RangeStart != nil {
			apiError(w, 400, "Replace and reorder are mutually exclusive")
			return
		}
		if len(body.URIs) > 100 {
			apiError(w, 400, "You can set a maximum of 100 items per request.")
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		p.Items = nil
		for _, u := range body.URIs {
			if !s.validURI(u) {
				apiError(w, 400, "Payload contains a non-existing ID")
				return
			}
			p.Items = append(p.Items, Item{URI: u, AddedAt: now, AddedBy: s.MeUserID})
		}
		s.changed(p)
		writeJSON(w, 200, map[string]string{"snapshot_id": p.Snapshot})
		return
	}
	if body.RangeStart == nil || body.InsertBefore == nil {
		apiError(w, 400, "range_start and insert_before are required")
		return
	}
	start, before, length := *body.RangeStart, *body.InsertBefore, 1
	if body.RangeLength != nil {
		length = *body.RangeLength
	}
	n := len(p.Items)
	if start < 0 || length < 1 || start+length > n || before < 0 || before > n {
		apiError(w, 400, "Index out of bounds")
		return
	}
	moved := slices.Clone(p.Items[start : start+length])
	rest := slices.Concat(p.Items[:start], p.Items[start+length:])
	at := before
	if before > start {
		at = before - length
	}
	if before >= start && before <= start+length {
		at = start
	}
	p.Items = slices.Insert(rest, at, moved...)
	s.changed(p)
	writeJSON(w, 200, map[string]string{"snapshot_id": p.Snapshot})
}

func (s *Server) createPlaylist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		Public        *bool  `json:"public"`
		Collaborative bool   `json:"collaborative"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		apiError(w, 400, "Missing required field: name")
		return
	}
	public := true
	if body.Public != nil {
		public = *body.Public
	}
	p := &Playlist{
		ID:            fmt.Sprintf("NewPlaylist%011d", len(s.Playlists)+1),
		Name:          body.Name,
		Description:   body.Description,
		OwnerID:       s.MeUserID,
		Public:        public,
		Collaborative: body.Collaborative,
	}
	s.changed(p)
	s.Playlists = append([]*Playlist{p}, s.Playlists...)
	writeJSON(w, 201, s.playlistMeta(p, r.Host))
}

func (s *Server) changeDetails(w http.ResponseWriter, r *http.Request, id string) {
	p := s.Playlist(id)
	if p == nil {
		apiError(w, 404, "Resource not found")
		return
	}
	if p.OwnerID != s.MeUserID {
		apiError(w, 403, "Forbidden")
		return
	}
	s.beforeChange(p)
	var body struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Public      *bool   `json:"public"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, 400, "Error parsing JSON.")
		return
	}
	if body.Name != nil {
		p.Name = *body.Name
	}
	if body.Description != nil {
		p.Description = *body.Description
	}
	if body.Public != nil {
		p.Public = *body.Public
	}
	s.changed(p)
	w.WriteHeader(200)
}

// library handles PUT and DELETE /me/library for playlist URIs: removing
// one unfollows it, saving one follows it again.
func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	uris := strings.Split(r.URL.Query().Get("uris"), ",")
	if len(uris) == 0 || uris[0] == "" || len(uris) > 40 {
		apiError(w, 400, "uris: between 1 and 40 Spotify URIs required")
		return
	}
	var ps []*Playlist
	for _, u := range uris {
		id, ok := strings.CutPrefix(u, "spotify:playlist:")
		p := s.Playlist(id)
		if !ok || p == nil {
			apiError(w, 400, "Invalid uri: "+u)
			return
		}
		ps = append(ps, p)
	}
	for _, p := range ps {
		p.Unfollowed = r.Method == "DELETE"
	}
	w.WriteHeader(200)
}
