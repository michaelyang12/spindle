package cli

import (
	"bufio"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/discover"
	"github.com/michaelyang12/spindle/internal/store"
)

// finder needs the database and a Last.fm key.
func (a *app) finder(refresh bool) (*discover.Finder, *store.DB, error) {
	lf, err := a.lastfmClient()
	if err != nil {
		return nil, nil, err
	}
	db, err := a.openDB()
	if err != nil {
		return nil, nil, err
	}
	return &discover.Finder{DB: db, LastFM: lf, Refresh: refresh}, db, nil
}

type similarRow struct {
	Rank      int     `json:"rank"`
	Artist    string  `json:"artist"`
	Track     string  `json:"track,omitempty"`
	Match     float64 `json:"match"`
	InLibrary bool    `json:"in_library"`
	// ID is the library artist or track, when there is one.
	ID          string `json:"id,omitempty"`
	SavedTracks int    `json:"saved_tracks,omitempty"`
}

func (a *app) similarCmd() *cobra.Command {
	var limit int
	var onlyNew, refresh bool
	cmd := &cobra.Command{
		Use:   "similar",
		Short: "List artists or tracks Last.fm considers similar, marking what is already in your library",
		Long: `Asks Last.fm for similar artists or tracks (cached for 30 days) and marks
those already in your library. <ref> is a library ID, URI or name; anything
else is passed to Last.fm as written ("artist - title" for tracks).`,
	}
	cmd.PersistentFlags().IntVar(&limit, "limit", defaultLimit, "maximum rows to show (0 for all)")
	cmd.PersistentFlags().BoolVar(&onlyNew, "new", false, "only show what is not in your library")
	cmd.PersistentFlags().BoolVar(&refresh, "refresh", false, "ignore cached results")
	const hint = "Pass --new to hide what you have, or --limit N (0 for all)."

	cmd.AddCommand(&cobra.Command{
		Use:     "artist <ref>",
		Short:   "Artists similar to an artist",
		Example: `  spindle similar artist khruangbin --new`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			f, db, err := a.finder(refresh)
			if err != nil {
				return err
			}
			name := args[0]
			id, err := store.ResolveArtist(ctx, db, args[0])
			var nf *store.NotFoundError
			switch {
			case err == nil:
				ar, err := store.GetArtist(ctx, db, id, 1, "")
				if err != nil {
					return err
				}
				name = ar.Name
			case !errors.As(err, &nf):
				return err
			}
			items, err := f.Similar(ctx, name, "")
			if err != nil {
				return err
			}
			keys := make([]string, len(items))
			for i, it := range items {
				keys[i] = store.Fold(it.Artist)
			}
			known, err := store.LocalArtistsByKey(ctx, db, keys)
			if err != nil {
				return err
			}
			var rows []similarRow
			for i, it := range items {
				r := similarRow{Rank: i + 1, Artist: it.Artist, Match: it.Match}
				if la, ok := known[keys[i]]; ok {
					r.InLibrary, r.ID, r.SavedTracks = true, la.ID, la.SavedTracks
				}
				if !onlyNew || !r.InLibrary {
					rows = append(rows, r)
				}
			}
			return a.printSimilar(name, "", rows, len(items), limit, hint)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:     "track <ref>",
		Short:   "Tracks similar to a track",
		Example: `  spindle similar track "Khruangbin - Maria También" --new`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			f, db, err := a.finder(refresh)
			if err != nil {
				return err
			}
			artist, title := discover.SplitQuery(args[0])
			id, err := store.ResolveTrack(ctx, db, args[0])
			var nf *store.NotFoundError
			switch {
			case err == nil:
				if artist, title, err = store.MainArtist(ctx, db, id); err != nil {
					return err
				}
			case !errors.As(err, &nf):
				return err
			case artist == "":
				return &cliError{err: err, fix: `spindle similar track "<artist> - <title>"`,
					note: "a track outside your library needs the artist name too", code: exitNotFound}
			}
			items, err := f.Similar(ctx, artist, title)
			if err != nil {
				return err
			}
			var rows []similarRow
			for i, it := range items {
				r := similarRow{Rank: i + 1, Artist: it.Artist, Track: it.Track, Match: it.Match}
				tid, ok, err := store.LocalTrackByName(ctx, db, it.Artist, it.Track)
				if err != nil {
					return err
				}
				r.InLibrary, r.ID = ok, tid
				if !onlyNew || !r.InLibrary {
					rows = append(rows, r)
				}
			}
			return a.printSimilar(artist, title, rows, len(items), limit, hint)
		},
	})
	return cmd
}

