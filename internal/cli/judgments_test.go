package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const maria = `track:Khruangbin - Maria También`

func syncedCLI(t *testing.T) *cliEnv {
	e := newCLI(t)
	e.login()
	e.seedLibrary()
	e.ok("sync")
	return e
}

// subjectID is the id of a closed subject reference decoded as JSON.
func subjectID(ref any) string {
	m, _ := ref.(map[string]any)
	id, _ := m["id"].(string)
	return id
}

func subjectName(ref any) string {
	m, _ := ref.(map[string]any)
	name, _ := m["name"].(string)
	return name
}

// tagSummary renders a result's tag changes as "+warm:recorded -party:not_tagged".
func tagSummary(r tagSubjectResult) string {
	var parts []string
	for _, t := range r.Tags {
		sign := "+"
		if t.Op == "remove" {
			sign = "-"
		}
		parts = append(parts, sign+t.Tag.Tag+":"+t.Status)
	}
	return strings.Join(parts, " ")
}

func TestTagAddAndRm(t *testing.T) {
	e := syncedCLI(t)
	if out := e.ok("vocab", "ls", "--kind", "energy"); !regexp.MustCompile(`(?s)low.*mid.*high.*peak`).MatchString(out) {
		t.Fatalf("energy scale order:\n%s", out)
	}

	var w tagWriteData
	e.docOK("tag.write", &w, "tag", "add", maria, "warm", "mid", "dinner", "chill", "--reason", "unhurried groove")
	r := w.Results[0]
	if w.Command != "tag add" || w.Counts != (tagWriteCounts{1, 4, 0}) || w.RecordedAt == nil || r.Status != "recorded" ||
		subjectID(r.Subject) != fakespotify.TrackMaria || subjectName(r.Subject) != "Maria También" || r.Match.Status != "unique" ||
		*r.Location.Arg != 0 || r.Reason != "unhurried groove" || len(r.Judgments) != 4 {
		t.Fatalf("tag add = %+v", w)
	}
	if ch := r.Tags[3]; ch.Given != "chill" || ch.Tag.Tag != "calm" || ch.Tag.Kind != "mood" || ch.MatchType != "alias" ||
		*ch.Location.Arg != 4 || ch.Status != "recorded" || *ch.JudgmentID != r.Judgments[3].ID {
		t.Fatalf("alias tag change = %+v", ch)
	}

	// Replaying records nothing (G8).
	e.docOK("tag.write", &w, "tag", "add", maria, "warm", "--reason", "again")
	if w.Counts != (tagWriteCounts{1, 0, 1}) || w.RecordedAt != nil || w.Results[0].Status != "unchanged" ||
		tagSummary(w.Results[0]) != "+warm:already_tagged" || w.Results[0].Tags[0].JudgmentID != nil {
		t.Fatalf("repeat add = %+v", w)
	}

	// A new energy level replaces the old one with a generated judgment.
	e.docOK("tag.write", &w, "tag", "add", "https://open.spotify.com/intl-de/track/"+fakespotify.TrackMaria+"?si=abc", "high", "--reason", "the outro builds")
	js := w.Results[0].Judgments
	if w.Counts.JudgmentCount != 2 || len(js) != 2 || *js[0].Tag != "mid" || js[0].Op != "remove" || js[0].Cause != "energy_replaced" ||
		*js[0].CauseRef != "high" || js[1].Cause != "requested" || js[1].CauseRef != nil {
		t.Fatalf("energy replace = %+v", w)
	}

	e.docOK("tag.write", &w, "tag", "rm", "spotify:track:"+fakespotify.TrackMaria, "dinner", "party", "--reason", "not for dinner")
	if w.Command != "tag rm" || tagSummary(w.Results[0]) != "-dinner:recorded -party:not_tagged" || w.Counts != (tagWriteCounts{1, 1, 1}) {
		t.Fatalf("tag rm = %+v", w)
	}
	if out := e.ok("tag", "rm", maria, "party", "--reason", "x"); !strings.Contains(out, "Recorded 0 judgments on 1 subject (1 tag changes already as asked)") {
		t.Fatalf("rm table:\n%s", out)
	}

	// Several subjects; one given twice is written once, at its first index.
	e.docOK("tag.write", &w, "tag", "add", "artist:Khruangbin", "spotify:artist:"+fakespotify.ArtistBonobo, "artist:khruangbin", "funk", "--reason", "groove-led")
	if len(w.Results) != 2 || w.Counts.JudgmentCount != 2 || w.Results[0].Index != 0 || w.Results[1].Index != 1 {
		t.Fatalf("several subjects = %+v", w)
	}
}

