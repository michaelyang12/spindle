// Package lastfm is a small client for the Last.fm API methods spindle uses:
// artist.getTopTags, artist.getSimilar, track.getTopTags and track.getSimilar.
package lastfm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const DefaultBaseURL = "https://ws.audioscrobbler.com/2.0/"

// Last.fm error codes (https://www.last.fm/api/errorcodes).
const (
	codeInvalidParams   = 6 // also "artist/track not found"
	codeOperationFailed = 8
	codeInvalidKey      = 10
	codeOffline         = 11
	codeTemporary       = 16
	codeSuspendedKey    = 26
	codeRateLimit       = 29
)

// ErrBadKey means Last.fm rejected the API key.
var ErrBadKey = errors.New("Last.fm rejected the API key")

// ErrNoKey means no Last.fm API key is configured.
var ErrNoKey = errors.New("no Last.fm API key configured")

type Error struct {
	Status  int
	Code    int
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Last.fm error %d", e.Code)
	}
	return fmt.Sprintf("Last.fm error %d: %s", e.Code, e.Message)
}

func (e *Error) Is(target error) bool {
	return target == ErrBadKey && (e.Code == codeInvalidKey || e.Code == codeSuspendedKey)
}

// IsNotFound reports whether Last.fm does not know the artist or track.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == codeInvalidParams
}

// DecodeError is a response that did not have the expected shape.
type DecodeError struct {
	Method string
	Err    error
}

func (e *DecodeError) Error() string { return "decoding Last.fm " + e.Method + ": " + e.Err.Error() }
func (e *DecodeError) Unwrap() error { return e.Err }

// IsUnavailable reports whether Last.fm kept failing on its side (server
// errors, "operation failed", "service offline", "temporarily unavailable")
// through the client's retries.
func IsUnavailable(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status >= 500 || e.Code == codeOperationFailed || e.Code == codeOffline || e.Code == codeTemporary)
}

// RateLimitError means Last.fm kept refusing requests for being too fast.
type RateLimitError struct{ Message string }

func (e *RateLimitError) Error() string { return "Last.fm rate limit: " + e.Message }

// DefaultMinInterval keeps to the roughly 5 requests per second Last.fm
// allows.
const DefaultMinInterval = 200 * time.Millisecond

type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
	// MinInterval spaces requests out; Last.fm asks for about 5 per second.
	MinInterval time.Duration
	Sleep       func(context.Context, time.Duration) error

	mu       sync.Mutex
	next     time.Time
	requests int64
}

func New(apiKey string) *Client {
	return &Client{BaseURL: DefaultBaseURL, APIKey: apiKey, MinInterval: DefaultMinInterval}
}

func (c *Client) Requests() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

// throttle waits for this request's turn.
func (c *Client) throttle(ctx context.Context) error {
	c.mu.Lock()
	now := time.Now()
	at := c.next
	if at.Before(now) {
		at = now
	}
	c.next = at.Add(c.MinInterval)
	c.requests++
	c.mu.Unlock()
	return c.sleep(ctx, time.Until(at))
}

