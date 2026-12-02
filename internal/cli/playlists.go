package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/fsutil"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

const planHelp = `A plan file is JSON:

  {
    "description": "Sunday reset",
    "ops": [
      {"op": "create", "name": "Late Night Soul", "description": "slow, warm", "public": false},
      {"op": "add", "playlist": "Late Night Soul", "tracks": ["spotify:track:6Ga9n1uOhK1T1F1oTeNFMw"]},
      {"op": "add", "playlist": "Sunday Slow", "tracks": ["spotify:track:..."], "position": 0},
      {"op": "remove", "playlist": "6aWdjOr3Bf3yLeNhHnXmV1", "tracks": ["spotify:track:..."]},
      {"op": "reorder", "playlist": "Sunday Slow", "tracks": ["<every entry, in the new order>"]},
      {"op": "rename", "playlist": "Sunday Slow", "name": "Sunday Morning", "description": "..."}
    ]
  }

Ops run in order, each against the playlist as the earlier ops left it.
- playlist: an ID, URI or URL, or the name of a managed playlist (or of one
  an earlier op creates or renames). Only managed playlists change
  (spindle playlist manage).
- tracks: Spotify URIs (spotify:track:...) or open.spotify.com URLs; spindle
  resolve turns "artist - title" into URIs.
- create: name, optional description and public (default private). The new
  playlist is managed.
- add: appends, or inserts at position (0 is the top). A track already in
  the playlist is refused unless "allow_duplicates": true.
- remove: takes out every copy of each track.
- reorder: lists every entry of the playlist exactly once, in the new order.
  spindle moves ranges of tracks, so each keeps its added date.
- rename: a new name, description, or both.`

func (a *app) playlistCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "playlist",
		Short: "List your playlists, opt them in to plan changes, and see their stored snapshots",
		Long: `spindle changes only managed playlists, and only through plan files
(spindle plan check, then spindle plan apply). Every version of a playlist
it has seen is stored, so changes can be undone (spindle undo).`,
	}
	cmd.AddCommand(a.playlistLsCmd(), a.playlistManageCmd(true), a.playlistManageCmd(false), a.playlistHistoryCmd())
	return cmd
}

func (a *app) playlistLsCmd() *cobra.Command {
	var managed bool
	var limit int
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List your own playlists (managed ones first)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			res, err := store.ListPlaylists(cmd.Context(), db, managed, limit, narrowHint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			rows := make([][]string, len(res.Items))
			for i, p := range res.Items {
				public := "?"
				if p.Public != nil {
					public = yesNo(*p.Public)
				}
				rows[i] = []string{p.ID, p.Name, strconv.Itoa(p.Tracks), yesNo(p.Managed), public, strconv.Itoa(p.Snapshots), day(p.LastAdded)}
			}
			a.printRows([]string{"ID", "NAME", "TRACKS", "MANAGED", "PUBLIC", "SNAPSHOTS", "LAST_ADDED"}, rows, res.Total, narrowHint)
			return nil
		},
	}
	cmd.Flags().BoolVar(&managed, "managed", false, "only managed playlists")
	addLimitFlag(cmd, &limit)
	return cmd
}

