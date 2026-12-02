package store_test

import (
	"context"
	"errors"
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
	for _, q := range []string{`UPDATE judgments SET reason = 'edited'`, `DELETE FROM judgments`} {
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
		ch, err := store.ApplyTags(ctx, db, subjects, tags, op, "r")
		if err != nil {
			t.Fatal(err)
		}
		return ch
	}
	apply("add", look("low", "focus"), subs...)
	apply("remove", look("focus"), subs[0])
	apply("add", look("focus"), subs[0])
	ch := apply("add", look("peak"), subs...)
	if len(ch) != 2 || ch[0].Replaced[0] != "low" || ch[1].Replaced[0] != "low" {
		t.Fatalf("energy replacement = %+v", ch)
	}
	for _, s := range subs {
		cur, _, err := store.SubjectJudgments(ctx, db, s.Type, s.ID)
		if err != nil || len(cur) != 2 || cur[0].Tag != "peak" || cur[1].Tag != "focus" {
			t.Fatalf("%s current = %+v, %v", s.Name, cur, err)
		}
	}
	list, err := store.TaggedWith(ctx, db, []string{"focus", "peak"}, "track", 1, "narrow")
	if err != nil || list.Total != 2 || len(list.Items) != 1 || list.Hint != "narrow" || list.Items[0].Name == "" {
		t.Fatalf("tagged with = %+v, %v", list, err)
	}
	if list, _ := store.TaggedWith(ctx, db, []string{"focus"}, "artist", 0, ""); list.Total != 0 {
		t.Fatalf("type filter = %+v", list)
	}
	vocab, err := store.ListVocab(ctx, db, "energy")
	if err != nil || len(vocab) != 4 || vocab[3].Name != "peak" || vocab[3].Uses != 2 || vocab[0].Uses != 0 {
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
}
