package cli

import (
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

var rangeNames = map[string]string{
	"short": "short_term", "medium": "medium_term", "long": "long_term",
	"short_term": "short_term", "medium_term": "medium_term", "long_term": "long_term",
}

var rangeLabels = map[string]string{
	"short_term": "last ~4 weeks", "medium_term": "last ~6 months", "long_term": "last ~year",
}

func parseRange(cmd *cobra.Command, s string) (string, error) {
	if r, ok := rangeNames[strings.ToLower(s)]; ok {
		return r, nil
	}
	return "", usageError(cmd, fmt.Errorf("unknown range %q (short, medium or long)", s))
}

func (a *app) profileCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Print a markdown taste profile: top artists and tracks, genres, eras, habits",
		Long: `Prints a markdown summary of your library and listening: the starting point
for reasoning about your taste. Each section shows up to --limit entries; dig
deeper with spindle top, spindle find, spindle show and spindle sql.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			p, err := store.BuildProfile(cmd.Context(), db, limit)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(p)
			}
			writeProfile(a.stdout, a.color, p)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 10, "entries per section (0 for all)")
	return cmd
}

// writeProfile prints the profile as markdown; on a terminal the markup is
// dimmed and the headings coloured.
func writeProfile(w io.Writer, s style, p *store.Profile) {
	fmt.Fprintf(w, "%s%s\n\n", s.dim("# "), s.wrap("1;35", "Taste profile"))
	fmt.Fprintln(w, s.dim(fmt.Sprintf("Generated %s; last sync %s.", localTime(p.GeneratedAt), orDash(localTime(p.LastSync)))))
	fmt.Fprintln(w)
	bullet := func(format string, args ...any) { fmt.Fprintln(w, listItem(s, fmt.Sprintf(format, args...))) }
	bullet("- %d liked songs, %d saved albums, %d followed artists", p.SavedTracks, p.SavedAlbums, p.Followed)
	bullet("- %d playlists you own (%d managed by spindle)", p.Playlists, p.Managed)
	if p.Plays > 0 {
		bullet("- %d plays recorded since %s, %d in the last 7 days", p.Plays, localDate(p.FirstPlay), p.Plays7d)
	}
	section := func(title string, sec store.Section, line func(store.ProfileItem) string) {
		profileSection(w, s, title, sec, line)
	}
	for _, r := range store.TopRanges {
		section("Top artists, "+rangeLabels[r], p.TopArtists[r], func(it store.ProfileItem) string {
			return withDetail(fmt.Sprintf("%d. %s", it.Rank, it.Name), it.Detail)
		})
	}
	for _, r := range store.TopRanges {
		if sec := p.TopTracks[r]; sec.Total > 0 {
			section("Top tracks, "+rangeLabels[r], sec, func(it store.ProfileItem) string {
				return fmt.Sprintf("%d. %s - %s", it.Rank, it.Detail, it.Name)
			})
			break
		}
	}
	section("On repeat (plays, last 30 days)", p.OnRepeat, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s - %s (%d)", it.Detail, it.Name, *it.Count)
	})
	section("Most-liked artists (liked songs)", p.MostLiked, func(it store.ProfileItem) string {
		return withDetail(fmt.Sprintf("- %s (%d)", it.Name, *it.Count), it.Detail)
	})
	if c := p.TagCoverage; c.Subjects > 0 {
		fmt.Fprintf(w, "\n%s %d of %d liked songs tagged (mood %d, energy %d, context %d, genre %d); %d subjects tagged in all\n",
			s.bold("Tag coverage:"), c.Tagged, c.LikedSongs, c.Mood, c.Energy, c.Context, c.Genre, c.Subjects)
	}
	section("Your tags (spindle tag)", p.Judged, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s, %s", it.Name, it.Detail)
	})
	section("Your notes (newest first)", p.Notes, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s: %s (%s)", it.Detail, it.Name, localDate(it.NotedAt))
	})
	section("Genres (liked songs; your genre tags and Spotify genres)", p.Genres, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s (%d)", it.Name, *it.Count)
	})
	section("Decades (liked songs)", p.Decades, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s: %d", it.Name, *it.Count)
	})
	section("Highest affinity tracks", p.Affinity, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s - %s (%.2f)", it.Detail, it.Name, it.Score)
	})
	section("Recently liked", p.RecentSaves, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s - %s (%s)", it.Detail, it.Name, localDate(it.SavedAt))
	})
	section("Playlists by size", p.PlaylistSizes, func(it store.ProfileItem) string {
		return withDetail(fmt.Sprintf("- %s (%d items)", it.Name, *it.Count), it.Detail)
	})
	if len(p.Gaps) > 0 {
		fmt.Fprintf(w, "\n%s%s\n\n", s.dim("## "), s.heading("Missing data"))
		for _, g := range p.Gaps {
			bullet("- %s", g)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, s.dim("Affinity weights: spindle schema track_affinity. Explore: spindle top, spindle find, spindle show, spindle sql. More per section: --limit N."))
}

func withDetail(s, detail string) string {
	if detail == "" {
		return s
	}
	return s + ": " + detail
}

// profileSection prints a markdown section, noting when it was cut.
func profileSection(w io.Writer, s style, title string, sec store.Section, line func(store.ProfileItem) string) {
	if len(sec.Items) == 0 {
		return
	}
	cut := ""
	if sec.Total > len(sec.Items) {
		cut = fmt.Sprintf(" (%d of %d)", len(sec.Items), sec.Total)
	}
	fmt.Fprintf(w, "\n%s%s%s\n\n", s.dim("## "), s.heading(title), s.dim(cut))
	for _, it := range sec.Items {
		fmt.Fprintln(w, listItem(s, oneLine(line(it))))
	}
}

var listMarker = regexp.MustCompile(`^(- |\d+\. )`)

// listItem dims a markdown list item's marker.
func listItem(s style, line string) string {
	m := listMarker.FindString(line)
	return s.dim(m) + line[len(m):]
}

func orDash(s string) string {
	if s == "" {
		return "never"
	}
	return s
}

func (a *app) topCmd() *cobra.Command {
	var rng string
	var limit int
	cmd := &cobra.Command{
		Use:   "top",
		Short: "Show your Spotify top artists, tracks or tags for a time range",
		Long: `Shows the latest capture of Spotify's top items. --range is short (~4 weeks),
medium (~6 months, the default) or long (~1 year). MOVE compares with the
previous capture: +3 means up three places, new means not in it. For artists,
detail is up to three genre tags recorded on them, or Spotify genres when
they have none.`,
	}
	cmd.PersistentFlags().StringVar(&rng, "range", "medium", "time range: short, medium or long")
	cmd.PersistentFlags().IntVar(&limit, "limit", defaultLimit, "maximum rows to show (0 for all)")
	const hint = "Pass --limit N (0 for all)."
	neverCaptured := func(kind, r string) error {
		return &cliError{err: fmt.Errorf("no top %ss captured yet for %s", kind, r), fix: "spindle sync --only top --full", code: contract.NoDataYet,
			details: map[string]any{"kind": "top_" + kind + "s"}}
	}
	for _, kind := range []string{"artist", "track"} {
		cmd.AddCommand(&cobra.Command{
			Use:   kind + "s",
			Short: "Top " + kind + "s",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				r, err := parseRange(cmd, rng)
				if err != nil {
					return err
				}
				db, err := a.existingDB()
				if err != nil {
					return err
				}
				top, err := store.TopItems(cmd.Context(), db, kind, r, limit, hint)
				if err != nil {
					return err
				}
				if top.CapturedAt == "" {
					return neverCaptured(kind, r)
				}
				if top.Total == 0 {
					top.Note = fmt.Sprintf("Spotify returned no top %ss for the %s (checked %s)", kind, rangeLabels[r], localTime(top.CapturedAt))
				}
				if a.jsonOut {
					return a.writeJSON(top)
				}
				if top.Note != "" {
					fmt.Fprintln(a.stdout, top.Note+".")
					return nil
				}
				rows := make([][]string, len(top.Items))
				for i, e := range top.Items {
					rows[i] = []string{strconv.Itoa(e.Rank), move(e), e.ID, e.Name, e.Detail}
				}
				detail := "TAGS"
				if kind == "track" {
					detail = "ARTISTS"
				}
				when := "captured " + localTime(top.CapturedAt)
				if top.PrevCapturedAt != "" {
					when += "; MOVE vs " + localTime(top.PrevCapturedAt)
				}
				fmt.Fprintln(a.stdout, a.color.heading(fmt.Sprintf("Top %ss, %s", kind, rangeLabels[r]))+a.color.dim(" ("+when+")"))
				a.printRows([]string{"#", "MOVE", strings.ToUpper(kind) + "_ID", "NAME", detail}, rows, top.Total, hint)
				return nil
			},
		})
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "tags",
		Short: "Genres of your top artists, weighted by rank",
		Long: `Scores each genre over your top artists: an artist at rank r adds
(51 - r) / 50 for each genre tag recorded on it (spindle tag) and each
Spotify genre, counting a genre once when both name it. Scores compare
genres within one range; they have no fixed maximum. sources says where a
genre came from: yours (your genre tags), spotify, or both. Spotify returns
no genres in development mode, so genres usually come from your tags.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := parseRange(cmd, rng)
			if err != nil {
				return err
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			tags, err := store.TopTags(cmd.Context(), db, r, limit, hint)
			if err != nil {
				return err
			}
			if tags.CapturedAt == "" {
				return neverCaptured("artist", r)
			}
			switch {
			case tags.Artists == 0:
				tags.Note = fmt.Sprintf("Spotify returned no top artists for the %s (checked %s)", rangeLabels[r], localTime(tags.CapturedAt))
			case tags.Total == 0:
				tags.Note = "your top artists have no genre tags or Spotify genres: tag them (spindle vocab ls, then spindle tag apply); Spotify returns no genres in development mode"
			}
			if a.jsonOut {
				return a.writeJSON(tags)
			}
			if tags.Note != "" {
				fmt.Fprintln(a.stdout, strings.ToUpper(tags.Note[:1])+tags.Note[1:]+".")
				return nil
			}
			rows := make([][]string, len(tags.Items))
			for i, t := range tags.Items {
				rows[i] = []string{t.Tag, strconv.FormatFloat(t.Score, 'f', 2, 64), strconv.Itoa(t.Artists), t.Example, strings.Join(t.Sources, ",")}
			}
			a.printRows([]string{"TAG", "SCORE", "ARTISTS", "EXAMPLES", "SOURCES"}, rows, tags.Total, hint)
			return nil
		},
	})
	return cmd
}

