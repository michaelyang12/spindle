package store

import (
	"context"
	"regexp"
	"strings"
)

// LocalTrackByName finds a library track by artist and title, comparing
// TitleKey, so "Texas Sun - Remastered 2020" matches "Texas Sun" but
// "Kerala (Live)", "Love Story (Taylor's Version)" or "Echoes - Part 2" do
// not match the plain title. An exactly equal title wins, then saved tracks.
func LocalTrackByName(ctx context.Context, q Querier, artist, title string) (string, bool, error) {
	want := TitleKey(title)
	if want == "" {
		return "", false, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT t.id, t.name, t.name_key = ?2 AS same,
			EXISTS (SELECT 1 FROM saved_tracks s WHERE s.track_id = t.id) AS saved
		FROM tracks t
		JOIN track_artists ta ON ta.track_id = t.id JOIN artists a ON a.id = ta.artist_id
		WHERE a.name_key = ?1
		ORDER BY same DESC, saved DESC, t.id`, Fold(artist), Fold(title))
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		var same, saved bool
		if err := rows.Scan(&id, &name, &same, &saved); err != nil {
			return "", false, err
		}
		if TitleKey(name) == want {
			return id, true, rows.Err()
		}
	}
	return "", false, rows.Err()
}

var (
	bracketPart = regexp.MustCompile(`\s*[(\[]([^)\]]*)[)\]]`)
	nonWord     = regexp.MustCompile(`[^\p{L}\p{N}']+`)
	ordinal     = regexp.MustCompile(`^\d+(st|nd|rd|th|s)?$`)
	versionRe   = regexp.MustCompile(`\b(live|remix|mix|edit|karaoke|instrumental|acoustic|cover|demo|sped up|slowed)\b`)
	// noiseWords mark a title segment that names an edition of the same
	// recording, not a different one.
	noiseWords = map[string]bool{
		"remaster": true, "remastered": true, "remasters": true, "remastering": true, "deluxe": true, "edition": true,
		"expanded": true, "anniversary": true, "bonus": true, "track": true, "version": true, "single": true, "album": true,
		"mono": true, "stereo": true, "original": true, "digital": true, "reissue": true, "special": true, "year": true,
		"from": true, "the": true, "and": true, "&": true,
	}
	featWords = map[string]bool{"feat": true, "ft": true, "featuring": true, "with": true}
)

// isNoise reports whether a title segment (a bracketed part or a " - "
// suffix) only names an edition (remaster, year, mono, single version) or
// featured artists.
func isNoise(seg string) bool {
	words := strings.Fields(nonWord.ReplaceAllString(strings.ToLower(seg), " "))
	if len(words) == 0 {
		return true
	}
	if featWords[words[0]] {
		return true
	}
	for _, w := range words {
		if !noiseWords[w] && !ordinal.MatchString(w) {
			return false
		}
	}
	return true
}

// CleanTitle drops edition and featuring segments ("- Remastered 2011",
// "(feat. X)", "[Mono]") from a title, keeping its case and anything that
// may be a different recording ("- Live", "(Taylor's Version)", "- Part 2").
func CleanTitle(s string) string {
	s = bracketPart.ReplaceAllStringFunc(s, func(m string) string {
		if isNoise(bracketPart.FindStringSubmatch(m)[1]) {
			return ""
		}
		return m
	})
	parts := strings.Split(s, " - ")
	out := parts[:1]
	for _, p := range parts[1:] {
		if !isNoise(p) {
			out = append(out, p)
		}
	}
	return strings.TrimSpace(strings.Join(out, " - "))
}

// TitleKey is a title's identity for matching recordings: CleanTitle,
// folded, "&" as "and", punctuation as spaces.
func TitleKey(s string) string {
	return normWords(CleanTitle(Fold(s)))
}

// CoreTitle is a title without any bracketed part or " - " suffix, for
// recognising other versions of a song.
func CoreTitle(s string) string {
	s = Fold(s)
	if i := strings.Index(s, " - "); i > 0 {
		s = s[:i]
	}
	return normWords(bracketPart.ReplaceAllString(s, " "))
}

func normWords(s string) string {
	s = strings.ReplaceAll(s, "&", " and ")
	return strings.Join(strings.Fields(nonWord.ReplaceAllString(strings.ReplaceAll(s, "'", ""), " ")), " ")
}

// StripVersions removes version words from a CoreTitle result.
func StripVersions(norm string) string {
	return strings.Join(strings.Fields(versionRe.ReplaceAllString(norm, " ")), " ")
}