// call runs a GET request for method, retrying temporary failures and rate
// limits with backoff, and decodes the body into out.
func (c *Client) call(ctx context.Context, method string, params url.Values, out any) error {
	if c.APIKey == "" {
		return ErrNoKey
	}
	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q.Set("method", method)
	q.Set("api_key", c.APIKey)
	q.Set("format", "json")
	q.Set("autocorrect", "1")
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	backoff := time.Second
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			if err := c.sleep(ctx, backoff); err != nil {
				return err
			}
			backoff *= 2
		}
		if err := c.throttle(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "spindle (+https://github.com/michaelyang12/spindle)")
		resp, err := hc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			last = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if err != nil {
			last = err
			continue
		}
		var apiErr struct {
			Error   int    `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != 0 {
			e := &Error{Status: resp.StatusCode, Code: apiErr.Error, Message: apiErr.Message}
			switch e.Code {
			case codeRateLimit:
				last = &RateLimitError{Message: e.Message}
				continue
			case codeOperationFailed, codeOffline, codeTemporary:
				last = e
				continue
			}
			return e
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			last = &RateLimitError{Message: resp.Status}
			continue
		}
		if resp.StatusCode >= 500 {
			last = &Error{Status: resp.StatusCode, Message: resp.Status}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return &Error{Status: resp.StatusCode, Message: strings.TrimSpace(resp.Status + " " + string(bytes.TrimSpace(body)))}
		}
		if err := json.Unmarshal(body, out); err != nil {
			return &DecodeError{Method: method, Err: err}
		}
		return nil
	}
	return last
}

// list decodes a JSON array, or a single object Last.fm sometimes sends in
// its place when there is exactly one entry. A string (Last.fm sends "" or
// whitespace for no entries) is an empty list.
type list[T any] []T

func (l *list[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0 || bytes.Equal(b, []byte("null")) || b[0] == '"':
		*l = nil
		return nil
	case b[0] == '[':
		var s []T
		err := json.Unmarshal(b, &s)
		*l = s
		return err
	}
	var one T
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*l = []T{one}
	return nil
}

// number accepts a JSON number or a numeric string ("0.75"), as Last.fm
// uses both.
type number float64

func (n *number) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(b)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("not a number: %s", b)
	}
	*n = number(f)
	return nil
}

type Tag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type Similar struct {
	Artist string  `json:"artist"`
	Track  string  `json:"track,omitempty"`
	Match  float64 `json:"match"`
	MBID   string  `json:"mbid,omitempty"`
}

type rawTag struct {
	Name  string `json:"name"`
	Count number `json:"count"`
}

type tagsResponse struct {
	TopTags struct {
		Tag  list[rawTag] `json:"tag"`
		Attr struct {
			Artist string `json:"artist"`
			Track  string `json:"track"`
		} `json:"@attr"`
	} `json:"toptags"`
}

func (r *tagsResponse) tags() []Tag {
	out := make([]Tag, 0, len(r.TopTags.Tag))
	for _, t := range r.TopTags.Tag {
		name := strings.TrimSpace(t.Name)
		if name != "" {
			out = append(out, Tag{Name: name, Count: int(t.Count)})
		}
	}
	return out
}

// ArtistTopTags returns an artist's tags, strongest first, and the artist
// name as Last.fm spells it after autocorrection.
func (c *Client) ArtistTopTags(ctx context.Context, artist string) ([]Tag, string, error) {
	var r tagsResponse
	if err := c.call(ctx, "artist.getTopTags", url.Values{"artist": {artist}}, &r); err != nil {
		return nil, "", err
	}
	return r.tags(), r.TopTags.Attr.Artist, nil
}

// TrackTopTags returns a track's tags, strongest first.
func (c *Client) TrackTopTags(ctx context.Context, artist, track string) ([]Tag, error) {
	var r tagsResponse
	if err := c.call(ctx, "track.getTopTags", url.Values{"artist": {artist}, "track": {track}}, &r); err != nil {
		return nil, err
	}
	return r.tags(), nil
}

// ArtistSimilar returns up to limit similar artists, best match first.
func (c *Client) ArtistSimilar(ctx context.Context, artist string, limit int) ([]Similar, error) {
	var r struct {
		SimilarArtists struct {
			Artist list[struct {
				Name  string `json:"name"`
				MBID  string `json:"mbid"`
				Match number `json:"match"`
			}] `json:"artist"`
		} `json:"similarartists"`
	}
	if err := c.call(ctx, "artist.getSimilar", url.Values{"artist": {artist}, "limit": {strconv.Itoa(limit)}}, &r); err != nil {
		return nil, err
	}
	out := make([]Similar, 0, len(r.SimilarArtists.Artist))
	for _, a := range r.SimilarArtists.Artist {
		if a.Name != "" {
			out = append(out, Similar{Artist: a.Name, Match: float64(a.Match), MBID: a.MBID})
		}
	}
	return out, nil
}

// TrackSimilar returns up to limit similar tracks, best match first.
func (c *Client) TrackSimilar(ctx context.Context, artist, track string, limit int) ([]Similar, error) {
	var r struct {
		SimilarTracks struct {
			Track list[struct {
				Name   string `json:"name"`
				MBID   string `json:"mbid"`
				Match  number `json:"match"`
				Artist struct {
					Name string `json:"name"`
				} `json:"artist"`
			}] `json:"track"`
		} `json:"similartracks"`
	}
	if err := c.call(ctx, "track.getSimilar", url.Values{"artist": {artist}, "track": {track}, "limit": {strconv.Itoa(limit)}}, &r); err != nil {
		return nil, err
	}
	out := make([]Similar, 0, len(r.SimilarTracks.Track))
	for _, t := range r.SimilarTracks.Track {
		if t.Name != "" && t.Artist.Name != "" {
			out = append(out, Similar{Artist: t.Artist.Name, Track: t.Name, Match: float64(t.Match), MBID: t.MBID})
		}
	}
	return out, nil
}
