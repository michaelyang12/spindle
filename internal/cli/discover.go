package cli

import (
	"bufio"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/discover"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// finder needs a synced database and a Last.fm key.
func (a *app) finder(refresh bool) (*discover.Finder, *store.DB, error) {
	lf, err := a.lastfmClient()
	if err != nil {
		return nil, nil, err
	}
	db, err := a.existingDB()
	if err != nil {
		return nil, nil, err
	}
	return &discover.Finder{DB: db, LastFM: lf, Refresh: refresh}, db, nil
}

type similarRow struct {
	Rank   int    `json:"rank"`
	Artist string `json:"artist"`
	// Track is empty for similar artists.
	Track     string  `json:"track"`
	Match     float64 `json:"match"`
	InLibrary bool    `json:"in_library"`
	// ID is the library artist or track ("" when not in the library).
	ID string `json:"id"`
	// SavedTracks counts your liked songs by a similar artist.
	SavedTracks int `json:"saved_tracks"`
}

func (a *app) similarCmd() *cobra.Command {
	var limit int
	var onlyNew, refresh bool
	cmd := &cobra.Command{
		Use:   "similar",
		Short: "List artists or tracks Last.fm considers similar, marking what is already in your library",
		Long: `Asks Last.fm for similar artists or tracks (cached for 30 days) and marks
those already in your library. <ref> is a library ID, URI or URL, or a name:
a name matching a library artist (or "artist - title" matching a library
track) uses the library spelling, and any other name is passed to Last.fm
as written. A title alone must match a library track.`,
	}
	cmd.PersistentFlags().IntVar(&limit, "limit", defaultLimit, "maximum rows to show (0 for all)")
	cmd.PersistentFlags().BoolVar(&onlyNew, "new", false, "only show what is not in your library")
	cmd.PersistentFlags().BoolVar(&refresh, "refresh", false, "ignore cached results")
	hint := func() string {
		if onlyNew {
			return "Pass --limit N (0 for all)."
		}
		return "Pass --new to hide what you have, or --limit N (0 for all)."
	}

	cmd.AddCommand(&cobra.Command{
		Use:     "artist <ref>",
		Short:   "Artists similar to an artist",
		Example: `  spindle similar artist khruangbin --new`,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			f, db, err := a.finder(refresh)
			if err != nil {
				return err
			}
			name, err := store.LastfmArtist(ctx, db, strings.Join(args, " "))
			if err != nil {
				return idsNeedLibrary(err, `spindle similar artist "<name>"`)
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
			return a.printSimilar(name, "", rows, len(items), limit, hint())
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:     "track <ref>",
		Short:   "Tracks similar to a track",
		Example: `  spindle similar track "Khruangbin - Maria También" --new`,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			f, db, err := a.finder(refresh)
			if err != nil {
				return err
			}
			artist, title, err := store.LastfmTrack(ctx, db, strings.Join(args, " "))
			var nf *store.NotFoundError
			switch {
			case errors.As(err, &nf) && !nf.ByID:
				return &cliError{err: err, fix: `spindle similar track "<artist> - <title>"`,
					note: "a track outside your library needs the artist name too", code: exitNotFound}
			case err != nil:
				return idsNeedLibrary(err, `spindle similar track "<artist> - <title>"`)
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
			return a.printSimilar(artist, title, rows, len(items), limit, hint())
		},
	})
	return cmd
}

// idsNeedLibrary explains that an ID or URI only names something in the
// library; Last.fm takes names.
func idsNeedLibrary(err error, fix string) error {
	var nf *store.NotFoundError
	if errors.As(err, &nf) && nf.ByID {
		return &cliError{err: err, fix: fix, code: exitNotFound,
			note: "IDs and URIs only work for what is in your library; pass the name instead"}
	}
	return err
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
library. score sums, over the seeds, seed weight x Last.fm match (0-1); it
has no upper bound, so a candidate several seeds point at ranks first. A
default seed's weight comes from its rank in your top items (1 for --seed).

Without --seed, the seeds are your current top artists (or tracks with
--tracks), falling back to your most-liked artists. Seeds are never listed
as candidates. Shown candidates get their Last.fm tags (at most 50 lookups
per run; the rest come from the cache).

Seeds: --seed "<artist>" or, with --tracks, --seed "<artist> - <title>".
Library IDs and exact library names resolve to the library spelling; other
names go to Last.fm as written. Pass resolve the "artist - title" of a track
candidate to get its Spotify URI.`,
		Example: `  spindle discover
  spindle discover --seed "Pharoah Sanders" --seed "Floating Points"
  spindle discover --tracks --limit 30`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if keepKnown && !tracks {
				return usageError(cmd, errors.New("--known-artists only applies with --tracks"))
			}
			if defaultSeeds < 1 {
				return usageError(cmd, errors.New("--default-seeds must be at least 1"))
			}
			if limit < 0 {
				return usageError(cmd, errors.New("--limit must be 0 (all) or more"))
			}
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
			warning := ""
			if !noTags {
				if warning, err = f.AddTags(ctx, res.Candidates, 5); err != nil {
					return err
				}
			}
			note := discoverNote(res, tracks)
			const hint = "Pass --limit N for more, or narrow with --seed."
			if a.jsonOut {
				return a.writeJSON(struct {
					Seeds   []discover.SeedStatus `json:"seeds"`
					Note    string                `json:"note,omitempty"`
					Warning string                `json:"warning,omitempty"`
					store.List[discover.Candidate]
				}{res.Seeds, note, warning, store.NewList(res.Candidates, total, hint)})
			}
			labels := make([]string, len(ds))
			for i, s := range ds {
				labels[i] = s.Label()
			}
			fmt.Fprintf(a.stdout, "Seeds: %s\n", clip(strings.Join(labels, "; "), 200))
			for _, sd := range res.Seeds {
				if sd.Error != "" {
					fmt.Fprintf(a.stdout, "warning: %s: %s\n", sd.Label(), sd.Error)
				}
			}
			if warning != "" {
				fmt.Fprintf(a.stdout, "warning: %s\n", warning)
			}
			if note != "" {
				fmt.Fprintln(a.stdout, strings.ToUpper(note[:1])+note[1:]+".")
				return nil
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
			a.printRows([]string{col, "SCORE", "BECAUSE", "LASTFM_TAGS"}, rows, total, hint)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&seeds, "seed", nil, "seed artist, or \"artist - title\" with --tracks (repeatable)")
	cmd.Flags().IntVar(&defaultSeeds, "default-seeds", 10, "how many of your top items to use as seeds when no --seed is given")
	cmd.Flags().BoolVar(&tracks, "tracks", false, "discover tracks instead of artists")
	cmd.Flags().BoolVar(&keepKnown, "known-artists", false, "with --tracks, include new tracks by artists you already have")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "ignore cached Last.fm results (similar lists and tags)")
	cmd.Flags().BoolVar(&noTags, "no-tags", false, "skip fetching tags for the candidates")
	addLimitFlag(cmd, &limit)
	return cmd
}

// discoverNote explains an empty result: seeds Last.fm does not know, or
// everything similar already in the library.
func discoverNote(res *discover.Result, tracks bool) string {
	if len(res.Candidates) > 0 {
		return ""
	}
	var unknown []string
	found := 0
	for _, sd := range res.Seeds {
		if sd.Error == "" && sd.Similar == 0 {
			unknown = append(unknown, sd.Label())
		}
		found += sd.Similar
	}
	what := "artists"
	if tracks {
		what = "tracks"
	}
	switch {
	case found == 0 && len(unknown) > 0:
		return "Last.fm has nothing similar to " + strings.Join(unknown, "; ") + " (check the spelling, or pass other --seed values)"
	case found == 0:
		return "no seed could be looked up"
	case tracks:
		return fmt.Sprintf("all %d similar %s are in your library or by artists you have; try --known-artists or other --seed values", found, what)
	}
	return fmt.Sprintf("all %d similar %s are in your library; try --tracks or other --seed values", found, what)
}

// explicitSeed turns a --seed value into a seed, using the library spelling
// for library refs and exact library names.
func explicitSeed(cmd *cobra.Command, db *store.DB, s string, tracks bool) (discover.Seed, error) {
	ctx := cmd.Context()
	if !tracks {
		name, err := store.LastfmArtist(ctx, db, s)
		if err != nil {
			return discover.Seed{}, idsNeedLibrary(err, `spindle discover --seed "<artist name>"`)
		}
		return discover.Seed{Artist: name, Weight: 1}, nil
	}
	artist, title, err := store.LastfmTrack(ctx, db, s)
	var nf *store.NotFoundError
	var amb *store.AmbiguousError
	switch {
	case errors.As(err, &nf) && !nf.ByID:
		return discover.Seed{}, usageError(cmd, fmt.Errorf("track seed %q needs the form \"artist - title\"", s))
	case errors.As(err, &amb):
		return discover.Seed{}, &cliError{err: err, fix: "spindle discover --tracks --seed <one of the candidate IDs>", code: exitNotFound}
	case err != nil:
		return discover.Seed{}, idsNeedLibrary(err, `spindle discover --tracks --seed "<artist> - <title>"`)
	}
	return discover.Seed{Artist: artist, Track: title, Weight: 1}, nil
}

// maxResolve bounds the queries one resolve run searches for, as each may
// cost two Spotify requests.
const maxResolve = 50

type resolveOutput struct {
	store.List[*discover.Resolution]
	Unresolved int `json:"unresolved"`
	// Remaining are queries not run: past the per-run cap, or after Spotify
	// asked for a back-off.
	Remaining []string `json:"remaining"`
}

func (a *app) resolveCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   `resolve "<artist> - <title>"...`,
		Short: "Find the Spotify track URI for \"artist - title\" (library first, then Spotify search)",
		Long: `Resolves each "artist - title" to a catalog track: from your library when it
is there (no request), otherwise with Spotify search: one or two requests per
query, not cached, so resolve only what you will use. At most 50 queries run
per call; the rest are listed as remaining.

quality is exact (title, artist and version words such as live or remix all
match), close (the same title in another version, or a query without an
artist) or weak (only Spotify's ranking). Titles are compared without
bracketed parts and " - Remastered" style suffixes. Pass - to read queries
from stdin, one per line.

Like sync, resolve does not call Spotify while a rate-limit back-off is
recorded (override with --force), and records one when it is rate-limited.`,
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
			// During a back-off, library hits still resolve; the rest wait.
			var backoff error
			db, dbErr := a.existingDB()
			if dbErr == nil {
				r.DB = db
				if until, reason, err := syncer.RateLimitedUntil(ctx, db); err != nil {
					return err
				} else if !until.IsZero() && !force {
					backoff = &cliError{
						err:  fmt.Errorf("not calling Spotify until %s (%s); queries outside your library are listed as remaining", until.Local().Format("2006-01-02 15:04"), reason),
						fix:  `spindle resolve --force "<artist> - <title>"`,
						note: "Spotify asked spindle to back off; --force ignores that and may spend more quota",
						code: exitRateLimit,
					}
				}
			}
			out := resolveOutput{Remaining: []string{}}
			if len(queries) > maxResolve {
				out.Remaining = queries[maxResolve:]
				queries = queries[:maxResolve]
			}
			var results []*discover.Resolution
			var runErr error
			var waiting []string
			for i, q := range queries {
				if backoff != nil {
					res, ok, err := r.ResolveLibrary(ctx, q)
					if err != nil {
						return err
					}
					if ok {
						results = append(results, res)
					} else {
						waiting = append(waiting, q)
					}
					continue
				}
				res, err := r.Resolve(ctx, q)
				if err != nil {
					var rl *spotify.RateLimitError
					if errors.As(err, &rl) && r.DB != nil {
						if rerr := syncer.RecordRateLimit(ctx, db, rl); rerr != nil {
							err = errors.Join(err, rerr)
						}
					}
					runErr = err
					out.Remaining = append(slices.Clone(queries[i:]), out.Remaining...)
					break
				}
				if res.Best == nil {
					out.Unresolved++
				}
				results = append(results, res)
			}
			if backoff != nil {
				runErr = backoff
				out.Remaining = append(waiting, out.Remaining...)
			}
			total := len(results) + len(out.Remaining)
			out.List = store.NewList(results, total,
				fmt.Sprintf("%d queries were not run; rerun resolve with the remaining ones", len(out.Remaining)))
			if a.jsonOut {
				if err := a.writeJSON(out); err != nil {
					return err
				}
			} else {
				rows := make([][]string, len(results))
				for i, res := range results {
					rows[i] = []string{res.Query, "", "none", "", ""}
					if b := res.Best; b != nil {
						rows[i] = []string{res.Query, b.URI, b.Quality, b.Artists + " - " + b.Name, b.Album}
					}
				}
				a.printRows([]string{"QUERY", "URI", "QUALITY", "MATCH", "ALBUM"}, rows, total, out.Hint)
			}
			if runErr != nil {
				return runErr
			}
			if len(results) > 0 && out.Unresolved == len(results) {
				return &cliError{err: fmt.Errorf("no Spotify track found for %d of %d queries", out.Unresolved, len(results)),
					fix: `spindle resolve "<artist> - <title>"`, note: "check the spelling, or drop extra words such as (Remastered)", code: exitNotFound}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even while a rate-limit back-off is recorded")
	return cmd
}
