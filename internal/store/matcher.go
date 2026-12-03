package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/match"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// The match engine (docs/contract/matching.md): every lookup by name, ID,
// URI or URL goes through it.

// MatchOptions shape one lookup.
type MatchOptions struct {
	// Types are the subject types searched: one for a lookup, any of
	// track, artist, album, playlist for find.
	Types []string
	// Limit and Offset page the candidate list (Limit 0: all). Status and
	// top are decided over every candidate.
	Limit, Offset int
	// TieBreak "managed" lets the single managed playlist among
	// candidates tied at the best rank win.
	TieBreak string
	// Interp, for a track or album lookup, is the one artist/title reading
	// of the query (a structured resolve line); nil reads the raw query
	// every way it can be read.
	Interp *contract.Interpretation
}

// KindMismatchError is a URI or URL of another type than the lookup takes.
type KindMismatchError struct {
	Expected, Got, Query string
}

func (e *KindMismatchError) Error() string {
	return fmt.Sprintf("%s is %s, not %s", e.Query, article(e.Got), article(e.Expected))
}

// article puts "a" or "an" before a type name.
func article(kind string) string {
	if kind != "" && strings.ContainsRune("aeiou", rune(kind[0])) {
		return "an " + kind
	}
	return "a " + kind
}

// Scored is a candidate before ranking: how it matched, and the signals the
// total order uses.
type Scored struct {
	Kind, ID   string
	NameKey    string
	Result     match.Result
	Source     string // library, plan, vocab, spotify
	Pref       bool   // saved (tracks, albums), followed (artists), managed (playlists)
	Managed    bool
	Affinity   *float64
	SourceRank *int
	// RetrievedAt is when a Spotify search returned it.
	RetrievedAt *string
	// Entity is set for candidates not stored locally; library candidates
	// are loaded for the page only.
	Entity any
}

var sourceOrder = map[string]int{"library": 0, "plan": 1, "vocab": 2, "spotify": 3}

// compareScored is the total order of candidate lists.
func compareScored(a, b Scored) int {
	if c := cmp.Compare(match.Rank(a.Result.Type), match.Rank(b.Result.Type)); c != 0 {
		return c
	}
	if c := cmp.Compare(b.Result.Score, a.Result.Score); c != 0 {
		return c
	}
	if c := cmp.Compare(sourceOrder[a.Source], sourceOrder[b.Source]); c != 0 {
		return c
	}
	if a.Pref != b.Pref {
		if a.Pref {
			return -1
		}
		return 1
	}
	switch {
	case a.Affinity != nil && b.Affinity == nil:
		return -1
	case a.Affinity == nil && b.Affinity != nil:
		return 1
	case a.Affinity != nil:
		if c := cmp.Compare(*b.Affinity, *a.Affinity); c != 0 {
			return c
		}
	}
	if c := strings.Compare(a.NameKey, b.NameKey); c != 0 {
		return c
	}
	if a.SourceRank != nil && b.SourceRank != nil {
		if c := cmp.Compare(*a.SourceRank, *b.SourceRank); c != 0 {
			return c
		}
	}
	return strings.Compare(a.ID, b.ID)
}

// parseReference reads a Spotify URI or open.spotify.com URL.
func parseReference(ref string) (kind, id string, ok bool) {
	ref = strings.TrimSpace(ref)
	if k, id, isURI := spotify.ParseURI(ref); isURI {
		return k, id, true
	}
	u, err := url.Parse(ref)
	if err != nil || !strings.HasSuffix(u.Host, "spotify.com") {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		switch parts[i] {
		case "track", "artist", "album", "playlist", "episode", "show", "user":
			return parts[i], parts[i+1], true
		}
	}
	return "", "", false
}

// IsReference reports whether raw is a Spotify URI or URL rather than a
// name.
func IsReference(raw string) bool {
	_, _, ok := parseReference(raw)
	return ok
}

var tables = map[string]string{"track": "tracks", "artist": "artists", "album": "albums", "playlist": "playlists"}

