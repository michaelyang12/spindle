package discover

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/fakelastfm"
	"github.com/michaelyang12/spindle/internal/lastfm"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestQuality(t *testing.T) {
	cases := []struct {
		artist, title, got string
		gotArtists         []string
		want               string
	}{
		{"Khruangbin", "Maria También", "María También", []string{"Khruangbin"}, Exact},
		{"The Beatles", "Let It Be", "Let It Be - Remastered 2009", []string{"Beatles"}, Exact},
		{"Bonobo", "Kerala", "Kerala (Live at Alexandra Palace)", []string{"Bonobo"}, Close},
		{"Bonobo", "Kerala (Live)", "Kerala", []string{"Bonobo"}, Close},
		{"Bonobo", "Kerala (Live)", "Kerala - Live", []string{"Bonobo"}, Exact},
		{"Simon & Garfunkel", "Mrs. Robinson", "Mrs Robinson", []string{"Simon and Garfunkel"}, Exact},
		{"", "Texas Sun", "Texas Sun", []string{"Khruangbin"}, Close},
		{"Bonobo", "Kerala", "Kerala", []string{"Someone Else"}, Weak},
		{"Bonobo", "Kerala", "Cirrus", []string{"Bonobo"}, Weak},
		{"Pearl Jam", "Alive", "Alive - Live", []string{"Pearl Jam"}, Close},
		{"Tycho", "Awake", "Awakening", []string{"Tycho"}, Weak},
		{"Imagine Dragons", "Demons", "Demons - Demo", []string{"Imagine Dragons"}, Close},
		{"Bonobo", "Kerala", "Kerala Live", []string{"Bonobo"}, Close},
		{"Bonobo", "Kerala (Live)", "Kerala (Live) [Remastered]", []string{"Bonobo"}, Exact},
		{"Daft Punk & Pharrell Williams", "Get Lucky", "Get Lucky", []string{"Daft Punk", "Pharrell Williams", "Nile Rodgers"}, Exact},
		{"Tycho", "Go", "Going to Space", []string{"Tycho"}, Weak},
		{"Oasis", "Live Forever", "Live Forever - Live at Knebworth", []string{"Oasis"}, Close},
		{"Taylor Swift", "Love Story", "Love Story (Taylor's Version)", []string{"Taylor Swift"}, Close},
		{"Pink Floyd", "Echoes - Part 1", "Echoes - Part 2", []string{"Pink Floyd"}, Close},
		{"Earth, Wind & Fire", "September", "September", []string{"Fire"}, Weak},
		{"Earth, Wind & Fire", "September", "September - Single Version", []string{"Earth, Wind & Fire"}, Exact},
		{"", "Song", "Song", []string{"!!!"}, Close},
	}
	for _, c := range cases {
		if got := quality(c.artist, c.title, c.got, c.gotArtists); got != c.want {
			t.Errorf("quality(%q, %q, %q, %v) = %s, want %s", c.artist, c.title, c.got, c.gotArtists, got, c.want)
		}
	}
}

func TestSplitQuery(t *testing.T) {
	if a, ti := SplitQuery("Men I Trust - Show Me How - Live"); a != "Men I Trust" || ti != "Show Me How - Live" {
		t.Fatalf("%q %q", a, ti)
	}
	if a, ti := SplitQuery("  Texas Sun "); a != "" || ti != "Texas Sun" {
		t.Fatalf("%q %q", a, ti)
	}
}

func newFinder(t *testing.T) (*Finder, *fakelastfm.Server) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "spindle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	fake := fakelastfm.New()
	t.Cleanup(fake.Close)
	fake.Seed()
	lf := lastfm.New(fake.APIKey)
	lf.BaseURL, lf.MinInterval = fake.BaseURL(), 0
	return &Finder{DB: db, LastFM: lf}, fake
}

func TestSimilarCachesIncludingNotFound(t *testing.T) {
	f, fake := newFinder(t)
	ctx := context.Background()
	for range 2 {
		items, err := f.Similar(ctx, "KHRUANGBIN", "")
		if err != nil || len(items) != 4 || items[0].Artist != "Men I Trust" {
			t.Fatalf("items = %+v, %v", items, err)
		}
		items, err = f.Similar(ctx, "Nobody Known", "")
		if err != nil || len(items) != 0 {
			t.Fatalf("unknown = %+v, %v", items, err)
		}
	}
	if n := fake.CountMethod("artist.getSimilar"); n != 2 {
		t.Fatalf("requests = %d, want 2 (one per seed)", n)
	}
	f.Refresh = true
	f.Similar(ctx, "Khruangbin", "")
	if n := fake.CountMethod("artist.getSimilar"); n != 3 {
		t.Fatalf("refresh did not refetch: %d", n)
	}
}

