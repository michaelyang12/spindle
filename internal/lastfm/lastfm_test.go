package lastfm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type reply struct {
	status int
	file   string
}

func server(t *testing.T, replies ...reply) (*Client, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	i := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.URL.RawQuery)
		rp := replies[min(i, len(replies)-1)]
		i++
		data, err := os.ReadFile("testdata/" + rp.file)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rp.status)
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	c := &Client{BaseURL: srv.URL + "/2.0/", APIKey: "k", Sleep: func(context.Context, time.Duration) error { return nil }}
	return c, &seen
}

func TestArtistTopTags(t *testing.T) {
	c, seen := server(t, reply{200, "artist_gettoptags.json"})
	tags, name, err := c.ArtistTopTags(context.Background(), "khruangbin")
	if err != nil {
		t.Fatal(err)
	}
	if name != "Khruangbin" || len(tags) != 5 || tags[0] != (Tag{"psychedelic", 100}) || tags[2].Name != "Psychedelic Rock" {
		t.Fatalf("tags = %v name = %q", tags, name)
	}
	q := (*seen)[0]
	for _, want := range []string{"method=artist.getTopTags", "artist=khruangbin", "api_key=k", "format=json", "autocorrect=1"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %q", q, want)
		}
	}
}

func TestSimilar(t *testing.T) {
	c, _ := server(t, reply{200, "artist_getsimilar.json"}, reply{200, "track_getsimilar.json"})
	as, err := c.ArtistSimilar(context.Background(), "Khruangbin", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(as) != 3 || as[0].Artist != "Men I Trust" || as[0].Match != 1 || as[1].Match != 0.823411 {
		t.Fatalf("artists = %+v", as)
	}
	ts, err := c.TrackSimilar(context.Background(), "Khruangbin", "Maria También", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].Track != "Show Me How" || ts[0].Artist != "Men I Trust" || ts[1].Match != 0.74 {
		t.Fatalf("tracks = %+v", ts)
	}
}

func TestSingleObjectAndEmptyLists(t *testing.T) {
	c, _ := server(t, reply{200, "track_gettoptags_single.json"}, reply{200, "track_gettoptags_empty.json"})
	tags, err := c.TrackTopTags(context.Background(), "Khruangbin", "Maria También")
	if err != nil || len(tags) != 1 || tags[0] != (Tag{"chillout", 100}) {
		t.Fatalf("single = %v, %v", tags, err)
	}
	tags, err = c.TrackTopTags(context.Background(), "Khruangbin", "Unknown")
	if err != nil || len(tags) != 0 {
		t.Fatalf("empty = %v, %v", tags, err)
	}
}

func TestErrors(t *testing.T) {
	c, _ := server(t, reply{200, "error_6.json"})
	if _, _, err := c.ArtistTopTags(context.Background(), "nobody"); !IsNotFound(err) {
		t.Fatalf("not found: %v", err)
	}
	c, seen := server(t, reply{403, "error_10.json"})
	if _, _, err := c.ArtistTopTags(context.Background(), "x"); !errors.Is(err, ErrBadKey) || len(*seen) != 1 {
		t.Fatalf("bad key: %v after %d requests", err, len(*seen))
	}
	c, seen = server(t, reply{429, "error_29.json"}, reply{200, "artist_gettoptags.json"})
	if _, _, err := c.ArtistTopTags(context.Background(), "x"); err != nil || len(*seen) != 2 {
		t.Fatalf("rate limit retry: %v after %d requests", err, len(*seen))
	}
	c, seen = server(t, reply{429, "error_29.json"})
	var rl *RateLimitError
	if _, _, err := c.ArtistTopTags(context.Background(), "x"); !errors.As(err, &rl) || len(*seen) != 5 {
		t.Fatalf("persistent rate limit: %v after %d requests", err, len(*seen))
	}
	if _, _, err := (&Client{}).ArtistTopTags(context.Background(), "x"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no key: %v", err)
	}
}

func TestThrottleSpacesRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := os.ReadFile("testdata/track_gettoptags_empty.json")
		w.Write(data)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, APIKey: "k", MinInterval: 50 * time.Millisecond}
	start := time.Now()
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.TrackTopTags(context.Background(), "a", "b")
		}()
	}
	wg.Wait()
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Fatalf("5 requests took %v; want >= 4 intervals", d)
	}
	if c.Requests() != 5 {
		t.Fatalf("requests = %d", c.Requests())
	}
}
