package spotify

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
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