// printSimilar prints rows (already filtered by --new) out of found results.
func (a *app) printSimilar(artist, track string, rows []similarRow, found, limit int, hint string) error {
	total := len(rows)
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	note := ""
	switch {
	case found == 0:
		note = "Last.fm has no similar entries (or does not know the seed)"
	case total == 0:
		note = fmt.Sprintf("all %d similar entries are already in your library", found)
	}
	if a.jsonOut {
		return a.writeJSON(struct {
			Artist string `json:"seed_artist"`
			Track  string `json:"seed_track,omitempty"`
			Note   string `json:"note,omitempty"`
			store.List[similarRow]
		}{artist, track, note, store.NewList(rows, total, hint)})
	}
	if note != "" {
		fmt.Fprintln(a.stdout, strings.ToUpper(note[:1])+note[1:]+".")
		return nil
	}
	table := make([][]string, len(rows))
	for i, r := range rows {
		lib := ""
		if r.InLibrary {
			lib = r.ID
		}
		if track == "" {
			table[i] = []string{strconv.Itoa(r.Rank), r.Artist, fmt.Sprintf("%.2f", r.Match), lib}
		} else {
			table[i] = []string{strconv.Itoa(r.Rank), r.Artist, r.Track, fmt.Sprintf("%.2f", r.Match), lib}
		}
	}
	cols := []string{"#", "ARTIST", "MATCH", "LIBRARY_ID"}
	if track != "" {
		cols = []string{"#", "ARTIST", "TRACK", "MATCH", "LIBRARY_ID"}
	}
	a.printRows(cols, table, total, hint)
	return nil
}

func (a *app) discoverCmd() *cobra.Command {
	var seeds []string
	var limit, defaultSeeds int
	var tracks, refresh, noTags, keepKnown bool
	cmd := &cobra.Command{
		Use:   "discover",
		Short: "Find artists (or tracks) you do not have, through Last.fm similarity to your favourites",
		Long: `Collects Last.fm similar artists for each seed and keeps those not in your
library, scored by seed weight x match summed over seeds. Without --seed, the
seeds are your current top artists (or tracks with --tracks), falling back to
your most-liked artists. Shown candidates get their Last.fm tags.

Seeds: --seed "<artist>" or, with --tracks, --seed "<artist> - <title>".
Library IDs and names resolve too. Pass resolve the "artist - title" of a
track candidate to get its Spotify URI.`,
		Example: `  spindle discover
  spindle discover --seed "Pharoah Sanders" --seed "Floating Points"
  spindle discover --tracks --limit 30`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			f, db, err := a.finder(refresh)
			if err != nil {
				return err
			}
			var ds []discover.Seed
			for _, s := range seeds {
				sd, err := explicitSeed(cmd, db, s, tracks)
				if err != nil {
					return err
				}
				ds = append(ds, sd)
			}
			if len(ds) == 0 {
				wn, err := store.DefaultSeeds(ctx, db, tracks, defaultSeeds)
				if err != nil {
					return err
				}
				for _, w := range wn {
					ds = append(ds, discover.Seed{Artist: w.Artist, Track: w.Track, Weight: w.Weight})
				}
			}
			if len(ds) == 0 {
				return &cliError{err: errors.New("no seeds: your library has no top items or liked songs yet"),
					fix: "spindle discover --seed <artist>", note: "or run spindle sync first", code: exitNotFound}
			}
			res, err := f.Discover(ctx, ds, discover.Options{Tracks: tracks, KeepKnownArtists: keepKnown})
			if err != nil {
				return err
			}
			total := len(res.Candidates)
			if limit > 0 && len(res.Candidates) > limit {
				res.Candidates = res.Candidates[:limit]
			}
			if !noTags {
				if err := f.AddTags(ctx, res.Candidates, 5); err != nil {
					return err
				}
			}
			const hint = "Pass --limit N (0 for all), or narrow with --seed."
			if a.jsonOut {
				return a.writeJSON(struct {
					Seeds      []discover.Seed `json:"seeds"`
					SeedErrors []string        `json:"seed_errors,omitempty"`
					store.List[discover.Candidate]
				}{res.Seeds, res.SeedErrors, store.NewList(res.Candidates, total, hint)})
			}
			labels := make([]string, len(ds))
			for i, s := range ds {
				labels[i] = s.Label()
			}
			fmt.Fprintf(a.stdout, "Seeds: %s\n", clip(strings.Join(labels, "; "), 200))
			for _, e := range res.SeedErrors {
				fmt.Fprintf(a.stdout, "warning: %s\n", e)
			}
			rows := make([][]string, len(res.Candidates))
			for i, c := range res.Candidates {
				tags := make([]string, len(c.Tags))
				for j, t := range c.Tags {
					tags[j] = t.Name
				}
				name := c.Artist
				if tracks {
					name = c.Artist + " - " + c.Track
				}
				rows[i] = []string{name, fmt.Sprintf("%.2f", c.Score), strings.Join(c.Because, "; "), strings.Join(tags, ", ")}
			}
			col := "ARTIST"
			if tracks {
				col = "TRACK"
			}
			a.printRows([]string{col, "SCORE", "BECAUSE", "TAGS"}, rows, total, hint)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&seeds, "seed", nil, "seed artist, or \"artist - title\" with --tracks (repeatable)")
	cmd.Flags().IntVar(&defaultSeeds, "seeds", 10, "how many default seeds to use when no --seed is given")
	cmd.Flags().BoolVar(&tracks, "tracks", false, "discover tracks instead of artists")
	cmd.Flags().BoolVar(&keepKnown, "known-artists", false, "with --tracks, include new tracks by artists you already have")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "ignore cached Last.fm results")
	cmd.Flags().BoolVar(&noTags, "no-tags", false, "skip fetching tags for the candidates")
	addLimitFlag(cmd, &limit)
	return cmd
}