func day(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

// resolvePlaylists resolves playlist references, reporting every bad one.
func resolvePlaylists(cmd *cobra.Command, db *store.DB, refs []string) ([]string, error) {
	var ids []string
	var problems []problem
	var first error
	for i, r := range refs {
		id, err := store.ResolvePlaylist(cmd.Context(), db, stripType("playlist", r))
		if err != nil {
			if first == nil {
				first = err
			}
			problems = append(problems, newProblem("argument "+strconv.Itoa(i+1), err))
			continue
		}
		ids = append(ids, id)
	}
	switch {
	case len(problems) == 0:
		return ids, nil
	case len(refs) == 1:
		return nil, first
	}
	return nil, &batchError{msg: fmt.Sprintf("%d of %d playlists not found; nothing changed", len(problems), len(refs)),
		problems: problems, fix: "spindle playlist ls", code: exitNotFound}
}

func (a *app) playlistManageCmd(manage bool) *cobra.Command {
	use, short := "manage", "Let spindle change these playlists through plan apply"
	if !manage {
		use, short = "unmanage", "Stop spindle from changing these playlists"
	}
	return &cobra.Command{
		Use:   use + " <playlist>...",
		Short: short,
		Long: short + `. <playlist> is an ID, URI, URL or name (spindle playlist ls).
Only your own playlists are stored; a playlist needs synced items first.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			ids, err := resolvePlaylists(cmd, db, args)
			if err != nil {
				return err
			}
			type result struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Managed bool   `json:"managed"`
				Changed bool   `json:"changed"`
			}
			var out []result
			for _, id := range ids {
				changed, err := store.SetManaged(cmd.Context(), db, id, manage)
				if err != nil {
					return withFix(err, "spindle sync --only playlists", "")
				}
				info, err := store.GetPlaylistInfo(cmd.Context(), db, id)
				if err != nil {
					return err
				}
				out = append(out, result{id, info.Name, manage, changed})
				if !a.jsonOut {
					state := map[bool]string{true: "managed", false: "not managed"}[manage]
					if changed {
						fmt.Fprintf(a.stdout, "%s (%s) is now %s.\n", info.Name, id, state)
					} else {
						fmt.Fprintf(a.stdout, "%s (%s) was already %s.\n", info.Name, id, state)
					}
					if manage && changed && info.Collaborative {
						fmt.Fprintln(a.stdout, "  It is collaborative: others can change it too; plan apply refuses if it changed since plan check.")
					}
				}
			}
			if a.jsonOut {
				return a.writeJSON(store.NewList(out, len(out), ""))
			}
			return nil
		},
	}
}

func (a *app) playlistHistoryCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "history <playlist>",
		Short: "List a playlist's stored snapshots, newest first (for spindle undo --to)",
		Long: `Lists every stored version of a playlist: source sync (read by spindle
sync), check (read by plan check or undo) or plan (read back after plan
apply, with the plan_log ID).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := store.ResolvePlaylist(cmd.Context(), db, stripType("playlist", args[0]))
			if err != nil {
				return err
			}
			res, err := store.PlaylistHistory(cmd.Context(), db, id, limit, limitHint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			rows := make([][]string, len(res.Items))
			for i, s := range res.Items {
				planID := ""
				if s.PlanID != nil {
					planID = strconv.FormatInt(*s.PlanID, 10)
				}
				current := ""
				if s.Current {
					current = "current"
				}
				rows[i] = []string{s.SnapshotID, s.CapturedAt, s.Source, strconv.Itoa(s.Tracks), planID, current}
			}
			a.printRows([]string{"SNAPSHOT_ID", "CAPTURED", "SOURCE", "TRACKS", "PLAN", ""}, rows, res.Total, limitHint)
			return nil
		},
	}
	addLimitFlag(cmd, &limit)
	return cmd
}

// spotifyGate refuses to call Spotify while it asked spindle to back off,
// unless force is set.
func spotifyGate(ctx context.Context, db *store.DB, force bool, fix string) error {
	until, reason, err := syncer.RateLimitedUntil(ctx, db)
	if err != nil || until.IsZero() || force {
		return err
	}
	return &cliError{err: fmt.Errorf("not calling Spotify until %s (%s)", until.Local().Format("2006-01-02 15:04"), reason),
		fix: fix, note: "Spotify asked spindle to back off; --force ignores that and may spend more quota", code: exitRateLimit}
}

// noteRateLimit records a Spotify back-off from err, if it is one. After a
// success with requests made, a recorded back-off is over.
func noteRateLimit(ctx context.Context, db *store.DB, api *spotify.Client, err error) error {
	var rl *spotify.RateLimitError
	switch {
	case errors.As(err, &rl):
		return errors.Join(err, syncer.RecordRateLimit(ctx, db, rl))
	case err == nil && api.Requests() > 0:
		return syncer.ClearRateLimit(ctx, db)
	}
	return err
}

func readPlanFile(cmd *cobra.Command, file string) (*plan.Plan, error) {
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, withFix(err, cmd.CommandPath()+" <plan.json>", "")
	}
	return plan.Parse(data)
}

// planError turns plan package errors into CLI errors with fixes.
func planError(err error) error {
	var ip *plan.InvalidPlanError
	var se *plan.StateError
	switch {
	case errors.As(err, &ip):
		probs := make([]problem, len(ip.Problems))
		fixes := map[string]bool{}
		for i, p := range ip.Problems {
			probs[i] = problem{Where: p.Where(), Error: p.Message, Fix: p.Fix}
			fixes[p.Fix] = true
		}
		fix := "spindle plan check --help"
		if len(fixes) == 1 && ip.Problems[0].Fix != "" {
			fix = ip.Problems[0].Fix
		}
		return &batchError{msg: fmt.Sprintf("the plan has %d problem(s); nothing was changed", len(probs)), problems: probs, fix: fix,
			note: "fix the plan file and check it again", code: exitUsage}
	case errors.As(err, &se):
		return &cliError{err: se, fix: se.Fix, note: se.Note}
	}
	return err
}

