package spotify

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Page sizes are the documented maximums for each endpoint.
const (
	LibraryPageSize  = 50
	PlaylistPageSize = 50
	SearchPageSize   = 10
)

func pageQuery(limit, offset int) url.Values {
	return url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
}

func (c *Client) Me(ctx context.Context) (*User, error) {
	var u User
	return &u, c.Do(ctx, http.MethodGet, "/me", nil, nil, &u)
}

func (c *Client) SavedTracks(ctx context.Context, offset int) (*Page[SavedTrack], error) {
	var p Page[SavedTrack]
	return &p, c.Do(ctx, http.MethodGet, "/me/tracks", pageQuery(LibraryPageSize, offset), nil, &p)
}

func (c *Client) SavedAlbums(ctx context.Context, offset int) (*Page[SavedAlbum], error) {
	var p Page[SavedAlbum]
	return &p, c.Do(ctx, http.MethodGet, "/me/albums", pageQuery(LibraryPageSize, offset), nil, &p)
}

func (c *Client) FollowedArtists(ctx context.Context, after string) (*CursorPage[Artist], error) {
	q := url.Values{"type": {"artist"}, "limit": {strconv.Itoa(LibraryPageSize)}}
	if after != "" {
		q.Set("after", after)
	}
	var resp struct {
		Artists CursorPage[Artist] `json:"artists"`
	}
	return &resp.Artists, c.Do(ctx, http.MethodGet, "/me/following", q, nil, &resp)
}

// MyPlaylists lists every playlist in the user's library, owned or followed.
func (c *Client) MyPlaylists(ctx context.Context, offset int) (*Page[Playlist], error) {
	var p Page[Playlist]
	return &p, c.Do(ctx, http.MethodGet, "/me/playlists", pageQuery(LibraryPageSize, offset), nil, &p)
}

func (c *Client) Playlist(ctx context.Context, id string) (*Playlist, error) {
	var p Playlist
	q := url.Values{"fields": {"id,name,description,uri,snapshot_id,owner(id,display_name,uri),public,collaborative,items(total)"}}
	return &p, c.Do(ctx, http.MethodGet, "/playlists/"+url.PathEscape(id), q, nil, &p)
}

func (c *Client) PlaylistItems(ctx context.Context, id string, offset int) (*Page[PlaylistItem], error) {
	var p Page[PlaylistItem]
	q := pageQuery(PlaylistPageSize, offset)
	q.Set("additional_types", "track,episode")
	return &p, c.Do(ctx, http.MethodGet, "/playlists/"+url.PathEscape(id)+"/items", q, nil, &p)
}

func (c *Client) Artist(ctx context.Context, id string) (*Artist, error) {
	var a Artist
	return &a, c.Do(ctx, http.MethodGet, "/artists/"+url.PathEscape(id), nil, nil, &a)
}

func (c *Client) Track(ctx context.Context, id string) (*Track, error) {
	var t Track
	return &t, c.Do(ctx, http.MethodGet, "/tracks/"+url.PathEscape(id), nil, nil, &t)
}

// RecentlyPlayed returns plays after the given Unix-millisecond cursor
// (0 for the most recent page).
func (c *Client) RecentlyPlayed(ctx context.Context, afterMS int64) (*CursorPage[PlayHistory], error) {
	q := url.Values{"limit": {"50"}}
	if afterMS > 0 {
		q.Set("after", strconv.FormatInt(afterMS, 10))
	}
	var p CursorPage[PlayHistory]
	return &p, c.Do(ctx, http.MethodGet, "/me/player/recently-played", q, nil, &p)
}

func (c *Client) TopArtists(ctx context.Context, timeRange string, offset int) (*Page[Artist], error) {
	q := pageQuery(LibraryPageSize, offset)
	q.Set("time_range", timeRange)
	var p Page[Artist]
	return &p, c.Do(ctx, http.MethodGet, "/me/top/artists", q, nil, &p)
}

func (c *Client) TopTracks(ctx context.Context, timeRange string, offset int) (*Page[Track], error) {
	q := pageQuery(LibraryPageSize, offset)
	q.Set("time_range", timeRange)
	var p Page[Track]
	return &p, c.Do(ctx, http.MethodGet, "/me/top/tracks", q, nil, &p)
}