func move(e store.TopEntry) string {
	switch {
	case e.New:
		return "new"
	case e.PrevRank == nil:
		return ""
	case *e.PrevRank > e.Rank:
		return fmt.Sprintf("+%d", *e.PrevRank-e.Rank)
	case *e.PrevRank < e.Rank:
		return fmt.Sprintf("-%d", e.Rank-*e.PrevRank)
	}
	return "="
}

func (a *app) findCmd() *cobra.Command {
	var types []string
	var limit, offset int
	cmd := &cobra.Command{
		Use:   "find <words...>",
		Short: "Look up tracks, artists, albums and playlists in the local library",
		Long: `Looks the words up in the library by the rules of
docs/contract/matching.md: a Spotify URI, URL or ID matches that item;
otherwise names compare by match key (case, accents and punctuation
ignored), a track or album query is also read as "artist - title", and an
item whose words all start with the query's words is a prefix match. Only
what sync stored is searched: your liked songs, saved albums, followed
artists, own playlists, plays and top items. Local: it never calls
Spotify.

The result is a match: status is unique when one candidate is the best
match of an accepted kind (id, exact, edition), ambiguous when several tie,
none otherwise; candidates list every match in rank order. find exits 0
whatever the status.`,
		Example: `  spindle find khruangbin
  spindle find "Khruangbin - Texas Sun" --type track
  spindle find chill --type playlist --json`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkPage(cmd, limit, offset); err != nil {
				return err
			}
			var want []string
			for _, t := range types {
				n := strings.ToLower(t)
				if !slices.Contains(store.FindTypes, n) {
					n = strings.TrimSuffix(n, "s")
				}
				if !slices.Contains(store.FindTypes, n) {
					return usageError(cmd, fmt.Errorf("unknown type %q (types: %s)", t, strings.Join(store.FindTypes, ", ")))
				}
				if !slices.Contains(want, n) {
					want = append(want, n)
				}
			}
			if len(want) == 0 {
				want = store.FindTypes
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			m, err := store.Match(cmd.Context(), db, strings.Join(args, " "), store.MatchOptions{Types: want, Limit: limit, Offset: offset})
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("find", m, nil)
			}
			a.printMatch(m)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&types, "type", nil, "only these types ("+strings.Join(store.FindTypes, ",")+")")
	addPageFlags(cmd, &limit, &offset, defaultLimit)
	return cmd
}

// refNames joins names for a table cell with "; ", since names such as
// "Tyler, The Creator" contain commas.
func refNames(refs []store.Ref) string {
	names := make([]string, len(refs))
	for i, r := range refs {
		names[i] = r.Name
	}
	return strings.Join(names, "; ")
}