func (a *app) planCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Check and apply playlist plan files (the only way spindle changes playlists)",
		Long:  "Write a plan file, run spindle plan check to see the diff, then spindle plan apply.\n\n" + planHelp,
	}
	cmd.AddCommand(a.planCheckCmd(), a.planApplyCmd())
	return cmd
}

func (a *app) planCheckCmd() *cobra.Command {
	var limit int
	var force bool
	cmd := &cobra.Command{
		Use:   "check <plan.json>",
		Short: "Validate a plan against your playlists as they are now and show what it would change",
		Long: `Refreshes each playlist the plan touches from Spotify (one request each,
more if it changed), looks up tracks that are not stored locally (one
request each, at most 100), simulates every op, and prints the diff. Nothing
is changed. The check is recorded; plan apply runs exactly what it showed.
- reads stdin.

` + planHelp,
		Example: `  spindle plan check plans/late-night.json
  spindle plan check plans/late-night.json --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			p, err := readPlanFile(cmd, args[0])
			if err != nil {
				return planError(err)
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			if err := spotifyGate(ctx, db, force, "spindle plan check --force "+store.ShellQuote(args[0])); err != nil {
				return err
			}
			api, err := a.spotifyClient()
			if err != nil {
				return err
			}
			res, err := plan.Check(ctx, db, api, args[0], p)
			if err := noteRateLimit(ctx, db, api, err); err != nil {
				return planError(err)
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			a.printCheck(res, limit)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	cmd.Flags().IntVar(&limit, "limit", defaultLimit, "most added or removed tracks to list per playlist (0 for all)")
	return cmd
}

func (a *app) printCheck(res *plan.Checked, limit int) {
	head := "Plan " + res.File + " (" + res.Hash[:12] + ")"
	if res.Description != "" {
		head += ": " + res.Description
	}
	fmt.Fprintln(a.stdout, head)
	entries := func(sign string, es []plan.Entry) {
		shown := es
		if limit > 0 && len(es) > limit {
			shown = es[:limit]
		}
		for _, e := range shown {
			label := e.Name
			if e.Artists != "" {
				label = e.Artists + " - " + e.Name
			}
			if label == "" {
				label = e.URI
			}
			fmt.Fprintf(a.stdout, "  %s %3d  %s\n", sign, e.Position+1, label)
		}
		if len(shown) < len(es) {
			fmt.Fprintf(a.stdout, "    and %d more (--limit 0 shows all)\n", len(es)-len(shown))
		}
	}
	for _, pc := range res.Playlists {
		fmt.Fprintln(a.stdout)
		switch {
		case pc.New:
			vis := "private"
			if pc.Public != nil && *pc.Public {
				vis = "public"
			}
			fmt.Fprintf(a.stdout, "%s  (new, %s)\n", pc.Name, vis)
		default:
			fmt.Fprintf(a.stdout, "%s  %s\n", pc.Name, pc.ID)
		}
		if pc.RenamedFrom != "" {
			fmt.Fprintf(a.stdout, "  renamed from %q\n", pc.RenamedFrom)
		}
		if pc.Description != nil {
			fmt.Fprintf(a.stdout, "  description: %q\n", *pc.Description)
		}
		summary := fmt.Sprintf("  %d -> %d tracks: %d added, %d removed", pc.Before, pc.After, len(pc.Added), len(pc.Removed))
		if pc.Moves > 0 {
			summary += fmt.Sprintf(", reordered with %d moves", pc.Moves)
		}
		fmt.Fprintf(a.stdout, "%s; %d requests\n", summary, pc.Requests)
		entries("+", pc.Added)
		entries("-", pc.Removed)
	}
	fmt.Fprintln(a.stdout)
	for _, w := range res.Warnings {
		fmt.Fprintf(a.stdout, "warning: %s\n", w)
	}
	fmt.Fprintf(a.stdout, "%d Spotify requests. Apply with: spindle plan apply %s\n", res.Requests, store.ShellQuote(res.File))
}

func (a *app) planApplyCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "apply <plan.json>",
		Short: "Apply a checked plan to Spotify",
		Long: `Runs the Spotify requests the plan's latest check showed, after confirming
each playlist is unchanged since that check (otherwise check again). The
plan file must be the one checked (formatting aside). Afterwards each
playlist is read back and stored as a snapshot, so spindle undo can restore
it. If Spotify stops the apply part way (rate limit, error), rerunning plan
apply resumes it while the playlists are as it left them.`,
		Example: `  spindle plan check plans/late-night.json && spindle plan apply plans/late-night.json`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			file := args[0]
			p, err := readPlanFile(cmd, file)
			if err != nil {
				return planError(err)
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			if err := spotifyGate(ctx, db, force, "spindle plan apply --force "+store.ShellQuote(file)); err != nil {
				return err
			}
			api, err := a.spotifyClient()
			if err != nil {
				return err
			}
			unlock, err := fsutil.Lock(ctx, a.paths.SyncLock(), lockWait)
			if errors.Is(err, fsutil.ErrLocked) {
				return &cliError{err: errors.New("a spindle sync or plan apply is running"), fix: "spindle plan apply " + store.ShellQuote(file),
					note: "wait for it to finish, then rerun", code: exitRateLimit}
			}
			if err != nil {
				return err
			}
			defer unlock()
			res, err := plan.Apply(ctx, db, api, file, p)
			var ae *plan.ApplyError
			if errors.As(err, &ae) {
				undo := "spindle undo <playlist> -o undo.json"
				if len(ae.Playlists) == 1 {
					undo = "spindle undo " + ae.Playlists[0] + " -o undo.json"
				}
				note := fmt.Sprintf("%d of %d requests were made (plan_log %d). Rerunning spindle plan apply %s resumes while the playlists are unchanged; or undo with %s",
					ae.Done, ae.Total, ae.PlanID, store.ShellQuote(file), undo)
				var rl *spotify.RateLimitError
				if errors.As(err, &rl) {
					return &cliError{err: err, fix: "spindle plan apply " + store.ShellQuote(file), note: note + "; " + rateLimitNote(rl), code: exitRateLimit}
				}
				return &cliError{err: err, fix: undo, note: note}
			}
			if err := noteRateLimit(ctx, db, api, err); err != nil {
				return planError(err)
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			verb := "Applied"
			if res.Resumed {
				verb = "Resumed and finished"
			}
			fmt.Fprintf(a.stdout, "%s plan %d (%d Spotify requests).\n", verb, res.PlanID, res.Requests)
			rows := make([][]string, len(res.Playlists))
			for i, p := range res.Playlists {
				note := ""
				if p.New {
					note = "new"
				}
				rows[i] = []string{p.ID, p.Name, strconv.Itoa(p.Tracks), p.Snapshot, note}
			}
			a.printTable([]string{"ID", "NAME", "TRACKS", "SNAPSHOT_ID", ""}, rows)
			for _, w := range res.Warnings {
				fmt.Fprintf(a.stdout, "warning: %s\n", w)
			}
			if len(res.Playlists) > 0 {
				fmt.Fprintf(a.stdout, "Undo with: spindle undo %s -o undo.json\n", res.Playlists[0].ID)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	return cmd
}

func (a *app) undoCmd() *cobra.Command {
	var to, output string
	var force bool
	cmd := &cobra.Command{
		Use:   "undo <playlist> -o <plan.json>",
		Short: "Write a plan that restores a playlist to a stored snapshot",
		Long: `Writes a plan file that restores the playlist to the snapshot before the
latest plan apply that changed it (its name and description too), or to
--to <snapshot> (an ID or a prefix of at least 6 characters; see spindle
playlist history). Review and apply it like any plan:

  spindle undo "Sunday Slow" -o undo.json
  spindle plan check undo.json && spindle plan apply undo.json

The playlist is refreshed from Spotify first. Tracks it lost are added back
(with a new added date); local files cannot be added back and are listed.
A playlist spindle created is emptied (Spotify has no delete; unfollow it in
Spotify to remove it).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if output == "" {
				return usageError(cmd, errors.New("--output is required: undo writes a plan file to review and apply"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := store.ResolvePlaylist(ctx, db, stripType("playlist", args[0]))
			if err != nil {
				return err
			}
			if err := spotifyGate(ctx, db, force, "spindle undo --force "+id+" -o "+store.ShellQuote(output)); err != nil {
				return err
			}
			api, err := a.spotifyClient()
			if err != nil {
				return err
			}
			_, err = syncer.RefreshPlaylist(ctx, db, api, id, "check")
			if err := noteRateLimit(ctx, db, api, err); err != nil {
				return err
			}
			p, info, err := plan.Undo(ctx, db, id, to)
			if err != nil {
				return planError(err)
			}
			type undoOut struct {
				*plan.UndoInfo
				Path string     `json:"path"`
				Plan *plan.Plan `json:"plan"`
			}
			if len(p.Ops) == 0 {
				if a.jsonOut {
					return a.writeJSON(undoOut{info, "", p})
				}
				fmt.Fprintf(a.stdout, "%s already matches that snapshot; nothing to undo.\n", info.Playlist)
				return nil
			}
			data, err := json.MarshalIndent(p, "", "  ")
			if err != nil {
				return err
			}
			if err := fsutil.WriteFileAtomic(output, append(data, '\n'), 0o644); err != nil {
				return withFix(err, "spindle undo "+id+" -o <path in a writable directory>", "")
			}
			if a.jsonOut {
				return a.writeJSON(undoOut{info, output, p})
			}
			fmt.Fprintf(a.stdout, "Wrote %s: %s.\n", output, p.Description)
			fmt.Fprintf(a.stdout, "  removes %d tracks, adds %d", info.Removes, info.Adds)
			if info.Reorder {
				fmt.Fprint(a.stdout, ", reorders")
			}
			if info.Rename {
				fmt.Fprint(a.stdout, ", restores the name and description")
			}
			fmt.Fprintln(a.stdout)
			for _, s := range info.Skipped {
				fmt.Fprintf(a.stdout, "  cannot restore local file %s\n", s)
			}
			fmt.Fprintf(a.stdout, "Review and apply: spindle plan check %s && spindle plan apply %s\n", store.ShellQuote(output), store.ShellQuote(output))
			return nil
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "snapshot ID (or prefix) to restore (default: before the latest plan apply)")
	cmd.Flags().StringVarP(&output, "output", "o", "", "where to write the plan (required)")
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	return cmd
}

func (a *app) auditCmd() *cobra.Command {
	var staleDays, limit int
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Find duplicate tracks in playlists, liked songs in no playlist, and stale playlists",
		Long: `Reads the local database only. Duplicates are the same track twice in one
playlist, or the same song from different releases ("Song" and "Song -
Remastered"). Stale playlists are empty, or had nothing added in
--stale-days. Fix what you find with a plan (spindle plan check --help).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if staleDays < 1 {
				return usageError(cmd, errors.New("--stale-days must be at least 1"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			res, err := store.BuildAudit(cmd.Context(), db, staleDays, limit, "Pass --limit N (0 for all), or --json.")
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			fmt.Fprintf(a.stdout, "Duplicates in playlists (%d)\n", res.Duplicates.Total)
			rows := make([][]string, len(res.Duplicates.Items))
			for i, d := range res.Duplicates.Items {
				pos := make([]string, len(d.Positions))
				for j, p := range d.Positions {
					pos[j] = strconv.Itoa(p + 1)
				}
				rows[i] = []string{d.Playlist, d.Kind, d.Artists + " - " + d.Name, strings.Join(pos, ", ")}
			}
			a.printRows([]string{"PLAYLIST", "KIND", "TRACK", "POSITIONS"}, rows, res.Duplicates.Total, res.Duplicates.Hint)

			fmt.Fprintf(a.stdout, "\nLiked songs in no playlist (%d)\n", res.Unplaylisted.Total)
			rows = make([][]string, len(res.Unplaylisted.Items))
			for i, u := range res.Unplaylisted.Items {
				rows[i] = []string{u.URI, u.Artists + " - " + u.Name, day(u.SavedAt)}
			}
			a.printRows([]string{"URI", "TRACK", "SAVED"}, rows, res.Unplaylisted.Total, res.Unplaylisted.Hint)

			fmt.Fprintf(a.stdout, "\nStale playlists (%d): empty, or nothing added in %d days\n", res.Stale.Total, staleDays)
			rows = make([][]string, len(res.Stale.Items))
			for i, s := range res.Stale.Items {
				rows[i] = []string{s.ID, s.Name, strconv.Itoa(s.Tracks), day(s.LastAdded), yesNo(s.Managed)}
			}
			a.printRows([]string{"ID", "NAME", "TRACKS", "LAST_ADDED", "MANAGED"}, rows, res.Stale.Total, res.Stale.Hint)
			return nil
		},
	}
	cmd.Flags().IntVar(&staleDays, "stale-days", 365, "a playlist is stale when nothing was added for this many days")
	addLimitFlag(cmd, &limit)
	return cmd
}
