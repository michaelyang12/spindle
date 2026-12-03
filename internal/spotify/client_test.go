package spotify_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
)

type harness struct {
	fake   *fakespotify.Server
	client *spotify.Client
	store  *spotify.TokenStore
	sleeps []time.Duration
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fake := fakespotify.New()
	t.Cleanup(fake.Close)
	path := filepath.Join(t.TempDir(), "token.json")
	tok := &spotify.Token{AccessToken: "access-0", RefreshToken: "refresh-0", Scope: "user-library-read", ExpiresAt: time.Now().Add(time.Hour)}
	if err := spotify.SaveToken(path, tok); err != nil {
		t.Fatal(err)
	}
	h := &harness{fake: fake}
	h.store = &spotify.TokenStore{Path: path, Auth: &spotify.Auth{ClientID: "client", AccountsURL: fake.AccountsURL()}}
	h.client = &spotify.Client{
		BaseURL: fake.APIURL(),
		Tokens:  h.store,
		Sleep: func(_ context.Context, d time.Duration) error {
			h.sleeps = append(h.sleeps, d)
			return nil
		},
	}
	return h
}

func TestMeAndDecode(t *testing.T) {
	h := newHarness(t)
	me, err := h.client.Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if me.ID != fakespotify.MeID || me.DisplayName != "Spindle Tester" {
		t.Fatalf("me = %+v", me)
	}
}

func TestSavedTracksKeepsRawAndISRC(t *testing.T) {
	h := newHarness(t)
	h.fake.SavedTracks = []fakespotify.Saved{{ID: fakespotify.TrackMaria, AddedAt: "2026-11-30T10:00:00Z"}}
	p, err := h.client.SavedTracks(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 1 || len(p.Items) != 1 || p.Next != "" {
		t.Fatalf("page = %+v", p)
	}
	tr := p.Items[0].Track
	if tr.Name != "Maria También" || tr.ExternalIDs.ISRC != "US3DF1700103" || tr.Album.ID != fakespotify.AlbumConTodo {
		t.Fatalf("track = %+v", tr)
	}
	if !strings.Contains(string(tr.Raw), `"preview_url"`) || !strings.Contains(string(tr.Album.Raw), `"release_date"`) {
		t.Fatalf("raw not captured: %s", tr.Raw)
	}
	if got := h.fake.RequestLog()[0]; got != "GET /v1/me/tracks?limit=50&offset=0" {
		t.Fatalf("request = %q", got)
	}
}

func TestPlaylistItemsUseItemKey(t *testing.T) {
	h := newHarness(t)
	h.fake.Playlists = []*fakespotify.Playlist{{ID: "pl1", Name: "Mix", OwnerID: fakespotify.MeID, Snapshot: "s1", Items: []fakespotify.Item{
		{URI: spotify.TrackURI(fakespotify.TrackKerala), AddedAt: "2026-01-01T00:00:00Z", AddedBy: fakespotify.MeID},
		{URI: fakespotify.EpisodeURI},
		{URI: fakespotify.LocalURI},
	}}}
	p, err := h.client.PlaylistItems(context.Background(), "pl1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 3 {
		t.Fatalf("items = %d", len(p.Items))
	}
	if e := p.Items[0].Entry(); e == nil || e.ID != fakespotify.TrackKerala || !e.IsCatalogTrack() {
		t.Fatalf("first entry = %+v", e)
	}
	if e := p.Items[1].Entry(); e.Type != "episode" || e.IsCatalogTrack() {
		t.Fatalf("episode entry = %+v", e)
	}
	if e := p.Items[2].Entry(); !p.Items[2].IsLocal || e.IsCatalogTrack() || e.URI != fakespotify.LocalURI {
		t.Fatalf("local entry = %+v", e)
	}
	if p.Items[1].AddedAt != nil {
		t.Fatalf("null added_at decoded as %q", *p.Items[1].AddedAt)
	}
}

func TestRetriesRateLimitWithRetryAfter(t *testing.T) {
	h := newHarness(t)
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "7"}})
	if _, err := h.client.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] != 7*time.Second {
		t.Fatalf("sleeps = %v", h.sleeps)
	}
}

