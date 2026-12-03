package cli

import (
	"bufio"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/resolve"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// maxResolve bounds the queries one resolve run searches for, as each may
// cost two Spotify requests.
const maxResolve = 50

type resolveOutput struct {
	store.List[*resolve.Resolution]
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
bracketed parts and " - Remastered" style suffixes. With --json, a match has
artists ([{id, name}] in credit order) and album ({id, name}), as in find.
Pass - to read queries from stdin, one per line.

Like sync, resolve does not call Spotify while a rate-limit back-off is
recorded (override with --force), records one when it is rate-limited, and
ends one when Spotify answers a search in its scope.`,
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
			r := &resolve.Resolver{API: client}
			// During a back-off, library hits still resolve; the rest wait.
			var backoff error
			db, dbErr := a.existingDB()
			if dbErr == nil {
				r.DB = db
				if b, ok, err := syncer.BackedOff(ctx, db, spotify.BucketCatalog); err != nil {
					return err
				} else if ok && !force {
					backoff = &cliError{
						err:  fmt.Errorf("not calling Spotify until %s (%s); queries outside your library are listed as remaining", b.Until.Local().Format("2006-01-02 15:04"), b.Reason),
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
			var results []*resolve.Resolution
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
			// Searches Spotify answered end the back-offs they show to be
			// over, as in every command that calls Spotify.
			if r.DB != nil {
				if cerr := syncer.EndBackoffs(ctx, db, client, runErr); cerr != nil {
					runErr = errors.Join(runErr, cerr)
				}
			}
			// The back-off is an error only when it held a query back.
			if len(waiting) > 0 {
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
						rows[i] = []string{res.Query, b.URI, b.Quality, refNames(b.Artists) + " - " + b.Name, b.Album.Name}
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
