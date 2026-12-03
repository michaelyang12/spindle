package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// taggedRow decodes a tag ls item.
type taggedRow struct {
	Subject struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"subject"`
	Tags           []contract.TagRef  `json:"tags"`
	Affinity       *contract.Affinity `json:"affinity"`
	LastJudgmentID int64              `json:"last_judgment_id"`
}

func taggedIDs(l contract.List[taggedRow]) []string {
	ids := make([]string, len(l.Items))
	for i, r := range l.Items {
		ids[i] = r.Subject.ID
	}
	return ids
}

func TestTagLs(t *testing.T) {
	e := syncedCLI(t)
	const kerala, friday = "track:Bonobo - Kerala", "track:Khruangbin - Friday Morning"
	e.ok("tag", "add", maria, "funk", "dinner", "mid", "warm", "--reason", "unhurried groove")
	e.ok("tag", "add", kerala, "calm", "low", "focus", "--reason", "sparse downtempo")
	e.ok("tag", "add", "artist:Khruangbin", "warm", "funk", "--reason", "psychedelic funk trio")
	e.ok("tag", "add", friday, "high", "party", "--reason", "upbeat")

	var ls contract.List[taggedRow]
	e.docOK("tag.ls", &ls, "tag", "ls")
	want := []string{fakespotify.TrackFriday, fakespotify.ArtistKhruangbin, fakespotify.TrackKerala, fakespotify.TrackMaria}
	if ls.Total != 4 || !slices.Equal(taggedIDs(ls), want) || !slices.Equal(ls.Order, []string{"-last_judgment_id"}) {
		t.Fatalf("tag ls = %+v", ls)
	}
	for i := 1; i < len(ls.Items); i++ {
		if ls.Items[i].LastJudgmentID >= ls.Items[i-1].LastJudgmentID {
			t.Fatalf("not by -last_judgment_id: %+v", ls.Items)
		}
	}
	m := ls.Items[3]
	if m.Subject.Type != "track" || m.Subject.Name != "Maria También" || m.Affinity == nil || m.Affinity.Max != contract.AffinityMax ||
		!slices.Equal(m.Tags, []contract.TagRef{{Tag: "warm", Kind: "mood"}, {Tag: "mid", Kind: "energy"}, {Tag: "dinner", Kind: "context"}, {Tag: "funk", Kind: "genre"}}) {
		t.Fatalf("maria = %+v", m)
	}

	e.docOK("tag.ls", &ls, "tag", "ls", "warm")
	if !slices.Equal(taggedIDs(ls), []string{fakespotify.ArtistKhruangbin, fakespotify.TrackMaria}) || ls.Items[0].Affinity != nil ||
		ls.Items[0].Subject.Type != "artist" || len(ls.Items[0].Tags) != 2 {
		t.Fatalf("warm = %+v", ls)
	}
	e.docOK("tag.ls", &ls, "tag", "ls", "--any", "dinner", "--any", "focus", "--type", "track")
	if !slices.Equal(taggedIDs(ls), []string{fakespotify.TrackKerala, fakespotify.TrackMaria}) {
		t.Fatalf("--any = %+v", taggedIDs(ls))
	}
	e.docOK("tag.ls", &ls, "tag", "ls", "--not", "funk")
	if !slices.Equal(taggedIDs(ls), []string{fakespotify.TrackFriday, fakespotify.TrackKerala}) {
		t.Fatalf("--not = %+v", taggedIDs(ls))
	}
	e.docOK("tag.ls", &ls, "tag", "ls", "--energy", "low..mid")
	if !slices.Equal(taggedIDs(ls), []string{fakespotify.TrackKerala, fakespotify.TrackMaria}) {
		t.Fatalf("--energy = %+v", taggedIDs(ls))
	}
	e.docOK("tag.ls", &ls, "tag", "ls", "--type", "track", "--sort", "affinity")
	if ls.Total != 3 || !slices.Equal(ls.Order, []string{"-affinity", "-last_judgment_id"}) {
		t.Fatalf("--sort affinity = %+v", ls)
	}
	for i := 1; i < len(ls.Items); i++ {
		a, b := ls.Items[i-1], ls.Items[i]
		if a.Affinity.Score < b.Affinity.Score || a.Affinity.Score == b.Affinity.Score && a.LastJudgmentID < b.LastJudgmentID {
			t.Fatalf("not by -affinity, -last_judgment_id: %+v", ls.Items)
		}
	}
	if ls.Items[0].Subject.ID != fakespotify.TrackMaria {
		t.Fatalf("maria (played, top, in a playlist) should lead: %v", taggedIDs(ls))
	}

	e.docOK("tag.ls", &ls, "tag", "ls", "--limit", "2", "--offset", "1")
	if ls.Total != 4 || *ls.Limit != 2 || ls.Offset != 1 || ls.NextOffset == nil || *ls.NextOffset != 3 ||
		!slices.Equal(taggedIDs(ls), []string{fakespotify.ArtistKhruangbin, fakespotify.TrackKerala}) {
		t.Fatalf("page = %+v", ls)
	}
	e.docOK("tag.ls", &ls, "tag", "ls", "--limit", "2", "--offset", "3")
	if len(ls.Items) != 1 || ls.NextOffset != nil {
		t.Fatalf("last page = %+v", ls)
	}
	if r, _ := e.failJSON("tag", "ls", "--limit", "-1"); r.code != exitUsage {
		t.Fatalf("negative limit: exit %d", r.code)
	}
	if out := e.ok("tag", "ls", "warm"); !strings.Contains(out, "Khruangbin") || !strings.Contains(out, "warm, funk") {
		t.Fatalf("tag ls table:\n%s", out)
	}
}

func TestPlaylistLs(t *testing.T) {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.fake.Lock()
	e.fake.Playlists = append(e.fake.Playlists,
		&fakespotify.Playlist{ID: "0ZetaPlaylist000000000", Name: "Zeta", Description: "last", OwnerID: fakespotify.MeID, Snapshot: "snapZ"},
		&fakespotify.Playlist{ID: "0AlphaPlaylist00000000", Name: "alpha", OwnerID: fakespotify.MeID, Collaborative: true, Snapshot: "snapL"})
	e.fake.Unlock()
	e.ok("sync")
	e.ok("playlist", "manage", sundayID)
	e.exec(`UPDATE playlists SET snapshot_id = NULL WHERE id = '0ZetaPlaylist000000000'`)

	var ls contract.List[store.PlaylistListing]
	e.docOK("playlist.ls", &ls, "playlist", "ls")
	ids := make([]string, len(ls.Items))
	for i, p := range ls.Items {
		ids[i] = p.ID
	}
	if ls.Total != 3 || !slices.Equal(ids, []string{sundayID, "0AlphaPlaylist00000000", "0ZetaPlaylist000000000"}) ||
		!slices.Equal(ls.Order, []string{"-managed", "name_key", "id"}) {
		t.Fatalf("playlist ls = %+v", ls)
	}
	s := ls.Items[0]
	if !s.Managed || s.TrackCount != 3 || s.URI != "spotify:playlist:"+sundayID || s.Description == nil || *s.Description != "" ||
		s.SnapshotID == nil || *s.SnapshotID != "snapA" || s.LastAddedAt == nil || *s.LastAddedAt != "2026-10-03T00:00:00.000Z" ||
		s.FetchedAt == nil || s.CreatedBySpindle || s.Collaborative {
		t.Fatalf("sunday = %+v", s)
	}
	if a := ls.Items[1]; !a.Collaborative || a.LastAddedAt != nil || a.TrackCount != 0 {
		t.Fatalf("alpha = %+v", a)
	}
	if z := ls.Items[2]; z.SnapshotID != nil || z.FetchedAt != nil || *z.Description != "last" {
		t.Fatalf("never read = %+v", z)
	}
	e.docOK("playlist.ls", &ls, "playlist", "ls", "--managed")
	if ls.Total != 1 || ls.Items[0].ID != sundayID {
		t.Fatalf("--managed = %+v", ls)
	}
	e.docOK("playlist.ls", &ls, "playlist", "ls", "--limit", "1", "--offset", "1")
	if ls.Total != 3 || len(ls.Items) != 1 || ls.Items[0].Name != "alpha" || *ls.NextOffset != 2 {
		t.Fatalf("page = %+v", ls)
	}
	if out := e.ok("playlist", "ls"); !strings.Contains(out, "Sunday Slow") || !strings.Contains(out, "2026-10-03") {
		t.Fatalf("playlist ls table:\n%s", out)
	}
}
