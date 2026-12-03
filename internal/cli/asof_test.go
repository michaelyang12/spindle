package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/contract"
)

func TestAsOf(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	played := e.sqlRows(`SELECT max(played_at), track_id FROM plays`)
	if len(played) != 1 || played[0][0] == nil {
		t.Fatalf("no plays in the fake library: %v", played)
	}
	at, track := played[0][0].(string), played[0][1].(string)

	show := func(asOf string) (contract.TrackDetail, string) {
		r := e.run("show", "track", "spotify:track:"+track, "--json", "--as-of", asOf)
		if r.code != 0 {
			t.Fatalf("show --as-of %s: %s", asOf, r.stderr)
		}
		var doc struct {
			Meta contract.Meta        `json:"meta"`
			Data contract.TrackDetail `json:"data"`
		}
		if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Data, doc.Meta.AsOf
	}
	then, asOf := show(at)
	later, _ := show("2030-01-01T00:00:00Z")
	if asOf != contract.StoredTime(at) || then.Affinity.Components.Plays < 0.5 || later.Affinity.Components.Plays > 0.001 ||
		then.Affinity.Score <= later.Affinity.Score {
		t.Fatalf("as of %s: %+v (meta %s); 2030: %+v", at, then.Affinity, asOf, later.Affinity)
	}
	// The flag does not stick: the next command evaluates at now.
	var now contract.TrackDetail
	e.docOK("show.track", &now, "show", "track", "spotify:track:"+track)
	if now.Affinity.Score == then.Affinity.Score && now.Affinity.Components.Plays == then.Affinity.Components.Plays {
		t.Fatalf("a later command still evaluated at %s: %+v", at, now.Affinity)
	}
	if r := e.fail("show", "track", "spotify:track:"+track, "--as-of", "yesterday"); r.code != exitUsage || !strings.Contains(r.stderr, "RFC 3339") {
		t.Fatalf("bad --as-of: %d %s", r.code, r.stderr)
	}
	if r := e.fail("config", "--as-of", "2030-01-01T00:00:00Z"); r.code != exitUsage {
		t.Fatalf("config takes no --as-of: %d %s", r.code, r.stderr)
	}
}
