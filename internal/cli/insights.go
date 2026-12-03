package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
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
	var limit, offset int
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Print a markdown taste profile: top artists and tracks, genres, eras, habits",
		Long: `Prints a markdown summary of your library and listening: the starting point
for reasoning about your taste. Each section shows up to --limit entries,
after skipping --offset; decades, play gaps and missing data are always
complete. Play windows end now. Dig deeper with spindle top, spindle find,
spindle show and spindle sql. Local: it never calls Spotify.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPage(cmd, limit, offset); err != nil {
				return err
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			asOf := a.evalTime()
			p, err := store.BuildProfile(cmd.Context(), db, store.ProfileOptions{
				Paging: store.Paging{Limit: limit, Offset: offset}, AsOf: asOf, Actions: a.fixActions})
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDocAsOf("profile", p, asOf)
			}
			writeProfile(a.stdout, a.color, p, asOf)
			return nil
		},
	}
	addPageFlags(cmd, &limit, &offset, 10)
	return cmd
}

// writeDocAsOf prints a result document whose data was evaluated at asOf.
func (a *app) writeDocAsOf(schema string, data any, asOf time.Time) error {
	return a.writeJSON(contract.NewDocument(schema, data, asOf, a.clock(), nil))
}

func (a *app) topCmd() *cobra.Command {
	var rng string
	var limit, offset int
	cmd := &cobra.Command{
		Use:   "top",
		Short: "Show your Spotify top artists, tracks or tags for a time range",
		Long: `Shows the latest capture of Spotify's top items. --range is short (~4 weeks),
medium (~6 months, the default) or long (~1 year). MOVE compares with the
previous capture: +3 means up three places, new means not in it. For artists,
GENRES is up to three genre tags recorded on them, or Spotify genres when
they have none. Local: it never calls Spotify.`,
	}
	cmd.PersistentFlags().StringVar(&rng, "range", "medium", "time range: short, medium or long")
	cmd.PersistentFlags().IntVar(&limit, "limit", defaultLimit, "maximum items to list (0 for all)")
	cmd.PersistentFlags().IntVar(&offset, "offset", 0, "skip this many items of the ordered list")
	// open checks the flags and opens the database.
	open := func(cmd *cobra.Command) (string, *store.DB, error) {
		if err := checkPage(cmd, limit, offset); err != nil {
			return "", nil, err
		}
		r, err := parseRange(cmd, rng)
		if err != nil {
			return "", nil, err
		}
		db, err := a.existingDB()
		return r, db, err
	}
	neverCaptured := func(err error, kind, r string) error {
		if !errors.Is(err, store.ErrNeverCaptured) {
			return err
		}
		return &cliError{err: fmt.Errorf("no top %ss captured yet for %s", kind, r), fix: "spindle sync --only top --full", code: contract.NoDataYet,
			details: map[string]any{"kind": "top_" + kind + "s"}}
	}
	pg := func() store.Paging { return store.Paging{Limit: limit, Offset: offset} }
	cmd.AddCommand(&cobra.Command{
		Use:   "artists",
		Short: "Top artists",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, db, err := open(cmd)
			if err != nil {
				return err
			}
			top, err := store.GetTopArtists(cmd.Context(), db, r, pg())
			if err != nil {
				return neverCaptured(err, "artist", r)
			}
			if a.jsonOut {
				return a.writeDoc("top.artists", top, nil)
			}
			rows := make([][]string, len(top.Artists.Items))
			for i, e := range top.Artists.Items {
				rows[i] = []string{strconv.Itoa(e.Rank), move(e.Movement, e.Rank, e.PreviousRank), e.Artist.ID, e.Artist.Name, strings.Join(e.Genres, ", ")}
			}
			a.printTop("artist", top.TopCapture, []string{"#", "MOVE", "ARTIST_ID", "NAME", "GENRES"}, rows, top.Artists.Total)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "tracks",
		Short: "Top tracks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, db, err := open(cmd)
			if err != nil {
				return err
			}
			top, err := store.GetTopTracks(cmd.Context(), db, r, pg())
			if err != nil {
				return neverCaptured(err, "track", r)
			}
			if a.jsonOut {
				return a.writeDoc("top.tracks", top, nil)
			}
			rows := make([][]string, len(top.Tracks.Items))
			for i, e := range top.Tracks.Items {
				rows[i] = []string{strconv.Itoa(e.Rank), move(e.Movement, e.Rank, e.PreviousRank), e.Track.ID, e.Track.Name, artistNames(e.Track.Artists)}
			}
			a.printTop("track", top.TopCapture, []string{"#", "MOVE", "TRACK_ID", "NAME", "ARTISTS"}, rows, top.Tracks.Total)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "tags",
		Short: "Genres of your top artists, weighted by rank",
		Long: `Weights each genre over your top artists: an artist at rank r adds