// RFC 9110 allows Retry-After as an HTTP-date as well as delta-seconds.
func TestRetryAfterAsHTTPDate(t *testing.T) {
	h := newHarness(t)
	at := func(d time.Duration) map[string]string {
		return map[string]string{"Retry-After": time.Now().Add(d).UTC().Format(http.TimeFormat)}
	}
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: at(10 * time.Second)})
	if _, err := h.client.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] < 9*time.Second || h.sleeps[0] > 10*time.Second {
		t.Fatalf("sleeps = %v", h.sleeps)
	}
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: at(2 * time.Hour)})
	_, err := h.client.Me(context.Background())
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || !rl.Quota || rl.RetryAfter < 2*time.Hour-2*time.Second || rl.RetryAfter > 2*time.Hour {
		t.Fatalf("quota with an HTTP-date: %#v", err)
	}
}

// An unparseable or past Retry-After counts as absent: the default applies.
func TestUnusableRetryAfterIsIgnored(t *testing.T) {
	for _, v := range []string{"soon", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat), "-5"} {
		h := newHarness(t)
		h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": v}})
		_, err := h.client.Me(context.Background())
		var rl *spotify.RateLimitError
		if !errors.As(err, &rl) || rl.RetryAfter != 0 {
			t.Fatalf("Retry-After %q: %#v", v, err)
		}
	}
}

func TestLongRetryAfterIsReturned(t *testing.T) {
	h := newHarness(t)
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "3600"}})
	_, err := h.client.Me(context.Background())
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || rl.Quota || rl.RetryAfter != time.Hour {
		t.Fatalf("err = %v", err)
	}
	if len(h.sleeps) != 0 {
		t.Fatalf("should not sleep, slept %v", h.sleeps)
	}
}

func TestQuotaExceededStopsImmediately(t *testing.T) {
	h := newHarness(t)
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json")), Header: map[string]string{"Retry-After": "5"}})
	_, err := h.client.Me(context.Background())
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || !rl.Quota {
		t.Fatalf("err = %v", err)
	}
	if len(h.sleeps) != 0 || h.fake.CountRequests("GET /v1/me") != 1 {
		t.Fatalf("quota error must not retry; sleeps=%v log=%v", h.sleeps, h.fake.RequestLog())
	}
}

func TestServerErrorsRetryWithBackoff(t *testing.T) {
	h := newHarness(t)
	for range 2 {
		h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 503, Body: `{"error":{"status":503,"message":"Service unavailable"}}`})
	}
	if _, err := h.client.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 2 || h.sleeps[0] != time.Second || h.sleeps[1] != 2*time.Second {
		t.Fatalf("sleeps = %v", h.sleeps)
	}
}

func TestNotFoundIsAPIError(t *testing.T) {
	h := newHarness(t)
	_, err := h.client.Artist(context.Background(), "0000000000000000000000")
	if !spotify.IsNotFound(err) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "Resource not found") {
		t.Fatalf("message lost: %v", err)
	}
}