func TestTagWriteErrors(t *testing.T) {
	e := syncedCLI(t)
	if r := e.fail("tag", "add", maria, "warm"); r.code != exitUsage || !strings.Contains(r.stderr, "--reason is required") {
		t.Fatalf("no reason: %s", r.stderr)
	}
	r, ej := e.failJSON("tag", "add", maria, "chil", "warmm", "--reason", "x")
	if r.code != exitNotFound || ej.Code != "unknown_tag" || fixArgv(ej) != "spindle vocab ls" || len(ej.Problems) != 2 ||
		*ej.Problems[0].Location.Arg != 1 || *ej.Problems[1].Location.Arg != 2 ||
		firstTag(ej.Problems[0].Match) != "calm" || firstTag(ej.Problems[1].Match) != "warm" || !strings.Contains(r.stderr, `"spindle","vocab","add","chil"`) {
		t.Fatalf("unknown tags with suggestions: %s", r.stderr)
	}
	r = e.fail("tag", "add", maria, "qwxz", "--reason", "x")
	if !strings.Contains(r.stderr, "fix: spindle vocab add qwxz --kind <mood|energy|context|genre>") {
		t.Fatalf("unknown tag without suggestions: %s", r.stderr)
	}
	if r, ej := e.failJSON("tag", "add", maria, "low", "peak", "--reason", "x"); r.code != exitUsage || ej.Code != "multiple_energy" || !strings.Contains(ej.Message, "one energy level") {
		t.Fatalf("two energy tags: %s", r.stderr)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"Khruangbin", "warm"}, exitUsage, "is not a subject"},
		{[]string{maria, "warm", "artist:Bonobo"}, exitUsage, "subjects come before the tags"},
		{[]string{maria, ""}, exitUsage, "tag is empty"},
		{[]string{"spotify:track:0000000000000000000000", "warm"}, exitNotFound, "fix: spindle sync"},
		{[]string{"https://open.spotify.com/episode/0000000000000000000000", "warm"}, exitUsage, "is a episode"},
		{[]string{"track:https://open.spotify.com/album/" + fakespotify.AlbumConTodo, "warm"}, exitUsage, "is a album, not a track"},
		{[]string{"-", "-", "warm"}, exitUsage, "may be given once"},
	} {
		if r := e.fail(append(append([]string{"tag", "add"}, tc.args...), "--reason", "x")...); r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
			t.Fatalf("%v: %d %s", tc.args, r.code, r.stderr)
		}
	}
	r = e.fail("tag", "add", "track:khruangbin", "warm", "--reason", "my reason")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "fix: spindle tag add <one of the candidate URIs> warm --reason 'my reason'") ||
		strings.Count(r.stderr, fakespotify.TrackMaria) != 1 {
		t.Fatalf("ambiguous subject: %s", r.stderr)
	}
	r, ej = e.failJSON("tag", "add", "track:khruangbin", "album:Nothing Here", "artist:Bonobo", "warm", "--reason", "x")
	if len(ej.Problems) != 2 || *ej.Problems[0].Location.Arg != 0 || ej.Problems[0].Match == nil ||
		*ej.Problems[1].Location.Arg != 1 || ej.Code.ExitCode() != exitNotFound || r.code != exitNotFound {
		t.Fatalf("batch subject errors: %s", r.stderr)
	}
}

