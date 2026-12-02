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
		fmt.Fprintf(w, "- %d plays recorded since %s, %d in the last 7 days\n", p.Plays, localTime(p.FirstPlay)[:10], p.Plays7d)
	}
	for _, r := range store.TopRanges {
		section(w, "Top artists, "+rangeLabels[r], p.TopArtists[r], func(c store.Counted) string {
			return fmt.Sprintf("%d. %s", int(c.Count), c.Name)
		})
	}
	section(w, "Top tracks, "+rangeLabels["short_term"], p.TopTracks, func(c store.Counted) string {
		return fmt.Sprintf("%d. %s - %s", int(c.Count), c.Detail, c.Name)
	})
	section(w, "On repeat (plays, last 30 days)", p.OnRepeat, func(c store.Counted) string {
		return fmt.Sprintf("- %s - %s (%d)", c.Detail, c.Name, int(c.Count))
	})
	section(w, "Most-liked artists (liked songs)", p.MostSaved, func(c store.Counted) string {
		s := fmt.Sprintf("- %s (%d)", c.Name, int(c.Count))
		if c.Detail != "" {
			s += ": " + c.Detail
		}
		return s
	})
	section(w, "Spotify genres (liked songs)", p.Genres, func(c store.Counted) string {
		return fmt.Sprintf("- %s (%d)", c.Name, int(c.Count))
	})
	section(w, "Decades (liked songs)", p.Decades, func(c store.Counted) string {
		return fmt.Sprintf("- %s: %d", c.Name, int(c.Count))
	})
	section(w, "Highest affinity tracks", p.Affinity, func(c store.Counted) string {
		return fmt.Sprintf("- %s - %s (%.2f)", c.Detail, c.Name, c.Count)
	})
	section(w, "Recently liked", p.RecentSaves, func(c store.Counted) string {
		return fmt.Sprintf("- %s - %s", c.Detail, c.Name)
	})
	section(w, "Playlists by size", p.PlaylistSizes, func(c store.Counted) string {
		s := fmt.Sprintf("- %s (%d items)", c.Name, int(c.Count))
		if c.Detail != "" {
			s += ", " + c.Detail
		}
		return s
	})
	if len(p.Gaps) > 0 {
		fmt.Fprintf(w, "\n## Missing data\n\n")
		for _, g := range p.Gaps {
			fmt.Fprintf(w, "- %s\n", g)
		}
	}
	fmt.Fprintf(w, "\nTrack affinity weights: spindle schema track_affinity. Explore: spindle top, spindle find, spindle show, spindle sql.\n")
}

func section(w io.Writer, title string, rows []store.Counted, line func(store.Counted) string) {
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(w, "\n## %s\n\n", title)
	for _, r := range rows {
		fmt.Fprintln(w, oneLine(line(r)))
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
		Short: "Show your Spotify top artists, tracks or genres for a time range",
		Long: `Shows the latest capture of Spotify's top items. --range is short (~4 weeks),
medium (~6 months, the default) or long (~1 year). MOVE compares with the
previous capture: +3 means up three places.`,
	}
	cmd.PersistentFlags().StringVar(&rng, "range", "medium", "time range: short, medium or long")
	cmd.PersistentFlags().IntVar(&limit, "limit", defaultLimit, "maximum rows to show (0 for all)")
	const hint = "Pass --limit N (0 for all)."
	noData := func(cmd *cobra.Command, r string) error {
		return &cliError{err: fmt.Errorf("no top items stored for %s", r), fix: "spindle sync --only top --full", code: exitNotFound}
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
					return noData(cmd, r)
				}
				if a.jsonOut {
					return a.writeJSON(top)
				}
				rows := make([][]string, len(top.Items))
				for i, e := range top.Items {
					rows[i] = []string{strconv.Itoa(e.Rank), move(e), e.ID, e.Name, e.Detail}
				}
				detail := "GENRES"
				if kind == "track" {
					detail = "ARTISTS"
				}
				fmt.Fprintf(a.stdout, "Top %ss, %s (captured %s)\n", kind, rangeLabels[r], localTime(top.CapturedAt))
				a.printRows([]string{"#", "MOVE", strings.ToUpper(kind) + "_ID", "NAME", detail}, rows, top.Total, hint)
				return nil
			},
		})
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "tags",
		Short: "Genres of your top artists, weighted by rank",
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
			tags, err := store.TopTags(cmd.Context(), db, r, limit, hint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(tags)
			}
			if tags.Total == 0 {
				var tops int
				db.QueryRowContext(cmd.Context(), `SELECT count(*) FROM top_current WHERE kind = 'artist' AND range = ?`, r).Scan(&tops)
				if tops == 0 {
					return noData(cmd, r)
				}
				fmt.Fprintln(a.stdout, "Your top artists have no genres stored (Spotify may not return genres in development mode).")
				return nil
			}
			rows := make([][]string, len(tags.Items))
			for i, t := range tags.Items {
				rows[i] = []string{t.Tag, strconv.FormatFloat(t.Score, 'f', 2, 64), strconv.Itoa(t.Artists), t.Example}
			}
			a.printRows([]string{"TAG", "SCORE", "ARTISTS", "EXAMPLES"}, rows, tags.Total, hint)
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
			for _, t := range types {
				if !slices.Contains(store.FindTypes, t) {
					return usageError(cmd, fmt.Errorf("unknown type %q (types: %s)", t, strings.Join(store.FindTypes, ", ")))
				}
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