func TestDiscoverScoresAcrossSeeds(t *testing.T) {
	f, fake := newFinder(t)
	ctx := context.Background()
	fake.Lock()
	fake.FailNext = nil
	fake.Unlock()
	res, err := f.Discover(ctx, []Seed{{Artist: "Khruangbin", Weight: 1}, {Artist: "Bonobo", Weight: 0.5}, {Artist: "Nobody Known", Weight: 1}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Seeds) != 3 || res.Seeds[0].Similar == 0 || res.Seeds[2].Similar != 0 || res.Seeds[2].Error != "" {
		t.Fatalf("seed statuses: %+v", res.Seeds)
	}
	top := res.Candidates[0]
	// Tycho: 1*0.4 + 0.5*1.0; Men I Trust: 1*1.0.
	if top.Artist != "Men I Trust" || top.Score != 1 || res.Candidates[1].Artist != "Tycho" || res.Candidates[1].Score != 0.9 || res.Candidates[1].SeedCount != 2 {
		t.Fatalf("candidates = %+v", res.Candidates)
	}
	if w, err := f.AddTags(ctx, res.Candidates[:2], 1); err != nil || w != "" {
		t.Fatal(w, err)
	}
	if len(res.Candidates[0].Tags) != 1 || res.Candidates[0].Tags[0].Name != "dream pop" {
		t.Fatalf("tags = %+v", res.Candidates[0].Tags)
	}
	fake.Lock()
	fake.FailNext = []int{29, 29, 29, 29, 29}
	fake.Unlock()
	f.Refresh = true
	f.LastFM.Sleep = func(context.Context, time.Duration) error { return nil }
	if _, err := f.Discover(ctx, []Seed{{Artist: "Khruangbin", Weight: 1}}, Options{}); err == nil {
		t.Fatal("rate limit not reported")
	}
}

func TestDiscoverSurvivesOneFailingSeed(t *testing.T) {
	f, fake := newFinder(t)
	ctx := context.Background()
	f.LastFM.Sleep = func(context.Context, time.Duration) error { return nil }
	fake.Lock()
	fake.FailNext = []int{8, 8, 8, 8, 8}
	fake.Unlock()
	res, err := f.Discover(ctx, []Seed{{Artist: "Khruangbin", Weight: 1}, {Artist: "Bonobo", Weight: 1}}, Options{})
	if err != nil || res.Seeds[0].Error == "" || res.Seeds[1].Similar == 0 || len(res.Candidates) == 0 {
		t.Fatalf("one failing seed: %+v, %v", res, err)
	}
	fake.Lock()
	fake.FailNext = make([]int, 10)
	for i := range fake.FailNext {
		fake.FailNext[i] = 8
	}
	fake.Unlock()
	f.Refresh = true
	if _, err := f.Discover(ctx, []Seed{{Artist: "Khruangbin", Weight: 1}, {Artist: "Bonobo", Weight: 1}}, Options{}); err == nil {
		t.Fatal("Last.fm down for two seeds in a row was not reported")
	}
}

func TestDiscoverSkipsSeedsAndBoundsTagLookups(t *testing.T) {
	f, fake := newFinder(t)
	ctx := context.Background()
	res, err := f.Discover(ctx, []Seed{{Artist: "Khruangbin", Weight: 1}, {Artist: "men i trust", Weight: 1}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Candidates {
		if store.Fold(c.Artist) == "men i trust" || store.Fold(c.Artist) == "khruangbin" {
			t.Fatalf("seed listed as candidate: %+v", res.Candidates)
		}
	}

	// A rate limit while fetching tags is a warning, and stops fetching.
	f.Refresh = true
	f.LastFM.Sleep = func(context.Context, time.Duration) error { return nil }
	fake.Lock()
	fake.FailNext = []int{29, 29, 29, 29, 29}
	fake.Unlock()
	before := fake.CountMethod("artist.getTopTags")
	cands := []Candidate{{Artist: "Tycho"}, {Artist: "Bonobo"}, {Artist: "Men I Trust"}}
	w, err := f.AddTags(ctx, cands, 3)
	if err != nil || !strings.Contains(w, "rerun later") {
		t.Fatalf("warning = %q, %v", w, err)
	}
	if n := fake.CountMethod("artist.getTopTags") - before; n != 5 {
		t.Fatalf("tag requests after rate limit = %d, want 5 (one lookup's retries)", n)
	}

	// One artist's tags are fetched once, however many candidates it has.
	before = fake.CountMethod("artist.getTopTags")
	if _, _, err := f.ArtistTags(ctx, []string{"Tycho", "tycho", "Tycho"}, MaxTagLookups); err != nil {
		t.Fatal(err)
	}
	if n := fake.CountMethod("artist.getTopTags") - before; n != 1 {
		t.Fatalf("duplicate artist fetched %d times", n)
	}

	// At most MaxTagLookups requests per call; the rest only from cache.
	names := make([]string, MaxTagLookups+10)
	for i := range names {
		names[i] = fmt.Sprintf("Unknown %d", i)
	}
	before = fake.CountMethod("artist.getTopTags")
	if _, _, err := f.ArtistTags(ctx, names, MaxTagLookups); err != nil {
		t.Fatal(err)
	}
	if n := fake.CountMethod("artist.getTopTags") - before; n != MaxTagLookups {
		t.Fatalf("tag lookups = %d, want %d", n, MaxTagLookups)
	}
}