// Subjects on stdin are JSON Lines: strings, {uri} or {type, id}.
func TestSubjectLines(t *testing.T) {
	e := syncedCLI(t)
	e.stdin = e.ok("sql", "--raw", "SELECT json_quote('track:' || track_id) FROM saved_tracks ORDER BY added_at")
	if !strings.HasPrefix(e.stdin, `"track:`) || len(strings.Split(strings.TrimSpace(e.stdin), "\n")) < 3 {
		t.Fatalf("sql --raw = %q", e.stdin)
	}
	var w tagWriteData
	e.docOK("tag.write", &w, "tag", "add", "-", "focus", "--reason", "steady")
	if w.Counts.SubjectCount < 3 || *w.Results[0].Location.Line != 1 || w.Results[0].Location.Source != "stdin" || w.Results[1].Index != 1 {
		t.Fatalf("stdin subjects = %+v", w.Results[0])
	}
	e.stdin = `{"uri": "spotify:artist:` + fakespotify.ArtistBonobo + `"}` + "\n\n" + `{"type": "artist", "id": "` + fakespotify.ArtistBonobo + `", "version": 1}` + "\n"
	e.docOK("tag.write", &w, "tag", "add", "-", "funk", "--reason", "x")
	if len(w.Results) != 1 || subjectID(w.Results[0].Subject) != fakespotify.ArtistBonobo {
		t.Fatalf("structured subjects = %+v", w)
	}

	e.stdin = "\"artist:Khruangbin\"\n# comment\nartist:Bonobo\n\"artist:Nobody At All\"\n{\"uri\": \"spotify:episode:x\"}\n{\"type\": \"song\", \"id\": \"x\"}\n"
	r, ej := e.failJSON("tag", "add", "-", "warm", "--reason", "x")
	codes := []string{}
	for _, p := range ej.Problems {
		codes = append(codes, string(p.Code)+"@"+locationText(p.Location))
	}
	want := []string{"comment_not_allowed@stdin line 2", "json_syntax@stdin line 3, column 1", "invalid_uri@stdin line 5 (/uri)", "invalid_value@stdin line 6 (/type)"}
	if r.code != exitUsage || !slices.Equal(codes, want) {
		t.Fatalf("bad stdin lines: %v\n%s", codes, r.stderr)
	}
	e.stdin = "\"artist:Khruangbin\"\n\"artist:Nobody At All\"\n\"artist:Also Nobody\"\n"
	r = e.fail("tag", "add", "-", "warm", "--reason", "x")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "stdin line 2") || !strings.Contains(r.stderr, "stdin line 3") || !strings.Contains(r.stderr, "nothing was recorded") {
		t.Fatalf("unknown stdin subjects: %s", r.stderr)
	}
}

func TestTagApply(t *testing.T) {
	e := syncedCLI(t)
	e.stdin = `{"subject": "artist:Tycho", "add": ["dreamy"], "reason": "x"}` + "\n"
	if r := e.fail("tag", "apply"); r.code != exitNotFound || !strings.Contains(r.stderr, "stdin line 1 (/subject):") {
		t.Fatalf("apply unknown subject: %s", r.stderr)
	}
	// Schema problems are all reported, located by line and pointer.
	e.stdin = `{"subject": "artist:Bonobo", "add": ["dreamy", "low"], "remove": ["funk"], "reason": "hazy"}
{"subject": "artist:Khruangbin", "add": ["warm"]}
not json
{"subject": "artist:Khruangbin", "add": [], "reason": "x", "why": "y"}
{"subject": "artist:Khruangbin", "add": ["warm", "warm"], "reason": "  "}
# a comment
{"subject": "artist:Bonobo", "add": ["warm"], "reason": "x"} trailing
`
	_, ej := e.failJSON("tag", "apply", "-")
	got := []string{}
	for _, p := range ej.Problems {
		got = append(got, string(p.Code)+"@"+locationText(p.Location))
	}
	want := []string{"reason_required@stdin line 2", "json_syntax@stdin line 3, column 2", "unknown_field@stdin line 4 (/why)",
		"invalid_value@stdin line 5 (/add/1)", "reason_required@stdin line 5 (/reason)", "comment_not_allowed@stdin line 6",
		"json_syntax@stdin line 7, column 62"}
	if !slices.Equal(got, want) || ej.Code != "reason_required" {
		t.Fatalf("apply schema problems = %v (%s)", got, ej.Code)
	}
	e.stdin = `{"subject": "artist:Khruangbin", "add": [], "reason": "x"}` + "\n"
	if _, ej := e.failJSON("tag", "apply"); ej.Code != "no_changes" {
		t.Fatalf("empty add = %+v", ej)
	}

	// Resolution problems: unknown tags, energy, overlap, duplicates.
	e.stdin = `{"subject": "artist:Bonobo", "add": ["low", "high"], "reason": "x"}
{"subject": "track:Khruangbin - Maria También", "add": ["dremy"], "reason": "x"}
{"subject": "artist:Khruangbin", "add": ["warm"], "remove": ["warm"], "reason": "x"}
{"subject": {"type": "artist", "id": "` + fakespotify.ArtistBonobo + `"}, "add": ["warm"], "reason": "x"}
`
	r, ej := e.failJSON("tag", "apply")
	got = got[:0]
	for _, p := range ej.Problems {
		got = append(got, string(p.Code)+"@"+locationText(p.Location))
	}
	want = []string{"multiple_energy@stdin line 1 (/add/1)", "unknown_tag@stdin line 2 (/add/0)", "add_remove_overlap@stdin line 3 (/remove/0)",
		"duplicate_subject@stdin line 4 (/subject)"}
	if !slices.Equal(got, want) || ej.Problems[3].Related[0].Line == nil || *ej.Problems[3].Related[0].Line != 1 ||
		firstTag(ej.Problems[1].Match) != "dreamy" || r.code != exitUsage {
		t.Fatalf("apply resolution problems = %v\n%s", got, r.stderr)
	}

	path := filepath.Join(t.TempDir(), "tags.jsonl")
	os.WriteFile(path, []byte(`{"version": 1, "subject": "artist:Bonobo", "add": ["dreamy", "low"], "remove": ["funk"], "reason": "hazy"}`+"\n"+
		`{"subject": "artist:Khruangbin", "add": ["warm", "late-night"], "reason": "evening"}`+"\n"), 0o644)
	var w tagWriteData
	e.docOK("tag.write", &w, "tag", "apply", path)
	if w.Command != "tag apply" || len(w.Results) != 2 || tagSummary(w.Results[0]) != "+dreamy:recorded +low:recorded -funk:not_tagged" ||
		tagSummary(w.Results[1]) != "+warm:recorded +late night:recorded" || *w.Results[0].Location.Path != path ||
		*w.Results[0].Location.Pointer != "/subject" || *w.Results[0].Tags[2].Location.Pointer != "/remove/0" {
		t.Fatalf("apply = %+v", w)
	}
	// Replaying the file records nothing.
	e.docOK("tag.write", &w, "tag", "apply", path)
	if w.Counts.JudgmentCount != 0 || w.Counts.UnchangedCount != 5 || w.RecordedAt != nil {
		t.Fatalf("replayed apply = %+v", w.Counts)
	}
}

