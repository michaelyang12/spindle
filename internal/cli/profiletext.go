package cli

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// writeProfile renders the profile document as markdown; on a terminal
// the markup is dimmed and the headings coloured.
func writeProfile(w io.Writer, s style, p *store.Profile, asOf time.Time) {
	fmt.Fprintf(w, "%s%s\n\n", s.dim("# "), s.wrap("1;35", "Taste profile"))
	fmt.Fprintln(w, s.dim(fmt.Sprintf("As of %s. Freshness of each kind of data: spindle sync status.", asOf.Local().Format("2006-01-02 15:04"))))
	fmt.Fprintln(w)
	bullet := func(format string, args ...any) { fmt.Fprintln(w, listItem(s, fmt.Sprintf(format, args...))) }
	lib, plays := p.Library, p.Plays
	bullet("- %d liked songs, %d saved albums, %d followed artists", lib.SavedTrackCount, lib.SavedAlbumCount, lib.FollowedArtistCount)
	bullet("- %d playlists you own (%d managed by spindle)", lib.PlaylistCount, lib.ManagedPlaylistCount)
	if plays.PlayCount > 0 && plays.FirstPlayedAt != nil {
		bullet("- %d plays recorded since %s, %d in the last %d days", plays.PlayCount, localDate(*plays.FirstPlayedAt),
			plays.RecentPlayCount, plays.RecentWindowDays)
	}
	for _, r := range store.TopRanges {
		profileSection(w, s, "Top artists, "+rangeLabels[r], p.TopArtists[r], func(it store.TopArtist) string {
			return withDetail(fmt.Sprintf("%d. %s", it.Rank, it.Artist.Name), strings.Join(it.Genres, ", "))
		})
	}
	for _, r := range store.TopRanges {
		if l := p.TopTracks[r]; l.Total > 0 {
			profileSection(w, s, "Top tracks, "+rangeLabels[r], l, func(it store.TopTrack) string {
				return fmt.Sprintf("%d. %s", it.Rank, trackLabel(it.Track))
			})
			break
		}
	}
	profileSection(w, s, fmt.Sprintf("On repeat (plays, last %d days)", store.OnRepeatDays), p.OnRepeat, func(it store.PlayedTrack) string {
		return fmt.Sprintf("- %s (%d)", trackLabel(it.Track), it.PlayCount)
	})
	profileSection(w, s, "Most-liked artists (liked songs)", p.MostLikedArtists, func(it store.LikedArtist) string {
		return withDetail(fmt.Sprintf("- %s (%d)", it.Artist.Name, it.SavedTrackCount), strings.Join(it.Genres, ", "))
	})
	if c := p.TagCoverage; c.TaggedSubjectCount > 0 {
		k := c.TaggedLikedSongCountByKind
		fmt.Fprintf(w, "\n%s %d of %d liked songs tagged (mood %d, energy %d, context %d, genre %d); %d subjects tagged in all\n",
			s.bold("Tag coverage:"), c.TaggedLikedSongCount, c.LikedSongCount, k.Mood, k.Energy, k.Context, k.Genre, c.TaggedSubjectCount)
	}
	profileSection(w, s, "Your tags (spindle tag)", p.Tags, func(it store.TagUse) string {
		return fmt.Sprintf("- %s, %s: %s", it.Tag, it.Kind, typeCounts(it.SubjectCountByType))
	})
	profileSection(w, s, "Your notes (newest first)", p.Notes, func(it store.SubjectNote) string {
		return fmt.Sprintf("- %s: %s (%s)", subjectLabel(it.Subject), it.Text, localDate(it.CreatedAt))
	})
	profileSection(w, s, "Genres (liked songs; your genre tags and Spotify genres)", p.Genres, func(it store.GenreCount) string {
		return fmt.Sprintf("- %s (%d)", it.Genre, it.LikedSongCount)
	})
	profileSection(w, s, "Decades (liked songs)", p.Decades, func(it store.DecadeCount) string {
		return fmt.Sprintf("- %ds: %d", it.Decade, it.LikedSongCount)
	})
	profileSection(w, s, "Highest affinity tracks", p.TopAffinity, func(it store.AffinityTrack) string {
		return fmt.Sprintf("- %s (%.2f)", trackLabel(it.Track), it.Affinity.Score)
	})
	profileSection(w, s, "Recently liked", p.RecentSaves, func(it store.SavedTrack) string {
		return fmt.Sprintf("- %s (%s)", trackLabel(it.Track), localDate(it.SavedAt))
	})
	profileSection(w, s, "Playlists by size", p.PlaylistsBySize, func(it contract.PlaylistRef) string {
		managed := ""
		if it.Managed {
			managed = "managed"
		}
		return withDetail(fmt.Sprintf("- %s (%d items)", it.Name, it.TrackCount), managed)
	})
	if len(p.PlayGaps.Items) > 0 {
		profileSection(w, s, fmt.Sprintf("Plays maybe missed (last %d days)", store.PlayGapDays), p.PlayGaps, func(g store.PlayGap) string {
			return fmt.Sprintf("- between %s and %s", localTime(g.After), localTime(g.Before))
		})
	}
	profileSection(w, s, "Missing data", p.Gaps, func(g store.Gap) string {
		fixes := make([]string, 0, len(g.Actions))
		for _, act := range g.Actions {
			fixes = append(fixes, actionText(act))
		}
		return withDetail("- "+g.Message, strings.Join(fixes, "; "))
	})
	fmt.Fprintln(w)
	fmt.Fprintln(w, s.dim("Affinity weights: spindle schema track_affinity. Explore: spindle top, spindle find, spindle show, spindle sql. More per section: --limit N, --offset N."))
}

