package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/spotify"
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

// addFakeTrack adds a copy of the fake catalog's track base under a new ID
// and title, on the album albumID (a new album named albumName when it is
// not base's).
func (e *cliEnv) addFakeTrack(base, id, name, albumID, albumName string) {
	e.t.Helper()
	var t map[string]any
	if err := json.Unmarshal(e.fake.Tracks[base], &t); err != nil {
		e.t.Fatal(err)
	}
	t["id"], t["name"], t["uri"] = id, name, spotify.TrackURI(id)
	album := map[string]any{}
	for k, v := range t["album"].(map[string]any) {
		album[k] = v
	}
	if album["id"] != albumID {
		album["id"], album["name"], album["uri"] = albumID, albumName, "spotify:album:"+albumID
	}
	t["album"] = album
	raw, err := json.Marshal(t)
	if err != nil {
		e.t.Fatal(err)
	}
	e.fake.Tracks[id] = raw
}

// auditDup decodes an audit duplicate.
type auditDup struct {
	Playlist contract.PlaylistRef     `json:"playlist"`
	Kind     string                   `json:"kind"`
	Copies   []contract.PlaylistEntry `json:"copies"`
}

type auditData struct {
	StaleDays    int                                  `json:"stale_days"`
	Duplicates   contract.List[auditDup]              `json:"duplicates"`
	Unplaylisted contract.List[store.Unplaylisted]    `json:"unplaylisted"`
	Stale        contract.List[store.StalePlaylist]   `json:"stale"`
	Skipped      contract.List[store.SkippedPlaylist] `json:"skipped"`
}

func positions(copies []contract.PlaylistEntry) []int {
	out := make([]int, len(copies))
	for i, c := range copies {
		out[i] = c.Position
	}
	return out
}