func TestNote(t *testing.T) {
	e := syncedCLI(t)
	var n noteWriteData
	e.docOK("note.write", &n, "note", "artist:Khruangbin", "Best as a late-night backdrop")
	if n.Text != "Best as a late-night backdrop" || n.Counts != (noteWriteCounts{1, 1, 0}) || n.Results[0].Status != "recorded" ||
		n.Results[0].Note.JudgmentID == 0 || n.RecordedAt == nil || n.Results[0].Note.CreatedAt != *n.RecordedAt {
		t.Fatalf("note = %+v", n)
	}
	out := e.ok("show", "artist", "khruangbin")
	if !regexp.MustCompile(`note \d{4}-\d{2}-\d{2}: Best as a late-night backdrop`).MatchString(out) {
		t.Fatalf("show artist notes:\n%s", out)
	}
	if r := e.fail("note", "artist:Khruangbin", "  "); r.code != exitUsage || !strings.Contains(r.stderr, "fix: spindle note --help") {
		t.Fatalf("empty note: %d %s", r.code, r.stderr)
	}
	if r := e.fail("note", "artist:Bonobo", "evening", "listening"); r.code != exitUsage || !strings.Contains(r.stderr, "comes last") {
		t.Fatalf("unquoted note: %s", r.stderr)
	}
	e.stdin = "\"artist:Bonobo\"\n\"artist:Khruangbin\"\n"
	e.docOK("note.write", &n, "note", "-", "evening listening")
	if len(n.Results) != 2 || n.Counts.RecordedCount != 2 {
		t.Fatalf("note stdin = %+v", n)
	}
	// The same note again is already_noted; a different one is recorded.
	first := n.Results[1].Note
	e.stdin = "\"artist:Bonobo\"\n\"artist:Khruangbin\"\n"
	e.docOK("note.write", &n, "note", "-", "evening listening")
	if n.Counts != (noteWriteCounts{2, 0, 2}) || n.RecordedAt != nil || n.Results[1].Note != first {
		t.Fatalf("repeated note = %+v", n)
	}
	if out := e.ok("profile", "--limit", "2"); !strings.Contains(out, "## Your notes (newest first) (2 of 3)") ||
		!strings.Contains(out, "- artist Khruangbin: evening listening (") || strings.Contains(out, "late-night backdrop") {
		t.Fatalf("profile notes:\n%s", out)
	}
}