// Candidates runs the library pass of a lookup: the parsed query and every
// library candidate, unranked.
func Candidates(ctx context.Context, q Querier, raw string, opts MatchOptions) (contract.Query, []Scored, error) {
	kind := ""
	if len(opts.Types) == 1 {
		kind = opts.Types[0]
	}
	if k, id, ok := parseReference(raw); ok {
		query := NewQuery(kind, raw, true)
		if !slices.Contains(opts.Types, k) {
			return query, nil, &KindMismatchError{Expected: opts.Types[0], Got: k, Query: raw}
		}
		c, ok, err := idCandidate(ctx, q, k, id)
		if err != nil || !ok {
			return query, nil, err
		}
		return query, []Scored{c}, nil
	}
	if base62ID.MatchString(strings.TrimSpace(raw)) {
		var out []Scored
		for _, k := range opts.Types {
			c, ok, err := idCandidate(ctx, q, k, strings.TrimSpace(raw))
			if err != nil {
				return contract.Query{}, nil, err
			}
			if ok {
				out = append(out, c)
			}
		}
		if len(out) > 0 {
			return NewQuery(kind, raw, true), out, nil
		}
	}
	titled := slices.Contains(opts.Types, "track") || slices.Contains(opts.Types, "album")
	parsed := match.ParseName(raw, titled)
	if titled && opts.Interp != nil {
		parsed.Interps = []match.Interpretation{{Artists: opts.Interp.Artists, Title: opts.Interp.Title}}
	}
	query := NewQuery(kind, raw, false)
	if !titled {
		query.Interpretations = nil
	} else {
		query.Interpretations = make([]contract.Interpretation, len(parsed.Interps))
		for i, in := range parsed.Interps {
			query.Interpretations[i] = contract.Interpretation{Artists: in.Artists, Title: in.Title}
		}
	}
	var out []Scored
	if parsed.Key == "" {
		// A name of punctuation only (the band !!!) has an empty key; it
		// matches the same text, ignoring case and accents.
		for _, k := range opts.Types {
			rows, err := entityRows(ctx, q, k, liveOnly(k, `fold(x.name) = fold(?)`), []any{strings.TrimSpace(raw)})
			if err != nil {
				return query, nil, err
			}
			for _, r := range rows {
				out = append(out, Scored{Kind: k, ID: r.id, NameKey: "", Result: match.Result{Type: match.Exact, Score: 1, Fields: []string{"name"}},
					Source: "library", Pref: r.pref, Managed: k == "playlist" && r.pref, Affinity: r.affinity})
			}
		}
		return query, out, nil
	}
	for _, k := range opts.Types {
		rows, err := nameRows(ctx, q, k, parsed)
		if err != nil {
			return query, nil, err
		}
		for _, r := range rows {
			res, ok := match.Classify(parsed, match.Candidate{Kind: k, Name: r.name, Artists: r.artists, Album: r.album})
			if !ok {
				continue
			}
			out = append(out, Scored{Kind: k, ID: r.id, NameKey: match.Key(r.name), Result: res, Source: "library",
				Pref: r.pref, Managed: k == "playlist" && r.pref, Affinity: r.affinity})
		}
	}
	return query, out, nil
}

// idCandidate is the stored entity with that ID, matched by ID.
func idCandidate(ctx context.Context, q Querier, kind, id string) (Scored, bool, error) {
	if tables[kind] == "" {
		return Scored{}, false, nil
	}
	rows, err := entityRows(ctx, q, kind, `x.id = ?`, []any{id})
	if err != nil || len(rows) == 0 {
		return Scored{}, false, err
	}
	r := rows[0]
	return Scored{Kind: kind, ID: id, NameKey: match.Key(r.name), Result: match.Result{Type: match.ID, Score: 1, Fields: []string{"id"}},
		Source: "library", Pref: r.pref, Managed: kind == "playlist" && r.pref, Affinity: r.affinity}, true, nil
}

type entityRow struct {
	id, name, album string
	artists         []string
	pref            bool
	affinity        *float64
}

// unitSep joins credited names in one SQL value.
const unitSep = "\x1f"

// entitySQL selects id, name, credited artists, album name, the preference
// signal and affinity for one subject type, from x.
var entitySQL = map[string]string{
	"track": `SELECT x.id, x.name,
		coalesce((SELECT group_concat(a.name, char(31) ORDER BY ta.position) FROM track_artists ta JOIN artists a ON a.id = ta.artist_id WHERE ta.track_id = x.id), ''),
		coalesce(al.name, ''), EXISTS (SELECT 1 FROM saved_tracks s WHERE s.track_id = x.id),
		(SELECT score FROM track_affinity f WHERE f.track_id = x.id)
		FROM tracks x LEFT JOIN albums al ON al.id = x.album_id WHERE `,
	"album": `SELECT x.id, x.name,
		coalesce((SELECT group_concat(a.name, char(31) ORDER BY aa.position) FROM album_artists aa JOIN artists a ON a.id = aa.artist_id WHERE aa.album_id = x.id), ''),
		'', EXISTS (SELECT 1 FROM saved_albums s WHERE s.album_id = x.id), NULL
		FROM albums x WHERE `,
	"artist": `SELECT x.id, x.name, '', '', EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = x.id), NULL
		FROM artists x WHERE `,
	"playlist": `SELECT x.id, x.name, '', '', x.managed, NULL FROM playlists x WHERE `,
}

