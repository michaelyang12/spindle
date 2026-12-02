package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// TagKinds are the vocabulary kinds, in display order.
var TagKinds = []string{"mood", "energy", "context", "genre"}

// SubjectTypes are what judgments can be about.
var SubjectTypes = []string{"track", "artist", "album", "playlist"}

type VocabTag struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Rank        *int     `json:"rank,omitempty"`
	Description string   `json:"description,omitempty"`
	Aliases     []string `json:"aliases"`
	// Uses counts subjects that currently carry the tag.
	Uses int `json:"uses"`
}

// NormalizeTag lower-cases a tag and collapses its whitespace.
func NormalizeTag(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// ListVocab returns the vocabulary, by kind (TagKinds order), then energy
// rank, then name. kind "" lists every kind.
func ListVocab(ctx context.Context, q Querier, kind string) ([]VocabTag, error) {
	rows, err := q.QueryContext(ctx, `SELECT v.name, v.kind, v.rank, coalesce(v.description, ''),
			coalesce((SELECT group_concat(alias, ',' ORDER BY alias) FROM tag_alias a WHERE a.tag = v.name), ''),
			(SELECT count(*) FROM current_tags c WHERE c.tag = v.name)
		FROM tag_vocab v WHERE ?1 = '' OR v.kind = ?1
		ORDER BY CASE v.kind WHEN 'mood' THEN 0 WHEN 'energy' THEN 1 WHEN 'context' THEN 2 ELSE 3 END, v.rank, v.name`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VocabTag{}
	for rows.Next() {
		var v VocabTag
		var rank sql.NullInt64
		var aliases string
		if err := rows.Scan(&v.Name, &v.Kind, &rank, &v.Description, &aliases, &v.Uses); err != nil {
			return nil, err
		}
		if rank.Valid {
			r := int(rank.Int64)
			v.Rank = &r
		}
		v.Aliases = []string{}
		if aliases != "" {
			v.Aliases = strings.Split(aliases, ",")
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// VocabError is a vocabulary change that cannot be made; Fix is the command
// that resolves it, when there is one.
type VocabError struct {
	Msg string
	Fix string
}

func (e *VocabError) Error() string { return e.Msg }

// AddVocab adds a tag. Energy tags need a rank not used by another energy
// tag; other kinds take none.
func AddVocab(ctx context.Context, db *DB, name, kind string, rank *int, description string) error {
	name = NormalizeTag(name)
	if name == "" {
		return &VocabError{Msg: "tag name is empty"}
	}
	if !slices.Contains(TagKinds, kind) {
		return &VocabError{Msg: fmt.Sprintf("unknown kind %q (kinds: %s)", kind, strings.Join(TagKinds, ", "))}
	}
	if kind == "energy" && rank == nil {
		return &VocabError{Msg: "energy tags need --rank to place them on the scale (low 10, mid 20, high 30, peak 40)",
			Fix: fmt.Sprintf("spindle vocab add %s --kind energy --rank <n>", shellWord(name))}
	}
	if kind != "energy" && rank != nil {
		return &VocabError{Msg: "--rank only applies to energy tags"}
	}
	return db.Tx(ctx, func(tx *sql.Tx) error {
		var kindOf, aliasOf string
		tx.QueryRowContext(ctx, `SELECT kind FROM tag_vocab WHERE name = ?`, name).Scan(&kindOf)
		if kindOf != "" {
			return &VocabError{Msg: fmt.Sprintf("%q is already a %s tag", name, kindOf)}
		}
		tx.QueryRowContext(ctx, `SELECT tag FROM tag_alias WHERE alias = ?`, name).Scan(&aliasOf)
		if aliasOf != "" {
			return &VocabError{Msg: fmt.Sprintf("%q is already an alias of %q", name, aliasOf)}
		}
		if rank != nil {
			var taken string
			tx.QueryRowContext(ctx, `SELECT name FROM tag_vocab WHERE kind = 'energy' AND rank = ?`, *rank).Scan(&taken)
			if taken != "" {
				return &VocabError{Msg: fmt.Sprintf("energy rank %d is taken by %q", *rank, taken)}
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tag_vocab (name, kind, rank, description, created_at) VALUES (?, ?, ?, ?, ?)`,
			name, kind, rank, nullString(description), Now())
		return err
	})
}

// AddAlias makes alias resolve to tag.
func AddAlias(ctx context.Context, db *DB, alias, tag string) error {
	alias, tag = NormalizeTag(alias), NormalizeTag(tag)
	if alias == "" {
		return &VocabError{Msg: "alias is empty"}
	}
	return db.Tx(ctx, func(tx *sql.Tx) error {
		var exists int
		tx.QueryRowContext(ctx, `SELECT count(*) FROM tag_vocab WHERE name = ?`, alias).Scan(&exists)
		if exists > 0 {
			return &VocabError{Msg: fmt.Sprintf("%q is a tag itself, so it cannot be an alias", alias)}
		}
		var current string
		tx.QueryRowContext(ctx, `SELECT tag FROM tag_alias WHERE alias = ?`, alias).Scan(&current)
		if current != "" {
			return &VocabError{Msg: fmt.Sprintf("%q is already an alias of %q", alias, current)}
		}
		tx.QueryRowContext(ctx, `SELECT count(*) FROM tag_vocab WHERE name = ?`, tag).Scan(&exists)
		if exists == 0 {
			return unknownTags(ctx, tx, []string{tag})
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tag_alias (alias, tag, created_at) VALUES (?, ?, ?)`, alias, tag, Now())
		return err
	})
}

// UnknownTagError lists tags that are neither vocabulary tags nor aliases,
// with the closest known names for each.
type UnknownTagError struct {
	Tags        []string
	Suggestions map[string][]string
}

func (e *UnknownTagError) Error() string {
	return fmt.Sprintf("not in the tag vocabulary: %s", strings.Join(e.Tags, ", "))
}

// ResolvedTag is a vocabulary tag named directly or through an alias.
type ResolvedTag struct {
	Name  string
	Kind  string
	Given string
}

// LookupTags maps names and aliases to vocabulary tags, in order and
// without duplicates. Unknown names fail together in an *UnknownTagError.
func LookupTags(ctx context.Context, q Querier, names []string) ([]ResolvedTag, error) {
	var out []ResolvedTag
	var unknown []string
	for _, given := range names {
		n := NormalizeTag(given)
		var r ResolvedTag
		err := q.QueryRowContext(ctx, `SELECT v.name, v.kind FROM tag_vocab v WHERE v.name = ?1
			UNION ALL SELECT v.name, v.kind FROM tag_alias a JOIN tag_vocab v ON v.name = a.tag WHERE a.alias = ?1
			LIMIT 1`, n).Scan(&r.Name, &r.Kind)
		if errors.Is(err, sql.ErrNoRows) {
			if !slices.Contains(unknown, n) {
				unknown = append(unknown, n)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		r.Given = given
		if !slices.ContainsFunc(out, func(x ResolvedTag) bool { return x.Name == r.Name }) {
			out = append(out, r)
		}
	}
	if len(unknown) > 0 {
		return nil, unknownTags(ctx, q, unknown)
	}
	return out, nil
}

// unknownTags builds the *UnknownTagError for unknown, suggesting tags
// whose name or alias is close in spelling or contains the unknown word.
func unknownTags(ctx context.Context, q Querier, unknown []string) error {
	rows, err := q.QueryContext(ctx, `SELECT name, name FROM tag_vocab UNION ALL SELECT alias, tag FROM tag_alias`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type known struct{ word, tag string }
	var all []known
	for rows.Next() {
		var k known
		if err := rows.Scan(&k.word, &k.tag); err != nil {
			return err
		}
		all = append(all, k)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	ue := &UnknownTagError{Tags: unknown, Suggestions: map[string][]string{}}
	for _, u := range unknown {
		type scored struct {
			tag  string
			dist int
		}
		var cands []scored
		for _, k := range all {
			d := editDistance(u, k.word)
			if strings.Contains(k.word, u) || strings.Contains(u, k.word) {
				d = min(d, 1)
			}
			if d <= max(1, len(u)/3) {
				cands = append(cands, scored{k.tag, d})
			}
		}
		slices.SortStableFunc(cands, func(a, b scored) int { return a.dist - b.dist })
		var sug []string
		for _, c := range cands {
			if !slices.Contains(sug, c.tag) && len(sug) < 3 {
				sug = append(sug, c.tag)
			}
		}
		ue.Suggestions[u] = sug
	}
	return ue
}

// editDistance is the Levenshtein distance between a and b, in runes.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// Subject is a library item a judgment is about.
type Subject struct {
	Type string `json:"type" yaml:"type"`
	ID   string `json:"id" yaml:"id"`
	Name string `json:"name" yaml:"name"`
}

// ResolveSubject finds a library item of the given type by ID, URI, URL or
// name, as the show commands do.
func ResolveSubject(ctx context.Context, q Querier, typ, ref string) (Subject, error) {
	var id string
	var err error
	switch typ {
	case "track":
		id, err = ResolveTrack(ctx, q, ref)
	case "artist":
		id, err = ResolveArtist(ctx, q, ref)
	case "album":
		id, err = ResolveAlbum(ctx, q, ref)
	case "playlist":
		id, err = ResolvePlaylist(ctx, q, ref)
	default:
		return Subject{}, fmt.Errorf("unknown subject type %q (types: %s)", typ, strings.Join(SubjectTypes, ", "))
	}
	if err != nil {
		return Subject{}, err
	}
	s := Subject{Type: typ, ID: id}
	s.Name, err = subjectName(ctx, q, typ, id)
	return s, err
}

func subjectName(ctx context.Context, q Querier, typ, id string) (string, error) {
	var query string
	switch typ {
	case "track":
		query = `SELECT coalesce(` + TrackArtistsSQL("t.id") + ` || ' - ', '') || t.name FROM tracks t WHERE t.id = ?`
	case "artist":
		query = `SELECT name FROM artists WHERE id = ?`
	case "album":
		query = `SELECT coalesce((SELECT group_concat(a.name, ', ' ORDER BY x.position) FROM album_artists x JOIN artists a ON a.id = x.artist_id WHERE x.album_id = al.id) || ' - ', '') || al.name
			FROM albums al WHERE al.id = ?`
	case "playlist":
		query = `SELECT name FROM playlists WHERE id = ?`
	}
	var name sql.NullString
	err := q.QueryRowContext(ctx, query, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name.String, err
}

// ResolveAlbum accepts an ID, URI, URL, a title, or "artist - title".
func ResolveAlbum(ctx context.Context, q Querier, ref string) (string, error) {
	return resolve(ctx, q, "album", "albums", ref, func(exact bool) (*sql.Rows, error) {
		title, artist := ref, ""
		if a, t, ok := strings.Cut(ref, " - "); ok {
			artist, title = strings.TrimSpace(a), strings.TrimSpace(t)
		}
		cmp, tv, av := `fold(al.name) = fold(?)`, title, artist
		acmp := `fold(a.name) = fold(?)`
		if !exact {
			cmp, tv, av = `fold(al.name) LIKE fold(?) ESCAPE '\'`, likePattern(title), likePattern(artist)
			acmp = `fold(a.name) LIKE fold(?) ESCAPE '\'`
		}
		where, args := cmp, []any{tv}
		if artist != "" {
			where += ` AND EXISTS (SELECT 1 FROM album_artists x JOIN artists a ON a.id = x.artist_id WHERE x.album_id = al.id AND ` + acmp + `)`
			args = append(args, av)
		}
		args = append(args, maxCandidates)
		return q.QueryContext(ctx, `SELECT al.id, al.name || coalesce(' (' || substr(al.release_date, 1, 4) || ')', '') FROM albums al
			LEFT JOIN saved_albums s ON s.album_id = al.id
			WHERE `+where+` ORDER BY s.added_at IS NULL, al.name LIMIT ?`, args...)
	})
}

// TagChange is what a tag add or remove did to one subject.
type TagChange struct {
	Subject Subject `json:"subject"`
	// Changed tags got a new judgment; Unchanged were already in the
	// requested state; Replaced are energy tags removed because a new
	// energy tag was added.
	Changed   []string `json:"changed"`
	Unchanged []string `json:"unchanged"`
	Replaced  []string `json:"replaced,omitempty"`
}

// ApplyTags records op ("add" or "remove") of tags on each subject in one
// transaction. Adding an energy tag removes the subject's other energy tag,
// since a subject sits at one point on the scale.
func ApplyTags(ctx context.Context, db *DB, subjects []Subject, tags []ResolvedTag, op, reason string) ([]TagChange, error) {
	if op != "add" && op != "remove" {
		return nil, fmt.Errorf("unknown op %q", op)
	}
	var energy []string
	for _, t := range tags {
		if t.Kind == "energy" {
			energy = append(energy, t.Name)
		}
	}
	if op == "add" && len(energy) > 1 {
		return nil, &VocabError{Msg: fmt.Sprintf("a subject has one energy level; got %s", strings.Join(energy, " and "))}
	}
	var out []TagChange
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		now := Now()
		insert := func(s Subject, op, tag, reason string) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO judgments (subject_type, subject_id, op, tag, reason, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
				s.Type, s.ID, op, tag, nullString(reason), now)
			return err
		}
		for _, s := range subjects {
			current, err := currentTagKinds(ctx, tx, s)
			if err != nil {
				return err
			}
			ch := TagChange{Subject: s, Changed: []string{}, Unchanged: []string{}}
			for _, t := range tags {
				_, has := current[t.Name]
				if has == (op == "add") {
					ch.Unchanged = append(ch.Unchanged, t.Name)
					continue
				}
				if op == "add" && t.Kind == "energy" {
					for name, kind := range current {
						if kind == "energy" {
							if err := insert(s, "remove", name, "replaced by "+t.Name+": "+reason); err != nil {
								return err
							}
							ch.Replaced = append(ch.Replaced, name)
						}
					}
				}
				if err := insert(s, op, t.Name, reason); err != nil {
					return err
				}
				ch.Changed = append(ch.Changed, t.Name)
			}
			out = append(out, ch)
		}
		return nil
	})
	return out, err
}

func currentTagKinds(ctx context.Context, q Querier, s Subject) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT tag, kind FROM current_tags WHERE subject_type = ? AND subject_id = ?`, s.Type, s.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tag, kind string
		if err := rows.Scan(&tag, &kind); err != nil {
			return nil, err
		}
		out[tag] = kind
	}
	return out, rows.Err()
}

// AddNote records a free-text note about a subject.
func AddNote(ctx context.Context, db *DB, s Subject, text string) (int64, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, &VocabError{Msg: "the note is empty"}
	}
	res, err := db.ExecContext(ctx, `INSERT INTO judgments (subject_type, subject_id, op, note, created_at) VALUES (?, ?, 'note', ?, ?)`,
		s.Type, s.ID, text, Now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

type CurrentTag struct {
	Tag      string `json:"tag"`
	Kind     string `json:"kind"`
	TaggedAt string `json:"tagged_at"`
	Reason   string `json:"reason,omitempty"`
}

type Note struct {
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// SubjectJudgments returns a subject's current tags (by kind, then name)
// and notes (newest first).
func SubjectJudgments(ctx context.Context, q Querier, typ, id string) ([]CurrentTag, []Note, error) {
	rows, err := q.QueryContext(ctx, `SELECT tag, kind, tagged_at, coalesce(reason, '') FROM current_tags
		WHERE subject_type = ? AND subject_id = ?
		ORDER BY CASE kind WHEN 'mood' THEN 0 WHEN 'energy' THEN 1 WHEN 'context' THEN 2 ELSE 3 END, tag`, typ, id)
	if err != nil {
		return nil, nil, err
	}
	tags := []CurrentTag{}
	for rows.Next() {
		var t CurrentTag
		if err := rows.Scan(&t.Tag, &t.Kind, &t.TaggedAt, &t.Reason); err != nil {
			rows.Close()
			return nil, nil, err
		}
		tags = append(tags, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT note, created_at FROM judgments WHERE subject_type = ? AND subject_id = ? AND op = 'note' ORDER BY id DESC`, typ, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	notes := []Note{}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.Text, &n.CreatedAt); err != nil {
			return nil, nil, err
		}
		notes = append(notes, n)
	}
	return tags, notes, rows.Err()
}

type TaggedSubject struct {
	Subject
	Tags []string `json:"tags"`
}

// TaggedWith lists subjects that currently carry every one of tags,
// optionally of one type, newest tagging first.
func TaggedWith(ctx context.Context, q Querier, tags []string, typ string, limit int, hint string) (List[TaggedSubject], error) {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(tags)), ",")
	base := `FROM current_tags WHERE tag IN (` + ph + `) AND (? = '' OR subject_type = ?)
		GROUP BY subject_type, subject_id HAVING count(*) = ?`
	var countArgs []any
	for _, t := range tags {
		countArgs = append(countArgs, t)
	}
	countArgs = append(countArgs, typ, typ, len(tags))
	var total int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 `+base+`)`, countArgs...).Scan(&total); err != nil {
		return List[TaggedSubject]{}, err
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, `SELECT subject_type, subject_id, max(judgment_id) AS last `+base+` ORDER BY last DESC LIMIT ?`,
		append(countArgs, limit)...)
	if err != nil {
		return List[TaggedSubject]{}, err
	}
	var items []TaggedSubject
	for rows.Next() {
		var s TaggedSubject
		var last int64
		if err := rows.Scan(&s.Type, &s.ID, &last); err != nil {
			rows.Close()
			return List[TaggedSubject]{}, err
		}
		items = append(items, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return List[TaggedSubject]{}, err
	}
	for i := range items {
		s := &items[i]
		if s.Name, err = subjectName(ctx, q, s.Type, s.ID); err != nil {
			return List[TaggedSubject]{}, err
		}
		current, _, err := SubjectJudgments(ctx, q, s.Type, s.ID)
		if err != nil {
			return List[TaggedSubject]{}, err
		}
		s.Tags = []string{}
		for _, t := range current {
			s.Tags = append(s.Tags, t.Tag)
		}
	}
	return NewList(items, total, hint), nil
}

// Judgment is one row of the judgment history.
type Judgment struct {
	ID        int64   `json:"id" yaml:"id"`
	CreatedAt string  `json:"created_at" yaml:"created_at"`
	Subject   Subject `json:"subject" yaml:"subject"`
	Op        string  `json:"op" yaml:"op"`
	Tag       string  `json:"tag,omitempty" yaml:"tag,omitempty"`
	Note      string  `json:"note,omitempty" yaml:"note,omitempty"`
	Reason    string  `json:"reason,omitempty" yaml:"reason,omitempty"`
}

type ExportVocab struct {
	Name        string   `json:"name" yaml:"name"`
	Kind        string   `json:"kind" yaml:"kind"`
	Rank        *int     `json:"rank,omitempty" yaml:"rank,omitempty"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Aliases     []string `json:"aliases,omitempty" yaml:"aliases,omitempty"`
}

// Export is the vocabulary and full judgment history.
type Export struct {
	ExportedAt string        `json:"exported_at" yaml:"exported_at"`
	Vocab      []ExportVocab `json:"vocab" yaml:"vocab"`
	Judgments  []Judgment    `json:"judgments" yaml:"judgments"`
}

func BuildExport(ctx context.Context, q Querier) (*Export, error) {
	vocab, err := ListVocab(ctx, q, "")
	if err != nil {
		return nil, err
	}
	out := &Export{ExportedAt: Now(), Vocab: []ExportVocab{}, Judgments: []Judgment{}}
	for _, v := range vocab {
		out.Vocab = append(out.Vocab, ExportVocab{Name: v.Name, Kind: v.Kind, Rank: v.Rank, Description: v.Description, Aliases: v.Aliases})
	}
	rows, err := q.QueryContext(ctx, `SELECT id, created_at, subject_type, subject_id, op, coalesce(tag, ''), coalesce(note, ''), coalesce(reason, '')
		FROM judgments ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var j Judgment
		if err := rows.Scan(&j.ID, &j.CreatedAt, &j.Subject.Type, &j.Subject.ID, &j.Op, &j.Tag, &j.Note, &j.Reason); err != nil {
			return nil, err
		}
		out.Judgments = append(out.Judgments, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out.Judgments {
		s := &out.Judgments[i].Subject
		key := s.Type + ":" + s.ID
		name, ok := names[key]
		if !ok {
			if name, err = subjectName(ctx, q, s.Type, s.ID); err != nil {
				return nil, err
			}
			names[key] = name
		}
		s.Name = name
	}
	return out, nil
}

// shellWord quotes a tag for a suggested command when it has spaces or
// shell metacharacters.
func shellWord(s string) string {
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