func TestVocabChanges(t *testing.T) {
	e := syncedCLI(t)
	e.ok("tag", "add", "artist:Khruangbin", "late night", "--reason", "evening")
	e.ok("tag", "add", "artist:Bonobo", "dreamy", "euphoric", "--reason", "hazy")

	var vc vocabChangeData
	e.docOK("vocab.change", &vc, "vocab", "add", "Bittersweet", "--kind", "mood", "--description", "happy and sad at once")
	if vc.Command != "vocab add" || vc.Action != "added" || vc.Tag.Name != "bittersweet" || vc.Match != nil || vc.RecordedAt != nil || len(vc.Affected) != 0 {
		t.Fatalf("vocab add = %+v", vc)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"vocab", "add", "bittersweet", "--kind", "mood"}, exitConflict, "already a mood tag"},
		{[]string{"vocab", "add", "simmering", "--kind", "energy"}, exitUsage, "need --rank"},
		{[]string{"vocab", "add", "simmering", "--kind", "energy", "--rank", "20"}, exitConflict, `taken by "mid"`},
		{[]string{"vocab", "add", "x", "--kind", "colour"}, exitUsage, "--kind"},
		{[]string{"vocab", "add", "track:abc", "--kind", "genre"}, exitUsage, ""},
		{[]string{"vocab", "add", "a;b", "--kind", "genre"}, exitUsage, ""},
		{[]string{"vocab", "alias", "calm", "warm"}, exitConflict, "already a mood tag"},
		{[]string{"vocab", "alias", "chill", "warm"}, exitConflict, `already an alias of "calm"`},
		{[]string{"vocab", "alias", "x", "nonexistent"}, exitNotFound, `no tag "nonexistent"`},
		{[]string{"vocab", "add", "mellow", "--kind", "mood"}, exitConflict, `already an alias of "calm"`},
		{[]string{"vocab", "rename", "warm", "high", "--reason", "x"}, exitConflict, "only tags of one kind merge"},
	} {
		if r := e.fail(tc.args...); r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
			t.Fatalf("%v: %d %s", tc.args, r.code, r.stderr)
		}
	}
	e.docOK("vocab.change", &vc, "vocab", "add", "simmering", "--kind", "energy", "--rank", "25")
	if *vc.Tag.Rank != 25 {
		t.Fatalf("energy add = %+v", vc.Tag)
	}
	e.docOK("vocab.change", &vc, "vocab", "alias", "Groovy", "funk")
	if vc.Action != "alias_added" || *vc.Alias != "groovy" || vc.Tag.Name != "funk" || !slices.Contains(vc.Tag.Aliases, "groovy") || vc.Match.Top.MatchType != "exact" {
		t.Fatalf("alias = %+v", vc)
	}
	e.docOK("vocab.change", &vc, "vocab", "unalias", "groovy")
	if vc.Action != "alias_removed" || *vc.Alias != "groovy" || slices.Contains(vc.Tag.Aliases, "groovy") || vc.Match.Top.MatchType != "alias" {
		t.Fatalf("unalias = %+v", vc)
	}
	if r := e.fail("tag", "add", "artist:Bonobo", "groovy", "--reason", "x"); r.code != exitNotFound {
		t.Fatalf("removed alias still resolves: %s", r.stderr)
	}

	// Renaming re-tags subjects with generated judgments; the old name keeps
	// resolving.
	e.docOK("vocab.change", &vc, "vocab", "rename", "late night", "after hours", "--reason", "clearer")
	if vc.Action != "renamed" || *vc.OldName != "late night" || *vc.OldNameState != "retired" || *vc.Reason != "clearer" || vc.Counts != (vocabChangeCounts{1, 2}) ||
		vc.Affected[0].Judgments[0].Cause != "vocab_renamed" || *vc.Affected[0].Judgments[0].CauseRef != "after hours" ||
		*vc.Affected[0].Judgments[1].CauseRef != "late night" || vc.RecordedAt == nil || vc.Match.Top.MatchType != "exact" {
		t.Fatalf("rename = %+v", vc)
	}
	var w tagWriteData
	e.docOK("tag.write", &w, "tag", "add", "artist:Bonobo", "late night", "--reason", "x")
	if tg := w.Results[0].Tags[0]; tg.Tag.Tag != "after hours" || tg.MatchType != "renamed" || tg.Given != "late night" {
		t.Fatalf("old name after rename = %+v", tg)
	}
	e.docOK("vocab.change", &vc, "vocab", "rename", "euphoric", "playful", "--reason", "too close")
	if vc.Action != "merged" || vc.Affected[0].Judgments[0].Cause != "vocab_merged" {
		t.Fatalf("merge = %+v", vc)
	}
	e.docOK("vocab.change", &vc, "vocab", "rm", "simmering", "--reason", "unused")
	if vc.Action != "deleted" || vc.Tag != nil || *vc.OldName != "simmering" {
		t.Fatalf("rm unused = %+v", vc)
	}
	e.docOK("vocab.change", &vc, "vocab", "rm", "dreamy", "--reason", "too vague")
	if vc.Action != "retired" || vc.Tag.RetiredAt == nil || vc.Counts != (vocabChangeCounts{1, 1}) ||
		vc.Affected[0].Judgments[0].Cause != "vocab_retired" || vc.Affected[0].Judgments[0].CauseRef != nil {
		t.Fatalf("rm used = %+v", vc)
	}
	if r := e.fail("tag", "add", "artist:Bonobo", "dreamy", "--reason", "x"); r.code != exitNotFound {
		t.Fatalf("retired tag still usable: %s", r.stderr)
	}

	var ls contract.List[store.VocabTag]
	e.docOK("vocab.ls", &ls, "vocab", "ls")
	for _, v := range ls.Items {
		switch v.Name {
		case "after hours":
			if !slices.Contains(v.Replaces, "late night") || !slices.Contains(v.Aliases, "night") || v.UseCount != 2 {
				t.Fatalf("after hours = %+v", v)
			}
		case "late night", "dreamy", "simmering", "euphoric":
			t.Fatalf("retired tag listed: %+v", v)
		}
	}
	e.docOK("vocab.ls", &ls, "vocab", "ls", "--kind", "energy", "--limit", "2", "--offset", "1")
	if ls.Total != 4 || len(ls.Items) != 2 || ls.Items[0].Name != "mid" || ls.NextOffset == nil || *ls.NextOffset != 3 {
		t.Fatalf("paged vocab = %+v", ls)
	}
}