// searchSQL is the searchable text of a subject type, as space-separated
// match keys: name, credited artists and (tracks) album.
var searchSQL = map[string]string{
	"track": `(' ' || coalesce(x.match_key, '') || ' ' || coalesce((SELECT group_concat(a.match_key, ' ') FROM track_artists ta JOIN artists a ON a.id = ta.artist_id WHERE ta.track_id = x.id), '')
		|| ' ' || coalesce((SELECT al2.match_key FROM albums al2 WHERE al2.id = x.album_id), ''))`,
	"album":    `(' ' || coalesce(x.match_key, '') || ' ' || coalesce((SELECT group_concat(a.match_key, ' ') FROM album_artists aa JOIN artists a ON a.id = aa.artist_id WHERE aa.album_id = x.id), ''))`,
	"artist":   `(' ' || coalesce(x.match_key, ''))`,
	"playlist": `(' ' || coalesce(x.match_key, ''))`,
}

func entityRows(ctx context.Context, q Querier, kind, where string, args []any) ([]entityRow, error) {
	rows, err := q.QueryContext(ctx, entitySQL[kind]+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entityRow
	for rows.Next() {
		var r entityRow
		var artists string
		var aff sql.NullFloat64
		if err := rows.Scan(&r.id, &r.name, &artists, &r.album, &r.pref, &aff); err != nil {
			return nil, err
		}
		if artists != "" {
			r.artists = strings.Split(artists, unitSep)
		}
		if aff.Valid {
			a := match.Round3(aff.Float64)
			r.affinity = &a
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// nameRows retrieves the rows a name query can match: equal keys (match,
// edition or root key of any interpretation's title, or the artist key),
// or every query token starting a word of the searchable text.
func nameRows(ctx context.Context, q Querier, kind string, p match.Query) ([]entityRow, error) {
	var conds []string
	var args []any
	in := func(col string, keys []string) {
		keys = slices.DeleteFunc(keys, func(k string) bool { return k == "" })
		if len(keys) == 0 {
			return
		}
		conds = append(conds, col+` IN (`+strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")+`)`)
		for _, k := range keys {
			args = append(args, k)
		}
	}
	switch kind {
	case "track", "album":
		var keys, editions, roots []string
		for _, it := range p.Interps {
			keys = append(keys, match.Key(it.Title))
			editions = append(editions, match.EditionKey(it.Title))
			roots = append(roots, match.RootKey(it.Title))
		}
		in("x.match_key", keys)
		in("x.edition_key", editions)
		in("x.root_key", roots)
	case "artist":
		in("x.artist_key", []string{match.ArtistKey(p.Raw)})
	default:
		in("x.match_key", []string{p.Key})
	}
	if len(p.Tokens) > 0 {
		var like []string
		for _, t := range p.Tokens {
			like = append(like, searchSQL[kind]+` LIKE ?`)
			args = append(args, "% "+t+"%")
		}
		conds = append(conds, "("+strings.Join(like, " AND ")+")")
	}
	if len(conds) == 0 {
		return nil, nil
	}
	return entityRows(ctx, q, kind, liveOnly(kind, "("+strings.Join(conds, " OR ")+")"), args)
}

// liveOnly restricts a name search to playlists still in the library; an
// ID also finds a deleted one.
func liveOnly(kind, where string) string {
	if kind == "playlist" {
		return "x.removed_at IS NULL AND " + where
	}
	return where
}

// Finish ranks candidates by the total order, applies the acceptance rule
// over all of them, and pages the list, loading library entities for the
// page.
func Finish(ctx context.Context, q Querier, query contract.Query, cands []Scored, opts MatchOptions) (*contract.MatchResult, error) {
	all := slices.Clone(cands)
	slices.SortStableFunc(all, compareScored)
	m := &contract.MatchResult{Query: query, Status: "none"}
	winner := -1
	if len(all) > 0 {
		best := match.Rank(all[0].Result.Type)
		tied := 0
		for _, c := range all {
			if match.Rank(c.Result.Type) == best {
				tied++
			}
		}
		if match.Accepted(all[0].Result.Type) {
			switch {
			case tied == 1:
				m.Status, winner = "unique", 0
			case opts.TieBreak == "managed":
				var managed []int
				for i, c := range all[:tied] {
					if c.Managed {
						managed = append(managed, i)
					}
				}
				if len(managed) == 1 {
					tb := "managed"
					m.Status, m.TieBreak, winner = "unique", &tb, managed[0]
				} else {
					m.Status = "ambiguous"
				}
			default:
				m.Status = "ambiguous"
			}
		}
	}
	start := min(opts.Offset, len(all))
	end := len(all)
	if opts.Limit > 0 {
		end = min(start+opts.Limit, len(all))
	}
	items := []contract.Candidate{}
	for i := start; i < end; i++ {
		c, err := toCandidate(ctx, q, all[i], i+1)
		if err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	if winner >= 0 {
		top, err := toCandidate(ctx, q, all[winner], winner+1)
		if err != nil {
			return nil, err
		}
		m.Top = &top
	}
	m.Candidates = contract.NewList(items, len(all), opts.Limit, opts.Offset, candidateOrder)
	return m, nil
}

func toCandidate(ctx context.Context, q Querier, s Scored, rank int) (contract.Candidate, error) {
	e := s.Entity
	if e == nil {
		var ok bool
		var err error
		if e, ok, err = Entity(ctx, q, s.Kind, s.ID); err != nil {
			return contract.Candidate{}, err
		} else if !ok {
			return contract.Candidate{}, fmt.Errorf("match: %s %s vanished", s.Kind, s.ID)
		}
	}
	fields := s.Result.Fields
	if fields == nil {
		fields = []string{}
	}
	return contract.Candidate{Rank: rank, Score: s.Result.Score, MatchType: s.Result.Type, MatchedFields: fields,
		Source: s.Source, SourceRank: s.SourceRank, RetrievedAt: s.RetrievedAt, Entity: e}, nil
}

// Match looks raw up in the library.
func Match(ctx context.Context, q Querier, raw string, opts MatchOptions) (*contract.MatchResult, error) {
	query, cands, err := Candidates(ctx, q, raw, opts)
	if err != nil {
		return nil, err
	}
	return Finish(ctx, q, query, cands, opts)
}

// lookupLimit caps the candidates a failed single lookup reports.
const lookupLimit = 10

// Lookup resolves raw to one entity of kind: the unique match, or an
// AmbiguousError or NotFoundError carrying the match result.
func Lookup(ctx context.Context, q Querier, kind, raw string, tieBreak string) (string, *contract.MatchResult, error) {
	m, err := Match(ctx, q, raw, MatchOptions{Types: []string{kind}, Limit: lookupLimit, TieBreak: tieBreak})
	if err != nil {
		return "", nil, err
	}
	switch m.Status {
	case "unique":
		return entityID(m.Top.Entity), m, nil
	case "ambiguous":
		var cands []Candidate
		for _, c := range m.Candidates.Items {
			cands = append(cands, Candidate{ID: entityID(c.Entity), Label: entityLabel(c.Entity)})
		}
		return "", m, &AmbiguousError{Kind: kind, Query: raw, Candidates: cands, Match: m}
	}
	_, _, isRef := parseReference(raw)
	return "", m, &NotFoundError{Kind: kind, Query: raw, ByID: isRef || base62ID.MatchString(strings.TrimSpace(raw)), Match: m}
}

func entityID(e any) string {
	switch x := e.(type) {
	case contract.TrackEntity:
		return x.ID
	case contract.ArtistEntity:
		return x.ID
	case contract.AlbumEntity:
		return x.ID
	case contract.PlaylistRef:
		return x.ID
	}
	return ""
}

func entityLabel(e any) string {
	switch x := e.(type) {
	case contract.TrackEntity:
		names := make([]string, len(x.Artists))
		for i, a := range x.Artists {
			names[i] = a.Name
		}
		return x.Name + " - " + strings.Join(names, ", ")
	case contract.ArtistEntity:
		return x.Name
	case contract.AlbumEntity:
		return x.Name
	case contract.PlaylistRef:
		return x.Name
	}
	return ""
}