func TestAudit(t *testing.T) {
	const (
		keralaRemaster = "1ZFQgnSr4abu0fHJLOMRem"
		keralaLive     = "1ZFQgnSr4abu0fHJLOMLiv"
		breakMono      = "3S5eKRWXcfIL9YjbjJ1Mno"
		mixID          = "0BonoboMix000000000000"
	)
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	recent := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	item := func(uri, at string) fakespotify.Item {
		return fakespotify.Item{URI: uri, AddedAt: at, AddedBy: fakespotify.MeID}
	}
	e.fake.Lock()
	e.addFakeTrack(fakespotify.TrackKerala, keralaRemaster, "Kerala - Remastered 2019", "7tWn7Qv1Fr1JYM5qTdlRem", "Migration (Remastered)")
	e.addFakeTrack(fakespotify.TrackKerala, keralaLive, "Kerala - Live", "7tWn7Qv1Fr1JYM5qTdlLiv", "Live at the Hollywood Bowl")
	e.addFakeTrack(fakespotify.TrackBreak, breakMono, "Break Apart (Mono)", fakespotify.AlbumMigration, "")
	p := e.fake.Playlist(sundayID)
	p.Items = append(p.Items, item(uri(fakespotify.TrackMaria), "2026-10-04T00:00:00Z"), item(uri(keralaRemaster), "2026-10-05T00:00:00Z"))
	e.fake.Playlists = append(e.fake.Playlists,
		// Kerala - Live is another version and Break Apart (Mono) another
		// track of the same album: neither is a duplicate.
		&fakespotify.Playlist{ID: mixID, Name: "Bonobo Mix", OwnerID: fakespotify.MeID, Snapshot: "snapM", Items: []fakespotify.Item{
			item(uri(fakespotify.TrackKerala), recent), item(uri(keralaLive), recent), item(uri(fakespotify.TrackBreak), recent),
			item(uri(breakMono), recent), item(fakespotify.EpisodeURI, recent), item(fakespotify.EpisodeURI, recent)}},
		&fakespotify.Playlist{ID: "0EmptyPlaylist00000000", Name: "Empty", OwnerID: fakespotify.MeID, Snapshot: "snapE"},
		&fakespotify.Playlist{ID: "0UndatedPlaylist000000", Name: "Undated", OwnerID: fakespotify.MeID, Snapshot: "snapU",
			Items: []fakespotify.Item{item(uri(fakespotify.TrackFriday), "")}},
		&fakespotify.Playlist{ID: "0UnreadPlaylist0000000", Name: "Unread", OwnerID: fakespotify.MeID, Snapshot: "snapR"})
	e.fake.Unlock()
	e.ok("sync")
	e.exec(`UPDATE playlists SET snapshot_id = NULL WHERE id = '0UnreadPlaylist0000000'`)

	var au auditData
	e.docOK("audit", &au, "audit", "--stale-days", "30")
	d := au.Duplicates
	if au.StaleDays != 30 || d.Total != 3 || !slices.Equal(d.Order, []string{"playlist.name_key", "playlist.id", "first_position"}) {
		t.Fatalf("duplicates = %+v", d)
	}
	if g := d.Items[0]; g.Playlist.ID != mixID || g.Kind != "same_track" || !slices.Equal(positions(g.Copies), []int{4, 5}) || g.Copies[0].Kind != "episode" {
		t.Fatalf("episode copies = %+v", g)
	}
	if g := d.Items[1]; g.Playlist.ID != sundayID || g.Kind != "same_track" || !slices.Equal(positions(g.Copies), []int{0, 3}) ||
		g.Copies[1].Track.ID != fakespotify.TrackMaria || *g.Copies[1].AddedAt != "2026-10-04T00:00:00.000Z" {
		t.Fatalf("same track = %+v", g)
	}
	if g := d.Items[2]; g.Kind != "same_song" || !slices.Equal(positions(g.Copies), []int{1, 4}) ||
		g.Copies[0].Track.ID != fakespotify.TrackKerala || g.Copies[1].Track.ID != keralaRemaster {
		t.Fatalf("same song = %+v", g)
	}

	u := au.Unplaylisted
	if u.Total != 1 || u.Items[0].Track.ID != fakespotify.TrackTexasSun || u.Items[0].SavedAt != "2026-11-19T10:00:00.000Z" ||
		len(u.Items[0].Track.Artists) != 2 || !slices.Equal(u.Order, []string{"-saved_at", "id"}) {
		t.Fatalf("unplaylisted = %+v", u)
	}

	s := au.Stale
	if s.Total != 2 || s.Items[0].Playlist.Name != "Empty" || s.Items[0].Reason != "empty" || s.Items[0].LastAddedAt != nil ||
		s.Items[1].Playlist.ID != sundayID || s.Items[1].Reason != "inactive" || *s.Items[1].LastAddedAt != "2026-10-05T00:00:00.000Z" ||
		*s.Items[1].DaysSinceAdded < 30 {
		t.Fatalf("stale = %+v", s)
	}
	k := au.Skipped
	if k.Total != 2 || k.Items[0].Playlist.Name != "Undated" || k.Items[0].Reason != "no_added_dates" ||
		k.Items[1].Playlist.Name != "Unread" || k.Items[1].Reason != "never_read" {
		t.Fatalf("skipped = %+v", k)
	}

	e.docOK("audit", &au, "audit", "--stale-days", "30", "--limit", "1", "--offset", "1")
	if len(au.Duplicates.Items) != 1 || au.Duplicates.Items[0].Kind != "same_track" || au.Duplicates.Items[0].Playlist.ID != sundayID ||
		*au.Duplicates.NextOffset != 2 || len(au.Unplaylisted.Items) != 0 || au.Stale.Items[0].Playlist.ID != sundayID ||
		au.Skipped.Items[0].Playlist.Name != "Unread" || au.Skipped.NextOffset != nil {
		t.Fatalf("page = %+v", au)
	}
	if r, _ := e.failJSON("audit", "--stale-days", "0"); r.code != exitUsage {
		t.Fatalf("--stale-days 0: exit %d", r.code)
	}
	out := e.ok("audit", "--stale-days", "30")
	for _, want := range []string{"Duplicates in playlists (3)", "same song", "Bonobo - Kerala", "2, 5", "Liked songs in no playlist (1)",
		"Stale playlists (2)", "Not checked for staleness (2)", "no entry has an added date"} {
		if !strings.Contains(out, want) {
			t.Fatalf("audit table lacks %q:\n%s", want, out)
		}
	}
}
