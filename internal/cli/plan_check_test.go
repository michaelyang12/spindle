package cli

import (
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/plan"
)

// A check carries each change's rationale and the plan element behind it,
// and a name two playlists share resolves to the managed one.
func TestPlanCheckRationaleAndTieBreak(t *testing.T) {
	e := managedSunday(t)
	const twin = "0Twin0000000000000000a"
	e.fake.Lock()
	e.fake.Playlists = append(e.fake.Playlists, &fakespotify.Playlist{ID: twin, Name: "Sunday Slow", OwnerID: fakespotify.MeID, Snapshot: "t1"})
	e.fake.Unlock()
	e.ok("sync", "--only", "playlists")

	path := e.writePlan("why.json", map[string]any{
		"$schema":     "urn:spindle:plan:1",
		"description": "more Sunday",
		"ops": []map[string]any{
			{"op": "add", "playlist": "Sunday Slow", "why": "the user asked for more soul",
				"tracks": []any{map[string]any{"uri": uri(fakespotify.TrackFriday), "why": "warm opener"}, uri(fakespotify.TrackComing)}},
			{"op": "rename", "playlist": sundayID, "description": "slow soul", "why": "matches the new tracks"},
		},
	})
	var chk plan.CheckResult
	e.docOK("plan.check", &chk, "plan", "check", path)
	if len(chk.Playlists) != 1 || chk.Playlists[0].Key != sundayID {
		t.Fatalf("tie-break picked %+v", chk.Playlists)
	}
	pc := chk.Playlists[0]
	if len(pc.Added) != 2 || *pc.Added[0].Why != "warm opener" || *pc.Added[1].Why != "the user asked for more soul" ||
		*pc.Added[0].Source != "/ops/0/tracks/0" || *pc.Added[1].Source != "/ops/0/tracks/1" {
		t.Fatalf("added = %+v", pc.Added)
	}
	if c := pc.Changes.Description; c == nil || c.To != "slow soul" || c.Source != "/ops/1" || *c.Why != "matches the new tracks" || pc.Changes.Name != nil {
		t.Fatalf("changes = %+v", pc.Changes)
	}
	if *chk.Description != "more Sunday" || len(chk.Warnings) != 0 || chk.DocumentHash == chk.PlanHash || len(chk.PlanHash) != 64 {
		t.Fatalf("check = %+v", chk)
	}
	// The rationale is not part of the plan hash.
	bare := e.writePlan("bare.json", map[string]any{"ops": []map[string]any{
		{"op": "add", "playlist": "Sunday Slow", "tracks": []string{uri(fakespotify.TrackFriday), uri(fakespotify.TrackComing)}},
		{"op": "rename", "playlist": sundayID, "description": "slow soul"},
	}})
	var other plan.CheckResult
	e.docOK("plan.check", &other, "plan", "check", bare)
	if other.PlanHash != chk.PlanHash || other.DocumentHash == chk.DocumentHash || other.CheckID <= chk.CheckID {
		t.Fatalf("hashes %s %s, documents %s %s", other.PlanHash, chk.PlanHash, other.DocumentHash, chk.DocumentHash)
	}
	// The text output shows each track's reason.
	if text := e.ok("plan", "check", path); !strings.Contains(text, "(warm opener)") {
		t.Fatalf("check text:\n%s", text)
	}

	// Once both are managed, the name is ambiguous and the problem lists both.
	e.ok("playlist", "manage", twin)
	probs := e.planErrors(path)
	if len(probs) != 1 || !strings.HasPrefix(probs[0], "/ops/0/playlist: 2 playlists match \"Sunday Slow\"") || !strings.Contains(probs[0], twin) {
		t.Fatalf("ambiguous: %q", probs)
	}
}
