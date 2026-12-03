package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

const auditHint = "Pass --limit N (0 for all) or --offset N."

func (a *app) auditCmd() *cobra.Command {
	var staleDays, limit, offset int
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Find duplicate tracks in playlists, liked songs in no playlist, and stale playlists",
		Long: `Reads the local database only. Duplicates are the same track twice in one
playlist, or the same song from different releases ("Song" and "Song -
Remastered", by the same first artist on different albums). Stale
playlists are empty, or had nothing added in --stale-days; playlists whose
entries were never read, or carry no added dates, are listed as skipped.
--limit and --offset page each section. Fix what you find with a plan
(spindle plan check --help): a set op listing a playlist's entries with
each track once removes its duplicates.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPage(cmd, limit, offset); err != nil {
				return err
			}
			if staleDays < 1 {
				return usageError(cmd, errors.New("--stale-days must be at least 1"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			res, err := store.BuildAudit(cmd.Context(), db, store.AuditOptions{StaleDays: staleDays, AsOf: a.clock(), Limit: limit, Offset: offset})
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("audit", res, nil)
			}
			a.printAudit(res)
			return nil
		},
	}
	cmd.Flags().IntVar(&staleDays, "stale-days", 365, "a playlist is stale when nothing was added for this many days")
	addPageFlags(cmd, &limit, &offset, defaultLimit)
	return cmd
}

func (a *app) printAudit(res *store.Audit) {
	fmt.Fprintln(a.stdout, a.sectionTitle("Duplicates in playlists", res.Duplicates.Total, ""))
	rows := make([][]string, len(res.Duplicates.Items))
	for i, d := range res.Duplicates.Items {
		pos := make([]string, len(d.Copies))
		for j, c := range d.Copies {
			pos[j] = strconv.Itoa(c.Position + 1)
		}
		rows[i] = []string{d.Playlist.Name, strings.ReplaceAll(d.Kind, "_", " "), entryLabel(d.Copies[0]), strings.Join(pos, ", ")}
	}
	a.printRows([]string{"PLAYLIST", "KIND", "TRACK", "POSITIONS"}, rows, res.Duplicates.Total, auditHint)
	if res.Duplicates.Total > 0 {
		fmt.Fprintln(a.stdout, a.color.dim("To keep one copy, a plan's set op lists the playlist's entries with each track once (spindle plan check --help)."))
	}

	fmt.Fprintln(a.stdout, "\n"+a.sectionTitle("Liked songs in no playlist", res.Unplaylisted.Total, ""))
	rows = make([][]string, len(res.Unplaylisted.Items))
	for i, u := range res.Unplaylisted.Items {
		rows[i] = []string{u.Track.URI, trackLabel(u.Track), day(u.SavedAt)}
	}
	a.printRows([]string{"URI", "TRACK", "SAVED"}, rows, res.Unplaylisted.Total, auditHint)

	fmt.Fprintln(a.stdout, "\n"+a.sectionTitle("Stale playlists", res.Stale.Total, fmt.Sprintf("empty, or nothing added in %d days", res.StaleDays)))
	rows = make([][]string, len(res.Stale.Items))
	for i, s := range res.Stale.Items {
		p := s.Playlist
		rows[i] = []string{p.ID, p.Name, strconv.Itoa(p.TrackCount), day(deref(s.LastAddedAt)), yesNo(p.Managed)}
	}
	a.printRows([]string{"ID", "NAME", "TRACKS", "LAST_ADDED", "MANAGED"}, rows, res.Stale.Total, auditHint)

	if res.Skipped.Total == 0 {
		return
	}
	fmt.Fprintln(a.stdout, "\n"+a.sectionTitle("Not checked for staleness", res.Skipped.Total, ""))
	rows = make([][]string, len(res.Skipped.Items))
	for i, s := range res.Skipped.Items {
		why := "entries never read (spindle sync --only playlists)"
		if s.Reason == store.SkipNoAddedDates {
			why = "no entry has an added date"
		}
		rows[i] = []string{s.Playlist.ID, s.Playlist.Name, why}
	}
	a.printRows([]string{"ID", "NAME", "WHY"}, rows, res.Skipped.Total, auditHint)
}

// trackLabel is "Artist, Artist - Title" for a table.
func trackLabel(t contract.TrackRef) string {
	names := make([]string, len(t.Artists))
	for i, r := range t.Artists {
		names[i] = r.Name
	}
	if len(names) == 0 {
		return t.Name
	}
	return strings.Join(names, ", ") + " - " + t.Name
}

// entryLabel names a playlist entry for a table.
func entryLabel(e contract.PlaylistEntry) string {
	if e.Track != nil {
		return trackLabel(*e.Track)
	}
	if e.Name != nil {
		return *e.Name
	}
	return deref(e.URI)
}
