package store_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func TestJudgmentsAreAppendOnly(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	s, err := store.ResolveSubject(ctx, db, "track", fakespotify.TrackMaria)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := store.LookupTags(ctx, db, []string{"Warm", "  late   NIGHT ", "night"})
	if err != nil || len(tags) != 2 || tags[1].Name != "late night" || tags[1].Kind != "context" {
		t.Fatalf("lookup = %+v, %v", tags, err)
	}
	if _, err := store.ApplyTags(ctx, db, []store.Subject{s}, tags, "add", "why"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE judgments SET reason = 'edited'`, `DELETE FROM judgments`,
		`INSERT OR REPLACE INTO judgments (id, subject_type, subject_id, op, tag, reason, created_at) VALUES (1, 'track', 'x', 'add', 'dark', 'rewritten', 'now')`,
		`REPLACE INTO judgments (id, subject_type, subject_id, op, tag, reason, created_at) VALUES (1, 'track', 'x', 'add', 'dark', 'rewritten', 'now')`} {
		if _, err := db.Exec(q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO judgments (subject_type, subject_id, op, tag, created_at) VALUES ('track', 'x', 'add', 'not-a-tag', 'now')`); err == nil {
		t.Fatal("judgment with a tag outside the vocabulary was stored")
	}
	if _, err := db.Exec(`INSERT INTO judgments (subject_type, subject_id, op, tag, note, created_at) VALUES ('track', 'x', 'note', 'warm', 'n', 'now')`); err == nil {
		t.Fatal("note with a tag was stored")
	}
	if _, err := db.Exec(`INSERT INTO tag_alias (alias, tag, created_at) VALUES ('warm', 'calm', 'now')`); err == nil {
		t.Fatal("alias shadowing a tag was stored")
	}
	if _, err := db.Exec(`INSERT INTO tag_vocab (name, kind, created_at) VALUES ('chill', 'mood', 'now')`); err == nil {
		t.Fatal("tag shadowing an alias was stored")
	}
	if _, err := db.Exec(`INSERT INTO tag_vocab (name, kind, created_at) VALUES ('surge', 'energy', 'now')`); err == nil {
		t.Fatal("energy tag without a rank was stored")
	}
}

func TestCurrentTagsFollowHistory(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	var subs []store.Subject
	for _, ref := range []string{"Maria También", "Texas Sun"} {
		s, err := store.ResolveSubject(ctx, db, "track", ref)
		if err != nil {
			t.Fatal(err)
		}
		subs = append(subs, s)
	}
	look := func(names ...string) []store.ResolvedTag {
		tags, err := store.LookupTags(ctx, db, names)
		if err != nil {
			t.Fatal(err)
		}
		return tags
	}
	apply := func(op string, tags []store.ResolvedTag, subjects ...store.Subject) []store.TagChange {
		w, err := store.ApplyTags(ctx, db, subjects, tags, op, "r")
		if err != nil {
			t.Fatal(err)
		}
		return w.Changes
	}
	apply("add", look("low", "focus"), subs...)
	apply("remove", look("focus"), subs[0])
	apply("add", look("focus"), subs[0])
	ch := apply("add", look("peak"), subs...)
	// Adding peak removes low, a generated judgment naming peak as its cause.
	for _, c := range ch {
		if len(c.Judgments) != 2 || *c.Judgments[0].Tag != "low" || c.Judgments[0].Cause != "energy_replaced" ||
			*c.Judgments[0].CauseRef != "peak" || c.Judgments[1].Cause != "requested" || c.Tags[0].Status != "recorded" {
			t.Fatalf("energy replacement = %+v", c)
		}
	}
	if len(ch) != 2 {
		t.Fatalf("changes = %+v", ch)
	}
	for _, s := range subs {
		cur, _, err := store.SubjectJudgments(ctx, db, s.Type, s.ID)
		if err != nil || len(cur) != 2 || cur[0].Tag != "peak" || cur[1].Tag != "focus" {
			t.Fatalf("%s current = %+v, %v", s.Name, cur, err)
		}
	}
	list, err := store.TaggedWith(ctx, db, store.TagQuery{All: []string{"focus", "peak", "peak"}, Types: []string{"track"}}, 1, 0)
	if err != nil || list.Total != 2 || len(list.Items) != 1 || list.NextOffset == nil || list.Items[0].Name == "" || len(list.Items[0].Tags) != 2 {
		t.Fatalf("tagged with = %+v, %v", list, err)
	}
	if list, _ := store.TaggedWith(ctx, db, store.TagQuery{All: []string{"focus"}, Types: []string{"artist"}}, 0, 0); list.Total != 0 {
		t.Fatalf("type filter = %+v", list)
	}
	vocab, err := store.ListVocab(ctx, db, "energy", false)
	if err != nil || len(vocab) != 4 || vocab[3].Name != "peak" || vocab[3].UseCount != 2 || vocab[0].UseCount != 0 {
		t.Fatalf("vocab = %+v, %v", vocab, err)
	}
}

