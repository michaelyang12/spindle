package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/syncer"
)

func (a *app) syncCmd() *cobra.Command {
	var only []string
	var full, quiet bool
	var lookups int
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Copy your Spotify library into the local database",
		Long: `Syncs incrementally: saved items stop at the first one already stored, and
playlists are re-read only when their snapshot changed. --full re-reads
everything and removes what Spotify no longer lists.

Steps: ` + strings.Join(syncer.Steps, ", ") + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			steps, err := syncer.ValidateSteps(only)
			if err != nil {
				return withFix(err, "spindle sync --only "+strings.Join(syncer.Steps, ","))
			}
			unlock, err := fsutil.Lock(a.paths.SyncLock(), 0)
			if errors.Is(err, fsutil.ErrLocked) {
				return withFix(errors.New("another spindle sync is running"), "wait for it to finish; check with spindle sync status")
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
			var log io.Writer = a.stderr
			if quiet || a.jsonOut {
				log = nil
			}
			s := &syncer.Syncer{DB: db, API: client, Log: log, Full: full, ArtistLookups: lookups}
			results, runErr := s.Run(cmd.Context(), steps)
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
	cmd.Flags().BoolVar(&full, "full", false, "re-read everything instead of syncing incrementally")
	cmd.Flags().IntVar(&lookups, "artist-lookups", syncer.DefaultArtistLookups, "max GET /artists/{id} calls this run (0 to skip)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print nothing unless a step fails")
	cmd.RegisterFlagCompletionFunc("only", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return slices.Clone(syncer.Steps), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}
