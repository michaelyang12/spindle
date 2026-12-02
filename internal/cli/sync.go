package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/syncer"
)

func (a *app) syncCmd() *cobra.Command {
	var only []string
	var full, quiet, force bool
	var lookups int
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your Spotify library into the local database",
		Long: `Syncs incrementally: saved items stop at the first one already stored, and
playlists are re-read only when their snapshot changed. --full re-reads and
rewrites everything and removes what Spotify no longer lists.

After Spotify rate-limits or reports the quota used up, sync refuses to call
it again until the requested time has passed (override with --force).

Steps: ` + strings.Join(syncer.Steps, ", ") + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			steps, err := syncer.ValidateSteps(only)
			if err != nil {
				return usageError(cmd, err)
			}
			unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), 0)
			if errors.Is(err, fsutil.ErrLocked) {
				return &cliError{err: errors.New("another spindle sync is running"), fix: "spindle sync",
					note: "wait for the running sync to finish, then rerun", code: exitRateLimit}
			}
			if err != nil {
				return err
			}
			defer unlock()
			client, err := a.spotifyClient()
			if err != nil {
				return err
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			if until, reason, err := syncer.RateLimitedUntil(ctx, db); err != nil {
				return err
			} else if !until.IsZero() && !force {
				return &cliError{
					err:  fmt.Errorf("not calling Spotify until %s (%s)", until.Local().Format(time.RFC3339), reason),
					fix:  "spindle sync --force",
					note: "Spotify asked spindle to back off; --force ignores that and may spend more quota",
					code: exitRateLimit,
				}
			}
			var log io.Writer = a.stderr
			if quiet {
				log = nil
			}
			if log != nil {
				client.OnWait = func(d time.Duration, reason string) {
					fmt.Fprintf(log, "%s; waiting %s\n", reason, d.Round(time.Second))
				}
			}
			s := &syncer.Syncer{
				DB:                 db,
				API:                client,
				Log:                log,
				Full:               full,
				ArtistLookups:      lookups,
				ForceArtistLookups: cmd.Flags().Changed("artist-lookups"),
			}
			if a.jsonOut {
				s.Log = nil
			}
			results, runErr := s.Run(ctx, steps)
			if a.jsonOut {
				if err := a.writeJSON(map[string]any{"steps": results}); err != nil {
					return err
				}
			} else if quiet {
				for _, r := range results {
					if r.Error != "" {
						fmt.Fprintf(a.stderr, "%s: %s\n", r.Step, r.Error)
					}
				}
			}
			return runErr
		},
	}
	cmd.Flags().StringSliceVar(&only, "only", nil, "run only these steps ("+strings.Join(syncer.Steps, "|")+")")
	cmd.Flags().BoolVar(&full, "full", false, "re-read and rewrite everything instead of syncing incrementally")
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	cmd.Flags().IntVar(&lookups, "artist-lookups", syncer.DefaultArtistLookups,
		"max GET /artists/{id} calls this run (0 to skip; setting it also forces lookups when Spotify seems to return no genres)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print nothing unless a step fails")
	cmd.RegisterFlagCompletionFunc("only", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return slices.Clone(syncer.Steps), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}