// explicitSeed turns a --seed value into a seed, resolving library refs to
// their names.
func explicitSeed(cmd *cobra.Command, db *store.DB, s string, tracks bool) (discover.Seed, error) {
	ctx := cmd.Context()
	var nf *store.NotFoundError
	if !tracks {
		id, err := store.ResolveArtist(ctx, db, s)
		switch {
		case err == nil:
			ar, err := store.GetArtist(ctx, db, id, 1, "")
			if err != nil {
				return discover.Seed{}, err
			}
			return discover.Seed{Artist: ar.Name, Weight: 1}, nil
		case errors.As(err, &nf):
			return discover.Seed{Artist: s, Weight: 1}, nil
		default:
			return discover.Seed{}, err
		}
	}
	id, err := store.ResolveTrack(ctx, db, s)
	switch {
	case err == nil:
		artist, title, err := store.MainArtist(ctx, db, id)
		return discover.Seed{Artist: artist, Track: title, Weight: 1}, err
	case !errors.As(err, &nf):
		return discover.Seed{}, err
	}
	artist, title := discover.SplitQuery(s)
	if artist == "" {
		return discover.Seed{}, usageError(cmd, fmt.Errorf("track seed %q needs the form \"artist - title\"", s))
	}
	return discover.Seed{Artist: artist, Track: title, Weight: 1}, nil
}

func (a *app) resolveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   `resolve "<artist> - <title>"...`,
		Short: "Find the Spotify track URI for \"artist - title\" (library first, then Spotify search)",
		Long: `Resolves each "artist - title" to a catalog track: from your library when it
is there, otherwise with Spotify search (development mode returns at most 10
results). quality is exact (title and artist match), close (a version such as
live or remix, or the title alone) or weak. Pass - to read queries from stdin,
one per line.`,
		Example: `  spindle resolve "Men I Trust - Show Me How"
  printf 'Tycho - Awake\nFour Tet - Baby\n' | spindle resolve - --json`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			var queries []string
			for _, arg := range args {
				if arg != "-" {
					queries = append(queries, arg)
					continue
				}
				sc := bufio.NewScanner(cmd.InOrStdin())
				for sc.Scan() {
					if line := strings.TrimSpace(sc.Text()); line != "" {
						queries = append(queries, line)
					}
				}
				if err := sc.Err(); err != nil {
					return err
				}
			}
			if len(queries) == 0 {
				return usageError(cmd, errors.New("no queries given (stdin was empty)"))
			}
			client, err := a.spotifyClient()
			if err != nil {
				return err
			}
			r := &discover.Resolver{API: client}
			if db, err := a.existingDB(); err == nil {
				r.DB = db
			}
			var out []*discover.Resolution
			unresolved := 0
			for _, q := range queries {
				res, err := r.Resolve(ctx, q)
				if err != nil {
					return err
				}
				if res.Best == nil {
					unresolved++
				}
				out = append(out, res)
			}
			if a.jsonOut {
				if err := a.writeJSON(map[string]any{"items": out, "total": len(out), "unresolved": unresolved}); err != nil {
					return err
				}
			} else {
				rows := make([][]string, len(out))
				for i, res := range out {
					rows[i] = []string{res.Query, "", "none", "", ""}
					if b := res.Best; b != nil {
						rows[i] = []string{res.Query, b.URI, b.Quality, b.Artists + " - " + b.Name, b.Album}
					}
				}
				a.printTable([]string{"QUERY", "URI", "QUALITY", "MATCH", "ALBUM"}, rows)
			}
			if unresolved == len(out) {
				return &cliError{err: fmt.Errorf("no Spotify track found for %d of %d queries", unresolved, len(out)),
					fix: `spindle resolve "<artist> - <title>"`, note: "check the spelling, or drop extra words such as (Remastered)", code: exitNotFound}
			}
			return nil
		},
	}
	return cmd
}