(51 - r) / 50 for each genre tag recorded on it (spindle tag) and each
Spotify genre, counting a genre once when both name it. Weights compare
genres within one range; each artist adds at most 1. SOURCES says where a
genre came from: tag (your genre tags), spotify, or both. Spotify returns
no genres in development mode, so genres usually come from your tags.
Local: it never calls Spotify.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, db, err := open(cmd)
			if err != nil {
				return err
			}
			tags, err := store.GetTopTags(cmd.Context(), db, r, pg())
			if err != nil {
				return neverCaptured(err, "artist", r)
			}
			if a.jsonOut {
				return a.writeDoc("top.tags", tags, nil)
			}
			switch tags.State {
			case store.TopStateEmptyCapture:
				fmt.Fprintf(a.stdout, "Spotify returned no top artists for the %s (checked %s).\n", rangeLabels[r], localTime(tags.CapturedAt))
				return nil
			case store.TopStateNoGenres:
				fmt.Fprintln(a.stdout, "Your top artists have no genre tags or Spotify genres: tag them (spindle vocab ls, then spindle tag apply); Spotify returns no genres in development mode.")
				return nil
			}
			rows := make([][]string, len(tags.Tags.Items))
			for i, t := range tags.Tags.Items {
				rows[i] = []string{t.Tag, strconv.FormatFloat(t.Weight, 'f', 2, 64), strconv.Itoa(t.ArtistCount),
					artistNames(t.ExampleArtists), strings.Join(t.Sources, ",")}
			}
			a.printRows([]string{"TAG", "WEIGHT", "ARTISTS", "EXAMPLES", "SOURCES"}, rows, tags.Tags.Total, pageHint)
			return nil
		},
	})
	return cmd
}

// pageHint is the footer of a cut top table.
const pageHint = "Pass --limit N (0 for all) or --offset N."

// printTop prints a top capture's heading and table, or says that the
// capture was empty.
func (a *app) printTop(kind string, c store.TopCapture, cols []string, rows [][]string, total int) {
	label := rangeLabels[c.Range]
	if c.State == store.TopStateEmptyCapture {
		fmt.Fprintf(a.stdout, "Spotify returned no top %ss for the %s (checked %s).\n", kind, label, localTime(c.CapturedAt))
		return
	}
	when := "captured " + localTime(c.CapturedAt)
	if c.PreviousCapturedAt != nil {
		when += "; MOVE vs " + localTime(*c.PreviousCapturedAt)
	}
	fmt.Fprintln(a.stdout, a.color.heading(fmt.Sprintf("Top %ss, %s", kind, label))+a.color.dim(" ("+when+")"))
	a.printRows(cols, rows, total, pageHint)
}

// move renders a movement for the MOVE column: +3 up three places, -2
// down two, = the same, new, or blank with no previous capture.
func move(movement string, rank int, prev *int) string {
	switch movement {
	case store.MoveNew:
		return "new"
	case store.MoveUp:
		return fmt.Sprintf("+%d", *prev-rank)
	case store.MoveDown:
		return fmt.Sprintf("-%d", rank-*prev)
	case store.MoveSame:
		return "="
	}
	return ""
}

// artistNames joins artist names for a person with "; ", since names such
// as "Tyler, The Creator" contain commas.
func artistNames(refs []contract.ArtistRef) string {
	names := make([]string, len(refs))
	for i, r := range refs {
		names[i] = r.Name
	}
	return strings.Join(names, "; ")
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