func TestUnknownTagSuggestions(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	_, err := store.LookupTags(ctx, db, []string{"melancholic", "hip hop", "zzzz", "chil"})
	var ue *store.UnknownTagError
	if !errors.As(err, &ue) || strings.Join(ue.Tags, ",") != "melancholic,zzzz,chil" {
		t.Fatalf("err = %v", err)
	}
	if s := ue.Suggestions["melancholic"]; len(s) == 0 || s[0] != "melancholy" {
		t.Fatalf("melancholic -> %v", s)
	}
	if s := ue.Suggestions["chil"]; len(s) == 0 || s[0] != "calm" {
		t.Fatalf("chil -> %v", s)
	}
	if s := ue.Suggestions["zzzz"]; len(s) != 0 {
		t.Fatalf("zzzz -> %v", s)
	}
}

func TestSuggestionsAvoidFalseFriends(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	for u, want := range map[string]string{
		"melow":      "calm",
		"funky":      "funk",
		"euforic":    "euphoric",
		"uplifting":  "euphoric",
		"driving":    "high",
		"deep house": "house",
		"mellow":     "",
		"intense":    "",
		"trip hop":   "",
		"x":          "",
		"a":          "",
	} {
		_, err := store.LookupTags(ctx, db, []string{u})
		var ue *store.UnknownTagError
		if want == "" && u == "mellow" || want == "" && u == "intense" {
			// Seeded aliases since migration 0006.
			if err != nil {
				t.Errorf("%s: %v", u, err)
			}
			continue
		}
		if !errors.As(err, &ue) {
			t.Fatalf("%s: %v", u, err)
		}
		sug := ue.Suggestions[u]
		switch {
		case want == "" && len(sug) != 0:
			t.Errorf("%s -> %v, want none", u, sug)
		case want != "" && (len(sug) == 0 || sug[0] != want):
			t.Errorf("%s -> %v, want %s first", u, sug, want)
		}
	}
	var inv *store.InvalidError
	if _, err := store.LookupTags(ctx, db, []string{"  "}); !errors.As(err, &inv) {
		t.Fatalf("empty tag: %v", err)
	}
	tags, err := store.LookupTags(ctx, db, []string{"Late-Night", "hip_hop", "R&B"})
	if err != nil || tags[0].Name != "late night" || tags[1].Name != "hip hop" || tags[2].Name != "r&b" {
		t.Fatalf("normalized = %+v, %v", tags, err)
	}
}