// The vocabulary can be maintained before the first sync.
func TestVocabUnusedTags(t *testing.T) {
	e := newCLI(t)
	if r, ej := e.failJSON("vocab", "add", "chill", "--kind", "mood"); ej.Code != "no_database" || r.code != exitNotFound {
		t.Fatalf("vocab before sync = %d %+v", r.code, ej)
	}
	e.login()
	e.ok("sync")
	if r := e.fail("vocab", "add", "chill", "--kind", "mood"); !strings.Contains(r.stderr, "fix: spindle vocab unalias chill") {
		t.Fatalf("alias clash fix: %s", r.stderr)
	}
	var vc vocabChangeData
	e.docOK("vocab.change", &vc, "vocab", "rename", "latin", "latin american", "--reason", "clearer")
	if *vc.OldNameState != "alias" || vc.Tag.Name != "latin american" || !slices.Contains(vc.Tag.Aliases, "latin") {
		t.Fatalf("unused rename = %+v", vc)
	}
	e.docOK("vocab.change", &vc, "vocab", "rm", "latin american", "--reason", "not needed")
	if vc.Action != "deleted" {
		t.Fatalf("rm after rename = %+v", vc)
	}
	e.ok("vocab", "add", "latin", "--kind", "genre")
	e.docOK("vocab.change", &vc, "vocab", "rename", "calm", "chill", "--reason", "the word people use")
	if vc.Action != "swapped" || *vc.OldNameState != "alias" || !slices.Contains(vc.Tag.Aliases, "calm") {
		t.Fatalf("rename to own alias = %+v", vc)
	}
	if out := e.ok("vocab", "ls", "--kind", "mood"); !regexp.MustCompile(`chill\s+\d*\s*0\s+.*\bcalm\b`).MatchString(out) {
		t.Fatalf("swapped alias:\n%s", out)
	}
	if r := e.fail("sql", "--raw", "--json", "SELECT 1"); r.code != exitUsage {
		t.Fatalf("--raw --json: %s", r.stderr)
	}
}

