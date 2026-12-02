package cli

import (
	"fmt"
	"io"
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
			writeProfile(a.stdout, p)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 10, "entries per section (0 for all)")
	return cmd
}

func writeProfile(w io.Writer, p *store.Profile) {
	fmt.Fprintf(w, "# Taste profile\n\n")
	fmt.Fprintf(w, "Generated %s; last sync %s.\n\n", localTime(p.GeneratedAt), orDash(localTime(p.LastSync)))
	fmt.Fprintf(w, "- %d liked songs, %d saved albums, %d followed artists\n", p.SavedTracks, p.SavedAlbums, p.Followed)
	fmt.Fprintf(w, "- %d playlists you own (%d managed by spindle)\n", p.Playlists, p.Managed)
	if p.Plays > 0 {
		fmt.Fprintf(w, "- %d plays recorded since %s, %d in the last 7 days\n", p.Plays, localDate(p.FirstPlay), p.Plays7d)
	}
	for _, r := range store.TopRanges {
		section(w, "Top artists, "+rangeLabels[r], p.TopArtists[r], func(it store.ProfileItem) string {
			return withDetail(fmt.Sprintf("%d. %s", it.Rank, it.Name), it.Detail)
		})
	}
	for _, r := range store.TopRanges {
		if s := p.TopTracks[r]; s.Total > 0 {
			section(w, "Top tracks, "+rangeLabels[r], s, func(it store.ProfileItem) string {
				return fmt.Sprintf("%d. %s - %s", it.Rank, it.Detail, it.Name)
			})
			break
		}
	}
	section(w, "On repeat (plays, last 30 days)", p.OnRepeat, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s - %s (%d)", it.Detail, it.Name, *it.Count)
	})
	section(w, "Most-liked artists (liked songs)", p.MostLiked, func(it store.ProfileItem) string {
		return withDetail(fmt.Sprintf("- %s (%d)", it.Name, *it.Count), it.Detail)
	})
	if c := p.TagCoverage; c.Subjects > 0 {
		fmt.Fprintf(w, "\nTag coverage: %d of %d liked songs tagged (mood %d, energy %d, context %d, genre %d); %d subjects tagged in all\n",
			c.Tagged, c.LikedSongs, c.Mood, c.Energy, c.Context, c.Genre, c.Subjects)
	}
	section(w, "Your tags (spindle tag)", p.Judged, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s, %s", it.Name, it.Detail)
	})
	section(w, "Your notes (newest first)", p.Notes, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s: %s (%s)", it.Detail, it.Name, localDate(it.NotedAt))
	})
	section(w, "Last.fm tags (liked songs, weighted)", p.Tags, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s (%.1f)", it.Name, it.Score)
	})
	section(w, "Spotify genres (liked songs)", p.Genres, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s (%d)", it.Name, *it.Count)
	})
	section(w, "Decades (liked songs)", p.Decades, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s: %d", it.Name, *it.Count)
	})
	section(w, "Highest affinity tracks", p.Affinity, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s - %s (%.2f)", it.Detail, it.Name, it.Score)
	})
	section(w, "Recently liked", p.RecentSaves, func(it store.ProfileItem) string {
		return fmt.Sprintf("- %s - %s (%s)", it.Detail, it.Name, localDate(it.SavedAt))
	})
	section(w, "Playlists by size", p.PlaylistSizes, func(it store.ProfileItem) string {
		return withDetail(fmt.Sprintf("- %s (%d items)", it.Name, *it.Count), it.Detail)
	})
	if len(p.Gaps) > 0 {
		fmt.Fprintf(w, "\n## Missing data\n\n")
		for _, g := range p.Gaps {
			fmt.Fprintf(w, "- %s\n", g)
		}
	}
	fmt.Fprintf(w, "\nAffinity weights: spindle schema track_affinity. Explore: spindle top, spindle find, spindle show, spindle sql. More per section: --limit N.\n")
}