func withDetail(s, detail string) string {
	if detail == "" {
		return s
	}
	return s + ": " + detail
}

// profileSection prints a markdown section, noting when it was cut.
func profileSection[T any](w io.Writer, s style, title string, l contract.List[T], line func(T) string) {
	if len(l.Items) == 0 {
		return
	}
	cut := ""
	if l.Total > len(l.Items) {
		cut = fmt.Sprintf(" (%d of %d)", len(l.Items), l.Total)
	}
	fmt.Fprintf(w, "\n%s%s%s\n\n", s.dim("## "), s.heading(title), s.dim(cut))
	for _, it := range l.Items {
		fmt.Fprintln(w, listItem(s, oneLine(line(it))))
	}
}

var listMarker = regexp.MustCompile(`^(- |\d+\. )`)

// listItem dims a markdown list item's marker.
func listItem(s style, line string) string {
	m := listMarker.FindString(line)
	return s.dim(m) + line[len(m):]
}

// trackLabel is "Artist, Artist - Title" for a person.
func trackLabel(t contract.TrackRef) string {
	names := make([]string, len(t.Artists))
	for i, a := range t.Artists {
		names[i] = a.Name
	}
	if len(names) == 0 {
		return t.Name
	}
	return strings.Join(names, ", ") + " - " + t.Name
}

// subjectLabel is a closed subject reference as "type name", falling back
// to the ID for a subject no longer in the library.
func subjectLabel(ref any) string {
	typ, id, name := "", "", ""
	switch r := ref.(type) {
	case contract.TrackRef:
		typ, id, name = r.Type, r.ID, r.Name
		if name != "" {
			name = trackLabel(r)
		}
	case contract.ArtistRef:
		typ, id, name = r.Type, r.ID, r.Name
	case contract.AlbumRef:
		typ, id, name = r.Type, r.ID, r.Name
	case contract.PlaylistRef:
		typ, id, name = r.Type, r.ID, r.Name
	}
	if name == "" {
		name = id
	}
	return typ + " " + name
}

// typeCounts renders per-type subject counts such as "3 tracks, 1 artist".
func typeCounts(c store.SubjectTypeCounts) string {
	var parts []string
	for _, x := range []struct {
		n    int
		name string
	}{{c.Track, "track"}, {c.Artist, "artist"}, {c.Album, "album"}, {c.Playlist, "playlist"}} {
		switch {
		case x.n == 1:
			parts = append(parts, "1 "+x.name)
		case x.n > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", x.n, x.name))
		}
	}
	return strings.Join(parts, ", ")
}