// SearchTracks runs a catalog track search. Development mode caps limit at 10.
func (c *Client) SearchTracks(ctx context.Context, query string, limit int) ([]Track, error) {
	if limit <= 0 || limit > SearchPageSize {
		limit = SearchPageSize
	}
	q := url.Values{"q": {query}, "type": {"track"}, "limit": {strconv.Itoa(limit)}}
	var resp struct {
		Tracks Page[Track] `json:"tracks"`
	}
	if err := c.Do(ctx, http.MethodGet, "/search", q, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Tracks.Items, nil
}

// MaxItemsPerWrite is the most items one add or remove request takes.
const MaxItemsPerWrite = 100

type snapshotResp struct {
	SnapshotID string `json:"snapshot_id"`
}

// AddItems inserts uris (at most 100) at position, or appends them when
// position is nil, and returns the new snapshot.
func (c *Client) AddItems(ctx context.Context, id string, uris []string, position *int) (string, error) {
	body := map[string]any{"uris": uris}
	if position != nil {
		body["position"] = *position
	}
	var r snapshotResp
	err := c.Do(ctx, http.MethodPost, "/playlists/"+url.PathEscape(id)+"/items", nil, body, &r)
	return r.SnapshotID, err
}

// RemoveItems removes every occurrence of each uri (at most 100).
func (c *Client) RemoveItems(ctx context.Context, id string, uris []string, snapshot string) (string, error) {
	items := make([]map[string]string, len(uris))
	for i, u := range uris {
		items[i] = map[string]string{"uri": u}
	}
	body := map[string]any{"items": items}
	if snapshot != "" {
		body["snapshot_id"] = snapshot
	}
	var r snapshotResp
	err := c.Do(ctx, http.MethodDelete, "/playlists/"+url.PathEscape(id)+"/items", nil, body, &r)
	return r.SnapshotID, err
}

// MoveItems moves length items starting at start to before insertBefore
// (positions in the list before the move). Each item keeps its added_at.
func (c *Client) MoveItems(ctx context.Context, id string, start, insertBefore, length int, snapshot string) (string, error) {
	body := map[string]any{"range_start": start, "insert_before": insertBefore, "range_length": length}
	if snapshot != "" {
		body["snapshot_id"] = snapshot
	}
	var r snapshotResp
	err := c.Do(ctx, http.MethodPut, "/playlists/"+url.PathEscape(id)+"/items", nil, body, &r)
	return r.SnapshotID, err
}

// CreatePlaylist creates a playlist owned by the user.
func (c *Client) CreatePlaylist(ctx context.Context, name, description string, public bool) (*Playlist, error) {
	var p Playlist
	body := map[string]any{"name": name, "description": description, "public": public}
	return &p, c.Do(ctx, http.MethodPost, "/me/playlists", nil, body, &p)
}

// ChangeDetails sets a playlist's name, description and visibility (nil
// leaves one as is).
func (c *Client) ChangeDetails(ctx context.Context, id string, name, description *string, public *bool) error {
	body := map[string]any{}
	if name != nil {
		body["name"] = *name
	}
	if description != nil {
		body["description"] = *description
	}
	if public != nil {
		body["public"] = *public
	}
	return c.Do(ctx, http.MethodPut, "/playlists/"+url.PathEscape(id), nil, body, nil)
}

// MaxLibraryURIs is the most URIs one /me/library request takes.
const MaxLibraryURIs = 40

// RemoveFromLibrary removes items from the user's library (at most
// MaxLibraryURIs). For a playlist the user owns this is what deleting it in
// the Spotify app does: Spotify has no playlist delete, so the playlist is
// unfollowed, keeps existing (and opening for anyone with its link while it
// is public), and can be added back with SaveToLibrary.
func (c *Client) RemoveFromLibrary(ctx context.Context, uris []string) error {
	return c.Do(ctx, http.MethodDelete, "/me/library", url.Values{"uris": {strings.Join(uris, ",")}}, nil, nil)
}

// SaveToLibrary adds items to the user's library (at most MaxLibraryURIs);
// for a playlist the user removed, it brings the playlist back.
func (c *Client) SaveToLibrary(ctx context.Context, uris []string) error {
	return c.Do(ctx, http.MethodPut, "/me/library", url.Values{"uris": {strings.Join(uris, ",")}}, nil, nil)
}
