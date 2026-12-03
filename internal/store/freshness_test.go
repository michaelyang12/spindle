package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestFreshnessDerivesFromSyncState(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 15, 30, 0, 0, time.UTC)
	for k, v := range map[string]string{
		store.StepOKKey("library"):    "2026-12-02T21:00:03Z", // seconds, as older versions stored it
		store.StepErrorKey("library"): "quota_exceeded",
		store.StepOKKey("plays"):      "2026-12-03T15:20:08.611Z",
		store.TopCapturedKey:          "2026-12-02T09:00:12.000Z",
		store.StepOKKey("top"):        "2026-12-03T15:00:00.000Z", // ignored: older versions set it without reading
		"me.id":                       "me",
	} {
		if err := store.SetState(ctx, db, k, v); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, db, `INSERT INTO tracks (id, name, raw, fetched_at) VALUES ('t1', 'T', '{}', '2026-12-01T00:00:00Z')`)
	exec(t, db, `INSERT INTO plays (played_at, track_id) VALUES ('2026-12-03T15:11:52.000Z', 't1')`)
	exec(t, db, `INSERT INTO playlists (id, name, owner_id, fetched_at) VALUES ('p1', 'Mine', 'me', '2026-12-01T18:02:44Z'),
		('p2', 'Theirs', 'other', '2026-11-01T00:00:00Z')`)
	exec(t, db, `INSERT INTO artists (id, name) VALUES ('a1', 'A')`)
	for _, b := range []store.Backoff{
		{Bucket: "library", Until: now.Add(2 * time.Hour), Cause: "quota_exceeded", RecordedAt: now, RetryAfter: 2 * time.Hour, Source: "header"},
		{Bucket: "catalog", Until: now.Add(-time.Minute), Cause: "quota_exceeded", RecordedAt: now.Add(-time.Hour), Source: "default"},
	} {
		if err := store.RecordBackoff(ctx, db, b); err != nil {
			t.Fatal(err)
		}
	}

	f, err := store.Freshness(ctx, db, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Kinds) != len(contract.DataKinds) {
		t.Fatalf("kinds = %v", f.Kinds)
	}
	got, _ := json.Marshal(f)
	var kinds struct {
		Kinds map[string]map[string]any `json:"kinds"`
	}
	json.Unmarshal(got, &kinds)
	want := map[string]map[string]any{
		"plays": {"read_at": "2026-12-03T15:20:08.611Z", "due_at": "2026-12-03T15:20:08.611Z", "blocked_until": nil,
			"last_error": nil, "newest_item_at": "2026-12-03T15:11:52.000Z"},
		"saved_tracks": {"read_at": "2026-12-02T21:00:03.000Z", "due_at": "2026-12-03T09:00:03.000Z",
			"blocked_until": "2026-12-03T17:30:00.000Z", "last_error": "quota_exceeded"},
		"playlists": {"read_at": nil, "due_at": nil, "blocked_until": nil, "last_error": nil, "list_read_at": nil,
			"oldest_item_read_at": "2026-12-01T18:02:44.000Z"},
		"top":            {"read_at": "2026-12-02T09:00:12.000Z", "due_at": "2026-12-03T05:00:12.000Z", "blocked_until": nil, "last_error": nil},
		"artist_details": {"pending": float64(1), "paused": false},
	}
	for kind, fields := range want {
		for k, v := range fields {
			if kinds.Kinds[kind][k] != v {
				t.Errorf("%s.%s = %v, want %v", kind, k, kinds.Kinds[kind][k], v)
			}
		}
	}

	// A subset holds only the kinds asked for; an app-wide back-off holds
	// every kind and pauses artist lookups.
	if err := store.RecordBackoff(ctx, db, store.Backoff{Until: now.Add(time.Minute), Cause: "rate_limited", RecordedAt: now, Source: "default"}); err != nil {
		t.Fatal(err)
	}
	f, err = store.Freshness(ctx, db, now, "top", "artist_details")
	if err != nil {
		t.Fatal(err)
	}
	top := f.Kinds["top"].(contract.FreshnessKind)
	if len(f.Kinds) != 2 || top.BlockedUntil == nil || *top.BlockedUntil != "2026-12-03T15:31:00.000Z" || !f.Kinds["artist_details"].(contract.ArtistDetailsFreshness).Paused {
		t.Fatalf("subset = %+v", f.Kinds)
	}
	if e := store.EmptyFreshness("plays"); len(e.Kinds) != 1 || e.Kinds["plays"].(contract.PlaysFreshness).ReadAt != nil {
		t.Fatalf("empty = %+v", e)
	}
}

func TestBackoffsReadOlderRecords(t *testing.T) {
	db := openTemp(t)
	ctx := context.Background()
	now := time.Now()
	until := now.Add(time.Hour).UTC().Format(time.RFC3339)
	for k, v := range map[string]string{"ratelimit.until": until, "ratelimit.reason": "spotify rate limited"} {
		if err := store.SetState(ctx, db, k, v); err != nil {
			t.Fatal(err)
		}
	}
	bs, err := store.ReadBackoffs(ctx, db, now)
	if err != nil || len(bs) != 1 {
		t.Fatalf("backoffs = %+v, %v", bs, err)
	}
	c := bs[0].Contract()
	if c.Scope != "all" || c.Bucket != nil || c.Cause != nil || c.Source != "recorded" || c.RecordedAt != nil || c.RetryAfterSeconds != nil ||
		len(c.Blocks.Steps) != 4 || len(c.Blocks.Commands) == 0 {
		t.Fatalf("older record = %+v", c)
	}
	if err := store.ClearBackoffs(ctx, db, ""); err != nil {
		t.Fatal(err)
	}
	if bs, _ := store.ReadBackoffs(ctx, db, now); len(bs) != 0 {
		t.Fatalf("after clear: %+v", bs)
	}
}