func TestExport(t *testing.T) {
	e := syncedCLI(t)
	e.ok("tag", "add", maria, "warm", "mid", "--reason", "unhurried groove")
	e.ok("tag", "add", maria, "high", "--reason", "builds")
	e.ok("tag", "add", "artist:Khruangbin", "late night", "--reason", "evening")
	e.ok("vocab", "rename", "late night", "after hours", "--reason", "clearer")
	e.ok("note", "artist:Khruangbin", "a note")

	var exp store.Export
	e.docOK("export", &exp, "export")
	js := exp.Judgments.Items
	if exp.Judgments.Total != 8 || *exp.Judgments.Limit != 0 || subjectName(js[0].Subject) != "Maria También" || *js[0].Reason != "unhurried groove" ||
		js[0].Cause != "requested" || js[0].Text != nil {
		t.Fatalf("export judgments = %+v", js)
	}
	causes := []string{}
	for _, j := range js {
		causes = append(causes, j.Cause+":"+deref(j.CauseRef))
	}
	if strings.Join(causes, " ") != "requested: requested: energy_replaced:high requested: requested: vocab_renamed:after hours vocab_renamed:late night requested:" {
		t.Fatalf("causes = %v", causes)
	}
	if note := js[7]; note.Op != "note" || *note.Text != "a note" || note.Tag != nil || note.Reason != nil {
		t.Fatalf("note in export = %+v", note)
	}
	retired := map[string]string{}
	for _, v := range exp.Vocab.Items {
		if v.RetiredAt != nil {
			retired[v.Name] = deref(v.ReplacedBy)
		}
	}
	if retired["late night"] != "after hours" || len(retired) != 1 {
		t.Fatalf("retired tags in export = %v", retired)
	}

	// Without --json, the same document as YAML.
	var fromYAML map[string]any
	if err := yaml.Unmarshal([]byte(e.ok("export")), &fromYAML); err != nil || fromYAML["schema"] != "urn:spindle:export:2" {
		t.Fatalf("yaml export: %v %v", err, fromYAML["schema"])
	}
	data := fromYAML["data"].(map[string]any)
	first := data["judgments"].(map[string]any)["items"].([]any)[0].(map[string]any)
	if _, ok := first["text"]; !ok || first["text"] != nil {
		t.Fatalf("yaml keeps nulls: %+v", first)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "judgments.json")
	var wrote exportWrite
	e.docOK("export.write", &wrote, "export", "--output", path)
	body, err := os.ReadFile(path)
	if err != nil || wrote.Path != path || wrote.Format != "json" || wrote.Bytes != len(body) || wrote.JudgmentCount != 8 || !json.Valid(body) {
		t.Fatalf("export file: %+v %v", wrote, err)
	}
	r, ej := e.failJSON("export", "--output", path)
	if r.code != exitConflict || ej.Code != "output_exists" || fixArgv(ej) != "spindle export -o "+path+" --overwrite" || ej.Actions[0].Kind != "override" {
		t.Fatalf("existing output: %s", r.stderr)
	}
	e.docOK("export.write", &wrote, "export", "--output", path, "--overwrite")
	ypath := filepath.Join(dir, "judgments.yaml")
	e.docOK("export.write", &wrote, "export", "-o", ypath)
	if body, err := os.ReadFile(ypath); err != nil || wrote.Format != "yaml" || json.Valid(body) {
		t.Fatalf("yaml export file: %v", err)
	}
}

func TestPlaylistManage(t *testing.T) {
	e := syncedCLI(t)
	var m manageData
	e.docOK("playlist.manage", &m, "playlist", "manage", "Sunday Slow", sundayID)
	if m.Command != "playlist manage" || !m.Managed || len(m.Results) != 1 || !m.Results[0].Changed || !m.Results[0].Playlist.Managed ||
		m.Counts != (manageCounts{1, 1}) || m.Results[0].Match.Top.MatchType != "exact" {
		t.Fatalf("manage = %+v", m)
	}
	e.docOK("playlist.manage", &m, "playlist", "manage", sundayID)
	if m.Results[0].Changed || m.Counts.ChangedCount != 0 {
		t.Fatalf("manage again = %+v", m)
	}
	// One unknown playlist refuses the whole batch.
	if r := e.fail("playlist", "unmanage", sundayID, "No Such List", "Nor This"); r.code != exitNotFound || !strings.Contains(r.stderr, "nothing changed") {
		t.Fatalf("bad batch: %s", r.stderr)
	}
	e.docOK("playlist.manage", &m, "playlist", "unmanage", sundayID)
	if m.Managed || !m.Results[0].Changed || m.Results[0].Playlist.Managed {
		t.Fatalf("unmanage = %+v", m)
	}
}