func TestUnauthorizedRefreshesOnce(t *testing.T) {
	h := newHarness(t)
	h.fake.Lock()
	h.fake.AccessToken = "rotated-elsewhere"
	h.fake.RotateRefresh = true
	h.fake.Unlock()
	// The saved token is "fresh" but the server rejects it: expect one refresh.
	_, err := h.client.Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.fake.Refreshes != 1 {
		t.Fatalf("refreshes = %d", h.fake.Refreshes)
	}
	saved, err := spotify.LoadToken(h.store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.AccessToken != "access-2" || saved.RefreshToken != "refresh-1" {
		t.Fatalf("saved token = %+v", saved)
	}
}

func TestExpiredTokenRefreshesBeforeRequest(t *testing.T) {
	h := newHarness(t)
	tok := &spotify.Token{AccessToken: "old", RefreshToken: "refresh-0", ExpiresAt: time.Now().Add(-time.Minute)}
	if err := spotify.SaveToken(h.store.Path, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := h.client.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.fake.Refreshes != 1 || h.fake.CountRequests("GET /v1/me") != 1 {
		t.Fatalf("refreshes=%d log=%v", h.fake.Refreshes, h.fake.RequestLog())
	}
}

func TestConcurrentStoresRefreshOnce(t *testing.T) {
	h := newHarness(t)
	tok := &spotify.Token{AccessToken: "old", RefreshToken: "refresh-0", ExpiresAt: time.Now().Add(-time.Minute)}
	if err := spotify.SaveToken(h.store.Path, tok); err != nil {
		t.Fatal(err)
	}
	// Two independent stores stand in for two processes sharing token.json.
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := &spotify.TokenStore{Path: h.store.Path, Auth: h.store.Auth}
			_, errs[i] = s.AccessToken(context.Background())
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if h.fake.Refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", h.fake.Refreshes)
	}
}

func TestRevokedRefreshTokenNeedsLogin(t *testing.T) {
	h := newHarness(t)
	tok := &spotify.Token{AccessToken: "old", RefreshToken: "revoked", ExpiresAt: time.Now().Add(-time.Minute)}
	if err := spotify.SaveToken(h.store.Path, tok); err != nil {
		t.Fatal(err)
	}
	_, err := h.client.Me(context.Background())
	if !errors.Is(err, spotify.ErrReauth) {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingTokenIsNotLoggedIn(t *testing.T) {
	_, err := spotify.LoadToken(filepath.Join(t.TempDir(), "token.json"))
	if !errors.Is(err, spotify.ErrNotLoggedIn) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginPKCE(t *testing.T) {
	fake := fakespotify.New()
	defer fake.Close()
	auth := &spotify.Auth{ClientID: "client", AccountsURL: fake.AccountsURL()}
	var authURL *url.URL
	open := func(u string) error {
		var err error
		if authURL, err = url.Parse(u); err != nil {
			return err
		}
		q := authURL.Query()
		go func() {
			resp, err := http.Get(q.Get("redirect_uri") + "?code=abc&state=" + url.QueryEscape(q.Get("state")))
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tok, err := auth.Login(ctx, 0, open, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "access-login" || tok.RefreshToken == "" || !tok.Fresh(time.Now()) {
		t.Fatalf("token = %+v", tok)
	}
	q := authURL.Query()
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || q.Get("response_type") != "code" {
		t.Fatalf("authorize query = %v", q)
	}
	if !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") || !strings.HasSuffix(q.Get("redirect_uri"), "/callback") {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	for _, s := range spotify.Scopes {
		if !strings.Contains(q.Get("scope"), s) {
			t.Fatalf("scope %s missing from %q", s, q.Get("scope"))
		}
	}
}

func TestLoginRejectsForgedStateAndTimesOut(t *testing.T) {
	fake := fakespotify.New()
	defer fake.Close()
	auth := &spotify.Auth{ClientID: "client", AccountsURL: fake.AccountsURL()}
	got := make(chan int, 1)
	open := func(u string) error {
		au, _ := url.Parse(u)
		go func() {
			resp, err := http.Get(au.Query().Get("redirect_uri") + "?code=abc&state=forged")
			if err == nil {
				got <- resp.StatusCode
				resp.Body.Close()
			}
		}()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := auth.Login(ctx, 0, open, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if code := <-got; code != http.StatusBadRequest {
		t.Fatalf("forged callback got %d", code)
	}
}

func TestUserDeniedConsentEndsLogin(t *testing.T) {
	fake := fakespotify.New()
	defer fake.Close()
	auth := &spotify.Auth{ClientID: "client", AccountsURL: fake.AccountsURL()}
	open := func(u string) error {
		q, _ := url.Parse(u)
		go func() {
			resp, err := http.Get(q.Query().Get("redirect_uri") + "?error=access_denied&state=" + url.QueryEscape(q.Query().Get("state")))
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := auth.Login(ctx, 0, open, io.Discard); err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseURI(t *testing.T) {
	kind, id, ok := spotify.ParseURI("spotify:track:6Ga9n1uOhK1T1F1oTeNFMw")
	if !ok || kind != "track" || id != "6Ga9n1uOhK1T1F1oTeNFMw" {
		t.Fatal(kind, id, ok)
	}
	if _, _, ok := spotify.ParseURI("spotify:local:a:b:c:1"); ok {
		t.Fatal("local URI parsed as catalog URI")
	}
}

func TestForceRefreshUsesTokenRotatedElsewhere(t *testing.T) {
	h := newHarness(t)
	if _, err := h.store.AccessToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Another process refreshed: the file and the server have a new token,
	// while this store still holds the old one in memory.
	other := &spotify.Token{AccessToken: "access-other", RefreshToken: "refresh-0", ExpiresAt: time.Now().Add(time.Hour)}
	if err := spotify.SaveToken(h.store.Path, other); err != nil {
		t.Fatal(err)
	}
	h.fake.Lock()
	h.fake.AccessToken = "access-other"
	h.fake.Unlock()
	if _, err := h.client.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.fake.Refreshes != 0 {
		t.Fatalf("refreshed %d times; should have reused the rotated token", h.fake.Refreshes)
	}
}

func TestQuotaWithoutRetryAfterHasNoWait(t *testing.T) {
	h := newHarness(t)
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429_quota.json"))})
	_, err := h.client.Me(context.Background())
	var rl *spotify.RateLimitError
	if !errors.As(err, &rl) || !rl.Quota || rl.RetryAfter != 0 {
		t.Fatalf("err = %#v", err)
	}
}

func TestWritesAreNotRetriedOnServerError(t *testing.T) {
	h := newHarness(t)
	h.fake.Playlists = []*fakespotify.Playlist{{ID: "pl1", OwnerID: fakespotify.MeID, Snapshot: "s"}}
	h.fake.Queue("POST", "/v1/playlists/pl1/items", fakespotify.Response{Status: 502, Body: `{"error":{"status":502,"message":"Bad gateway"}}`})
	err := h.client.Do(context.Background(), "POST", "/playlists/pl1/items", nil, map[string]any{"uris": []string{spotify.TrackURI(fakespotify.TrackKerala)}}, nil)
	var ae *spotify.APIError
	if !errors.As(err, &ae) || ae.Status != 502 {
		t.Fatalf("err = %v", err)
	}
	if n := h.fake.CountRequests("POST /v1/playlists/pl1/items"); n != 1 {
		t.Fatalf("POST sent %d times", n)
	}
	if len(h.fake.Playlist("pl1").Items) != 0 {
		t.Fatal("retry added items")
	}
}

func TestWaitsAreReported(t *testing.T) {
	h := newHarness(t)
	var reasons []string
	h.client.OnWait = func(d time.Duration, reason string) { reasons = append(reasons, reason) }
	h.fake.Queue("GET", "/v1/me", fakespotify.Response{Status: 429, Body: string(fakespotify.Fixture("error_429.json")), Header: map[string]string{"Retry-After": "3"}})
	if _, err := h.client.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(reasons) != 1 || reasons[0] != "rate limited" {
		t.Fatalf("reasons = %v", reasons)
	}
}

func TestLoginIgnoresStrayCallbacks(t *testing.T) {
	fake := fakespotify.New()
	defer fake.Close()
	auth := &spotify.Auth{ClientID: "client", AccountsURL: fake.AccountsURL()}
	open := func(u string) error {
		au, _ := url.Parse(u)
		q := au.Query()
		go func() {
			for _, state := range []string{"stale", q.Get("state")} {
				resp, err := http.Get(q.Get("redirect_uri") + "?code=abc&state=" + url.QueryEscape(state))
				if err == nil {
					resp.Body.Close()
				}
			}
		}()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := auth.Login(ctx, 0, open, io.Discard); err != nil {
		t.Fatal(err)
	}
}

type staticToken struct{}

func (staticToken) AccessToken(context.Context) (string, error)          { return "t", nil }
func (staticToken) ForceRefresh(context.Context, string) (string, error) { return "t", nil }

// TestPlaylistWriteShapes pins the documented request bodies of the
// February 2026 playlist write endpoints, and that writes are not retried
// after a server error (Spotify may have applied them).
func TestPlaylistWriteShapes(t *testing.T) {
	var got []string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		path := r.URL.Path
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		got = append(got, r.Method+" "+path+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if r.URL.Path == "/me/playlists" {
			io.WriteString(w, `{"id": "p2", "name": "New", "snapshot_id": "s0", "owner": {"id": "me"}}`)
			return
		}
		if r.Method != http.MethodPut || strings.HasSuffix(r.URL.Path, "/items") {
			io.WriteString(w, `{"snapshot_id": "s1"}`)
		}
	}))
	defer srv.Close()
	c := &spotify.Client{BaseURL: srv.URL, Tokens: staticToken{}, Sleep: func(context.Context, time.Duration) error { return nil }}
	ctx := context.Background()
	pos := 3
	if s, err := c.AddItems(ctx, "p1", []string{"spotify:track:a", "spotify:track:b"}, &pos); err != nil || s != "s1" {
		t.Fatal(s, err)
	}
	c.AddItems(ctx, "p1", []string{"spotify:track:c"}, nil)
	c.RemoveItems(ctx, "p1", []string{"spotify:track:a"}, "s1")
	c.MoveItems(ctx, "p1", 4, 0, 2, "s1")
	name := "Renamed"
	if err := c.ChangeDetails(ctx, "p1", &name, nil, nil); err != nil {
		t.Fatal(err)
	}
	private := false
	if err := c.ChangeDetails(ctx, "p1", nil, nil, &private); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveFromLibrary(ctx, []string{"spotify:playlist:p1", "spotify:playlist:p3"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveToLibrary(ctx, []string{"spotify:playlist:p1"}); err != nil {
		t.Fatal(err)
	}
	if p, err := c.CreatePlaylist(ctx, "New", "", false); err != nil || p.ID != "p2" || p.SnapshotID != "s0" {
		t.Fatal(p, err)
	}
	want := []string{
		`POST /playlists/p1/items {"position":3,"uris":["spotify:track:a","spotify:track:b"]}`,
		`POST /playlists/p1/items {"uris":["spotify:track:c"]}`,
		`DELETE /playlists/p1/items {"items":[{"uri":"spotify:track:a"}],"snapshot_id":"s1"}`,
		`PUT /playlists/p1/items {"insert_before":0,"range_length":2,"range_start":4,"snapshot_id":"s1"}`,
		`PUT /playlists/p1 {"name":"Renamed"}`,
		`PUT /playlists/p1 {"public":false}`,
		`DELETE /me/library?uris=spotify%3Aplaylist%3Ap1%2Cspotify%3Aplaylist%3Ap3 `,
		`PUT /me/library?uris=spotify%3Aplaylist%3Ap1 `,
		`POST /me/playlists {"description":"","name":"New","public":false}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got, status = nil, 502
	if _, err := c.AddItems(ctx, "p1", []string{"spotify:track:a"}, nil); err == nil || len(got) != 1 {
		t.Fatalf("write after 502: %v, %d requests", err, len(got))
	}
}

func TestPlaylistDescriptionUnescaped(t *testing.T) {
	var p spotify.Playlist
	if err := json.Unmarshal([]byte(`{"id": "p", "description": "Mike&#x27;s mix &amp; more"}`), &p); err != nil || p.Description != "Mike's mix & more" {
		t.Fatalf("description = %q, %v", p.Description, err)
	}
}