func TestRenameKeepsEnergyScale(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	s, err := store.ResolveSubject(ctx, db, "track", fakespotify.TrackMaria)
	if err != nil {
		t.Fatal(err)
	}
	tags, _ := store.LookupTags(ctx, db, []string{"peak"})
	if _, err := store.ApplyTags(ctx, db, []store.Subject{s}, tags, "add", "loud"); err != nil {
		t.Fatal(err)
	}
	ch, err := store.RenameTag(ctx, db, "peak", "max", "shorter")
	if err != nil || ch.Action != "renamed" || len(ch.Affected) != 1 || ch.JudgmentCount() != 2 || ch.Tag.Name != "max" ||
		ch.Affected[0].Judgments[0].Cause != "vocab_renamed" || *ch.Affected[0].Judgments[1].CauseRef != "peak" {
		t.Fatalf("rename = %+v, %v", ch, err)
	}
	vocab, _ := store.ListVocab(ctx, db, "energy", false)
	if len(vocab) != 4 || vocab[3].Name != "max" || *vocab[3].Rank != 40 || vocab[3].UseCount != 1 {
		t.Fatalf("energy scale after rename = %+v", vocab)
	}
	cur, _, _ := store.SubjectJudgments(ctx, db, "track", fakespotify.TrackMaria)
	if len(cur) != 1 || cur[0].Tag != "max" || cur[0].Reason != "shorter" {
		t.Fatalf("current = %+v", cur)
	}
	if _, err := db.Exec(`INSERT INTO judgments (subject_type, subject_id, op, tag, created_at) VALUES ('track', 'x', 'add', 'peak', 'now')`); err == nil {
		t.Fatal("a retired tag was added")
	}
	if _, err := store.AddVocab(ctx, db, "peak", "mood", nil, ""); err == nil {
		t.Fatal("a retired energy name came back as a mood")
	}
	if _, err := store.AddVocab(ctx, db, "peak", "energy", ptr(40), ""); err == nil {
		t.Fatal("revived onto a taken rank")
	}
	if _, err := store.AddVocab(ctx, db, "peak", "energy", ptr(50), ""); err != nil {
		t.Fatalf("revive: %v", err)
	}
	if tags, err := store.LookupTags(ctx, db, []string{"peak"}); err != nil || tags[0].Name != "peak" {
		t.Fatalf("revived tag = %+v, %v", tags, err)
	}

	ch, err = store.RenameTag(ctx, db, "low", "quiet", "softer word")
	if err != nil || ch.OldNameState != "alias" || ch.OldName != "low" {
		t.Fatalf("unused rename = %+v, %v", ch, err)
	}
	if ch, err := store.RenameTag(ctx, db, "quiet", "low", "undo"); err != nil || ch.Action != "swapped" {
		t.Fatalf("rename to its own alias: %+v, %v", ch, err)
	}
	vocab, _ = store.ListVocab(ctx, db, "energy", false)
	if vocab[0].Name != "low" || *vocab[0].Rank != 10 || len(vocab[0].Aliases) != 1 || vocab[0].Aliases[0] != "quiet" {
		t.Fatalf("after renaming back = %+v", vocab[0])
	}
	// A tag renamed into another can be dropped (its old name stays retired).
	if _, err := store.RenameTag(ctx, db, "max", "loudest", "x"); err != nil {
		t.Fatal(err)
	}
	var ve *store.VocabError
	if _, err := store.RemoveAlias(ctx, db, "max"); !errors.As(err, &ve) || ve.Fix != "spindle vocab add max --kind energy --rank <a free rank>" {
		t.Fatalf("unalias a renamed tag: %v", err)
	}
	if ch, err := store.RetireTag(ctx, db, "loudest", "x"); err != nil || ch.Action != "retired" {
		t.Fatalf("retire renamed = %+v, %v", ch, err)
	}
	all, _ := store.ListVocab(ctx, db, "energy", true)
	for _, v := range all {
		if v.Name == "max" && v.ReplacedBy != nil {
			t.Fatalf("max still points at retired loudest: %+v", v)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestAddVocabReturnsStoredTag(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	ch, err := store.AddVocab(ctx, db, "  Bittersweet ", "mood", nil, "happy and sad")
	if err != nil || ch.Action != "added" {
		t.Fatalf("add = %+v, %v", ch, err)
	}
	if added := ch.Tag; added.Name != "bittersweet" || *added.Description != "happy and sad" || added.UseCount != 0 ||
		added.Aliases == nil || added.Replaces == nil || added.RetiredAt != nil {
		t.Fatalf("add = %+v", added)
	}
	s, err := store.ResolveSubject(ctx, db, "track", fakespotify.TrackMaria)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := store.LookupTags(ctx, db, []string{"bittersweet"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyTags(ctx, db, []store.Subject{s}, tags, "add", "why"); err != nil {
		t.Fatal(err)
	}
	if ch, err := store.RetireTag(ctx, db, "bittersweet", "unused"); err != nil || ch.Action != "retired" {
		t.Fatalf("retire = %+v, %v", ch, err)
	}
	// Reviving without a description keeps the stored one; the result must
	// say so rather than echo the empty argument.
	rch, err := store.AddVocab(ctx, db, "bittersweet", "mood", nil, "")
	if err != nil || rch.Action != "revived" {
		t.Fatal(rch, err)
	}
	revived := *rch.Tag
	live, err := store.ListVocab(ctx, db, "mood", false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(live, func(v store.VocabTag) bool { return v.Name == "bittersweet" })
	if i < 0 || *revived.Description != "happy and sad" || !reflect.DeepEqual(revived, live[i]) {
		t.Fatalf("revived = %+v, stored = %+v", revived, live)
	}
}

func TestResolveAlbum(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	seed(t, db)
	var name, artist string
	if err := db.QueryRow(`SELECT al.name, a.name FROM albums al JOIN album_artists x ON x.album_id = al.id JOIN artists a ON a.id = x.artist_id LIMIT 1`).Scan(&name, &artist); err != nil {
		t.Fatal(err)
	}
	s, err := store.ResolveSubject(ctx, db, "album", artist+" - "+strings.ToUpper(name))
	if err != nil || s.Type != "album" || !strings.HasSuffix(s.Name, " - "+name) {
		t.Fatalf("album = %+v, %v", s, err)
	}
	if _, err := store.ResolveSubject(ctx, db, "album", "Nobody - Nothing"); err == nil {
		t.Fatal("unknown album resolved")
	}
	if _, err := db.Exec(`UPDATE albums SET name = 'Live - 1975' WHERE id = ?`, fakespotify.AlbumConTodo); err != nil {
		t.Fatal(err)
	}
	if s, err := store.ResolveSubject(ctx, db, "album", "Live - 1975"); err != nil || s.ID != fakespotify.AlbumConTodo {
		t.Fatalf("title with a dash = %+v, %v", s, err)
	}
}

func TestLegacyNamesAndNormalization(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	if _, err := db.Exec(`INSERT INTO tag_vocab (name, kind, created_at) VALUES ('lo-fi', 'genre', 'now')`); err != nil {
		t.Fatal(err)
	}
	tags, err := store.LookupTags(ctx, db, []string{"Lo-Fi"})
	if err != nil || tags[0].Name != "lo-fi" {
		t.Fatalf("legacy name = %+v, %v", tags, err)
	}
	var ve *store.VocabError
	if _, err := store.AddVocab(ctx, db, "lo fi", "genre", nil, ""); !errors.As(err, &ve) || !strings.Contains(ve.Fix, "vocab rename lo-fi 'lo fi'") {
		t.Fatalf("shadowing a legacy name: %v", err)
	}
	if _, err := store.RenameTag(ctx, db, "lo-fi", "lo fi", "new spelling"); err != nil {
		t.Fatalf("rename legacy to its own spelling: %v", err)
	}
	if tags, err := store.LookupTags(ctx, db, []string{"lo-fi"}); err != nil || tags[0].Name != "lo fi" {
		t.Fatalf("after respelling = %+v, %v", tags, err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM tag_alias WHERE alias = 'hip-hop'`).Scan(&n)
	if n != 0 {
		t.Fatal("the hip-hop seed alias survived migration 0006")
	}
	if store.NormalizeTag("Cafe\u0301") != "café" {
		t.Fatalf("NFC = %q", store.NormalizeTag("Cafe\u0301"))
	}
	for u, want := range map[string]string{"punk": "", "work-out": "workout"} {
		_, err := store.LookupTags(ctx, db, []string{u})
		var ue *store.UnknownTagError
		if !errors.As(err, &ue) {
			t.Fatalf("%s: %v", u, err)
		}
		sug := ue.Suggestions[store.NormalizeTag(u)]
		if want == "" && slices.Contains(sug, "funk") || want != "" && (len(sug) == 0 || sug[0] != want) {
			t.Errorf("%s -> %v", u, sug)
		}
	}
}