func withDetail(s, detail string) string {
	if detail == "" {
		return s
	}
	return s + ": " + detail
}

// section prints a markdown section, noting when it was cut.
func section(w io.Writer, title string, s store.Section, line func(store.ProfileItem) string) {
	if len(s.Items) == 0 {
		return
	}
	if s.Total > len(s.Items) {
		title += fmt.Sprintf(" (%d of %d)", len(s.Items), s.Total)
	}
	fmt.Fprintf(w, "\n## %s\n\n", title)
	for _, it := range s.Items {
		fmt.Fprintln(w, oneLine(line(it)))
	}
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
detail is their top three Last.fm tags, or Spotify genres when they have none.`,
	}
	cmd.PersistentFlags().StringVar(&rng, "range", "medium", "time range: short, medium or long")
	cmd.PersistentFlags().IntVar(&limit, "limit", defaultLimit, "maximum rows to show (0 for all)")
	const hint = "Pass --limit N (0 for all)."
	neverCaptured := func(kind, r string) error {
		return &cliError{err: fmt.Errorf("no top %ss captured yet for %s", kind, r), fix: "spindle sync --only top --full", code: exitNotFound}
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
				header := fmt.Sprintf("Top %ss, %s (captured %s", kind, rangeLabels[r], localTime(top.CapturedAt))
				if top.PrevCapturedAt != "" {
					header += "; MOVE vs " + localTime(top.PrevCapturedAt)
				}
				fmt.Fprintln(a.stdout, header+")")
				a.printRows([]string{"#", "MOVE", strings.ToUpper(kind) + "_ID", "NAME", detail}, rows, top.Total, hint)
				return nil
			},
		})
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "tags",
		Short: "Tags (Last.fm) and genres (Spotify) of your top artists, weighted by rank",
		Long: `Scores each tag over your top artists: an artist at rank r adds
(51 - r) / 50 times the tag's weight, which is the Last.fm tag count / 100
(0-1) or 1 for a Spotify genre (the larger when both name the tag). Scores
compare tags within one range; they have no fixed maximum. sources says
where a tag came from.`,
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
				tags.Note = "your top artists have no Last.fm tags or Spotify genres stored: run spindle sync --only tags (needs lastfm_api_key); Spotify may return no genres in development mode"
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
	var limit int
	cmd := &cobra.Command{
		Use:   "find <words...>",
		Short: "Search the local library for tracks, artists, albums and playlists",
		Long: `Finds items whose name (or artist, album or playlist description) contains
every word, ignoring case and accents. Only what sync stored is searched: your
liked songs, saved albums, followed artists, own playlists, plays and top
items. Tracks are ranked by affinity.`,
		Example: `  spindle find khruangbin
  spindle find "texas sun" --type track
  spindle find chill --type playlist`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			for i, t := range types {
				t = strings.ToLower(t)
				if !slices.Contains(store.FindTypes, t) {
					t = strings.TrimSuffix(t, "s")
				}
				if !slices.Contains(store.FindTypes, t) {
					return usageError(cmd, fmt.Errorf("unknown type %q (types: %s)", types[i], strings.Join(store.FindTypes, ", ")))
				}
				types[i] = t
			}
			if len(types) == 0 {
				types = store.FindTypes
			}
			var words []string
			for _, arg := range args {
				words = append(words, strings.Fields(arg)...)
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			const hint = "Add words or --type to narrow the search, or pass --limit N (0 for all)."
			res, err := store.Find(cmd.Context(), db, words, types, limit, hint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			rows := make([][]string, len(res.Items))
			for i, r := range res.Items {
				rows[i] = []string{r.Type, r.ID, r.Name, r.Detail}
			}
			a.printRows([]string{"TYPE", "ID", "NAME", "DETAIL"}, rows, res.Total, hint)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&types, "type", nil, "only these types ("+strings.Join(store.FindTypes, ",")+")")
	addLimitFlag(cmd, &limit)
	return cmd
}
