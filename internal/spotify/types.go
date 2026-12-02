package spotify

import (
	"encoding/json"
	"html"
	"strings"
)

// Object types keep the exact JSON they were decoded from in Raw, so the
// database can store it verbatim.

type Image struct {
	URL    string `json:"url"`
	Height int    `json:"height"`
	Width  int    `json:"width"`
}

type ExternalURLs struct {
	Spotify string `json:"spotify"`
}

type User struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	URI         string `json:"uri"`
}

type SimpleArtist struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URI  string `json:"uri"`
}

type Artist struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	URI          string          `json:"uri"`
	Genres       []string        `json:"genres"`
	Images       []Image         `json:"images"`
	ExternalURLs ExternalURLs    `json:"external_urls"`
	Raw          json.RawMessage `json:"-"`
}

func (a *Artist) UnmarshalJSON(b []byte) error {
	type plain Artist
	if err := json.Unmarshal(b, (*plain)(a)); err != nil {
		return err
	}
	a.Raw = append(json.RawMessage(nil), b...)
	return nil
}

type Album struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	URI                  string         `json:"uri"`
	AlbumType            string         `json:"album_type"`
	ReleaseDate          string         `json:"release_date"`
	ReleaseDatePrecision string         `json:"release_date_precision"`
	TotalTracks          int            `json:"total_tracks"`
	Artists              []SimpleArtist `json:"artists"`
	Images               []Image        `json:"images"`
	// Tracks is only present on full album objects (saved albums, GET /albums/{id}).
	Tracks *struct {
		Total int `json:"total"`
	} `json:"tracks"`
	Raw json.RawMessage `json:"-"`
}

func (a *Album) UnmarshalJSON(b []byte) error {
	type plain Album
	if err := json.Unmarshal(b, (*plain)(a)); err != nil {
		return err
	}
	a.Raw = append(json.RawMessage(nil), b...)
	return nil
}

func (a *Album) Full() bool { return a.Tracks != nil }

// Track also decodes episodes and local files found in playlists; check Type
// and IsLocal before treating it as a catalog track.
type Track struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	URI         string         `json:"uri"`
	Type        string         `json:"type"`
	Album       Album          `json:"album"`
	Artists     []SimpleArtist `json:"artists"`
	DurationMS  int            `json:"duration_ms"`
	Explicit    bool           `json:"explicit"`
	DiscNumber  int            `json:"disc_number"`
	TrackNumber int            `json:"track_number"`
	IsLocal     bool           `json:"is_local"`
	ExternalIDs struct {
		ISRC string `json:"isrc"`
	} `json:"external_ids"`
	Raw json.RawMessage `json:"-"`
}

func (t *Track) UnmarshalJSON(b []byte) error {
	type plain Track
	if err := json.Unmarshal(b, (*plain)(t)); err != nil {
		return err
	}
	t.Raw = append(json.RawMessage(nil), b...)
	return nil
}

// IsCatalogTrack reports whether t is a Spotify catalog track that can be
// stored in the tracks table (not an episode, local file or unavailable item).
func (t *Track) IsCatalogTrack() bool {
	return t != nil && t.ID != "" && !t.IsLocal && (t.Type == "" || t.Type == "track")
}

type Page[T any] struct {
	Href   string `json:"href"`
	Items  []T    `json:"items"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
	Total  int    `json:"total"`
	Next   string `json:"next"`
}

type Cursors struct {
	After  string `json:"after"`
	Before string `json:"before"`
}

type CursorPage[T any] struct {
	Href    string  `json:"href"`
	Items   []T     `json:"items"`
	Limit   int     `json:"limit"`
	Total   int     `json:"total"`
	Next    string  `json:"next"`
	Cursors Cursors `json:"cursors"`
}

type SavedTrack struct {
	AddedAt string `json:"added_at"`
	Track   Track  `json:"track"`
}

type SavedAlbum struct {
	AddedAt string `json:"added_at"`
	Album   Album  `json:"album"`
}

type ItemsRef struct {
	Href  string `json:"href"`
	Total int    `json:"total"`
}

type Playlist struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	URI           string `json:"uri"`
	SnapshotID    string `json:"snapshot_id"`
	Owner         User   `json:"owner"`
	Public        *bool  `json:"public"`
	Collaborative bool   `json:"collaborative"`
	// Items replaced tracks in February 2026; Tracks is read as a fallback.
	Items  *ItemsRef       `json:"items"`
	Tracks *ItemsRef       `json:"tracks"`
	Raw    json.RawMessage `json:"-"`
}

func (p *Playlist) UnmarshalJSON(b []byte) error {
	type plain Playlist
	if err := json.Unmarshal(b, (*plain)(p)); err != nil {
		return err
	}
	// Spotify returns descriptions HTML-escaped ("Mike&#x27;s mix").
	p.Description = html.UnescapeString(p.Description)
	p.Raw = append(json.RawMessage(nil), b...)
	return nil
}

func (p *Playlist) Total() int {
	if p.Items != nil {
		return p.Items.Total
	}
	if p.Tracks != nil {
		return p.Tracks.Total
	}
	return 0
}

type PlaylistItem struct {
	AddedAt *string `json:"added_at"`
	AddedBy *User   `json:"added_by"`
	IsLocal bool    `json:"is_local"`
	Item    *Track  `json:"item"`
	// Track is the pre-2026 key, read only when item is absent.
	Track *Track `json:"track"`
}

func (pi *PlaylistItem) Entry() *Track {
	if pi.Item != nil {
		return pi.Item
	}
	return pi.Track
}

type Context struct {
	Type string `json:"type"`
	URI  string `json:"uri"`
}

type PlayHistory struct {
	Track    Track    `json:"track"`
	PlayedAt string   `json:"played_at"`
	Context  *Context `json:"context"`
}

// ParseURI splits "spotify:track:ID" into ("track", "ID").
func ParseURI(uri string) (kind, id string, ok bool) {
	parts := strings.Split(uri, ":")
	if len(parts) != 3 || parts[0] != "spotify" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func TrackURI(id string) string { return "spotify:track:" + id }

func PlaylistURI(id string) string { return "spotify:playlist:" + id }
