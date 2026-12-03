package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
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
      {"op": "create", "name": "Late Night Soul", "description": "slow, warm", "tracks": ["spotify:track:6Ga9n1uOhK1T1F1oTeNFMw"]},
      {"op": "add", "playlist": "Sunday Slow", "tracks": ["spotify:track:..."], "position": 0},
      {"op": "remove", "playlist": "6aWdjOr3Bf3yLeNhHnXmV1", "tracks": ["spotify:track:..."]},
      {"op": "reorder", "playlist": "Sunday Slow", "tracks": ["<every entry, in the new order>"]},
      {"op": "set", "playlist": "Road Trip", "tracks": ["<exactly the entries it should have, in order>"]},
      {"op": "rename", "playlist": "Sunday Slow", "name": "Sunday Morning", "description": "..."},
      {"op": "delete", "playlist": "old tabs"},
      {"op": "restore", "playlist": "74mtZ0UbmgxRa3cpNV2Bnn", "public": true}
    ]
  }

Ops run in order, each against the playlist as the earlier ops left it.
- playlist: an ID, URI or URL, or the exact name of a managed playlist (or
  of one an earlier op creates or renames). Only managed playlists change;
  opting one in (spindle playlist manage) is the user's decision.
- tracks: Spotify URIs (spotify:track:...) or open.spotify.com URLs; spindle
  resolve, find --json and top tracks --json give them.
- create: name, optional description, public (default private) and tracks.
  The new playlist is managed.
- add: appends, or inserts at position (0 is the top). A track already in
  the playlist is refused unless "allow_duplicates": true.
- remove: takes out every copy of each track; a track the playlist has more
  than once needs "all_copies": true.
- reorder: lists every entry of the playlist exactly once, in the new order.
  spindle moves ranges of tracks, so each keeps its added date.
- set: makes the playlist exactly these entries, in this order: it removes
  what is not listed (every copy of a track listed fewer times than the
  playlist has it), appends what is missing, then reorders. To deduplicate,
  set the playlist's entries with each track once; a re-added copy gets a
  new added date.
- rename: a new name, description, or both.
- delete: removes playlists from your library, as deleting them in the
  Spotify app does: "playlist" for one, or "playlists": [...] for many.
  Deletes go to Spotify 40 to a request, so list them in one op. Spotify
  has no real delete: the playlist keeps existing with its visibility (a
  public one still opens from its link) and can be brought back (restore,
  spindle undo, or Recover playlists in your Spotify account settings for
  90 days). Later ops cannot change it; a plan cannot delete a playlist it
  creates.
- restore: adds a deleted playlist back to your library, by ID, with its
  tracks and visibility; "public": true also makes it public.`

func (a *app) playlistCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "playlist",
		Short: "List your playlists and opt them in to plan changes",
		Long: `spindle changes only managed playlists, and only through plan files
(spindle plan check, then spindle plan apply). spindle stores each
playlist's current contents; every plan apply records the playlists as they
were before it, so its changes can be undone (spindle undo).`,
	}
	cmd.AddCommand(a.playlistLsCmd(), a.playlistManageCmd(true), a.playlistManageCmd(false))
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
				rows[i] = []string{p.ID, p.Name, strconv.Itoa(p.Tracks), yesNo(p.Managed), public, day(p.LastAdded)}
			}
			a.printRows([]string{"ID", "NAME", "TRACKS", "MANAGED", "PUBLIC", "LAST_ADDED"}, rows, res.Total, narrowHint)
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

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// resolvePlaylists resolves playlist references by ID or exact name,
// reporting every bad one.
func resolvePlaylists(cmd *cobra.Command, db *store.DB, refs []string) ([]string, error) {
	var ids []string
	var problems []problem
	var first error
	for i, r := range refs {
		id, err := store.ResolvePlaylistExact(cmd.Context(), db, stripType("playlist", r))
		if err != nil {
			var nf *store.NotFoundError
			if errors.As(err, &nf) && !nf.ByID {
				err = &cliError{err: fmt.Errorf("you have no playlist named exactly %q", nf.Query), fix: "spindle playlist ls", code: exitNotFound}
			}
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
		Long: short + `. <playlist> is an ID, URI, URL or exact name (spindle
playlist ls). Only your own playlists are stored; a playlist needs synced
items first. Agents: managing a playlist is the user's decision; ask first.`,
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
					name := a.color.bold(info.Name) + " " + a.color.dim("("+id+")")
					if changed {
						fmt.Fprintf(a.stdout, "%s is now %s.\n", name, state)
					} else {
						fmt.Fprintf(a.stdout, "%s was already %s.\n", name, state)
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

// spotifyGate refuses to call Spotify while it asked spindle to back off,
// unless force is set.
func spotifyGate(ctx context.Context, db *store.DB, force bool, fix string, buckets ...string) error {
	b, ok, err := syncer.BackedOff(ctx, db, buckets...)
	if err != nil || !ok || force {
		return err
	}
	return &cliError{err: fmt.Errorf("not calling Spotify until %s (%s)", b.Until.Local().Format("2006-01-02 15:04"), b.Reason),
		fix: fix, note: "Spotify asked spindle to back off; --force ignores that and may spend more quota", code: exitRateLimit}
}

// noteRateLimit records a Spotify back-off from err, if it is one, and ends
// the recorded back-offs that the requests Spotify answered show to be over,
// whether or not the command succeeded.
func noteRateLimit(ctx context.Context, db *store.DB, api *spotify.Client, err error) error {
	var rl *spotify.RateLimitError
	if errors.As(err, &rl) {
		err = errors.Join(err, syncer.RecordRateLimit(ctx, db, rl))
	}
	if cerr := syncer.EndBackoffs(ctx, db, api, err); cerr != nil {
		return errors.Join(err, cerr)
	}
	return err
}

// planBuckets lists the quota buckets applying p uses: library too when it
// deletes or restores a playlist.
func planBuckets(p *plan.Plan) []string {
	buckets := []string{spotify.BucketPlaylists}
	if slices.ContainsFunc(p.Ops, func(o plan.Op) bool { return o.Op == "delete" || o.Op == "restore" }) {
		buckets = append(buckets, spotify.BucketLibrary)
	}
	return buckets
}

func readPlanFile(cmd *cobra.Command, file string) (*plan.Plan, error) {
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(file)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &cliError{err: err, fix: "spindle plan check --help", note: "no such plan file; the help shows the format", code: exitNotFound}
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
		return &batchError{msg: fmt.Sprintf("the plan has %s; nothing was changed", plural(len(probs), "problem", "problems")), problems: probs, fix: fix,
			note: "fix the plan file and check it again", code: exitUsage}
	case errors.As(err, &se):
		code := 0
		var nf *store.NotFoundError
		var amb *store.AmbiguousError
		var inv *store.InvalidError
		switch {
		case errors.As(se.Err, &nf), errors.As(se.Err, &amb):
			code = exitNotFound
		case errors.As(se.Err, &inv):
			code = exitUsage
		case errors.Is(se.Err, plan.ErrStaleRead), errors.Is(se.Err, plan.ErrBackedOff):
			code = exitRateLimit
		}
		return &cliError{err: se, fix: se.Fix, note: se.Note, code: code}
	}
	return err
}

func (a *app) planCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Check and apply playlist plan files (the only way spindle changes playlists)",
		Long:  "Write a plan file, run spindle plan check to see the diff, then spindle plan apply.\n\n" + planHelp,
	}
	cmd.AddCommand(a.planCheckCmd(), a.planApplyCmd(), a.planLogCmd())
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
			if err := spotifyGate(ctx, db, force, "spindle plan check --force "+store.ShellQuote(args[0]), spotify.BucketPlaylists); err != nil {
				return err
			}
			api, err := a.spotifyClient()
			if err != nil {
				return err
			}
			res, err := plan.Check(ctx, db, api, args[0], p, plan.CheckOptions{Force: force})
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
	s := a.color
	head := s.bold("Plan "+res.File) + s.dim(" ("+res.Hash[:12]+")")
	if res.Description != "" {
		head += ": " + res.Description
	}
	fmt.Fprintln(a.stdout, head)
	entries := func(sign string, es []plan.Entry, color func(string) string) {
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
			fmt.Fprintf(a.stdout, "  %s %s  %s\n", color(sign), s.dim(fmt.Sprintf("%3d", e.Position+1)), color(label))
		}
		if len(shown) < len(es) {
			fmt.Fprintln(a.stdout, s.dim(fmt.Sprintf("    and %d more (--limit 0 shows all)", len(es)-len(shown))))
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
			fmt.Fprintf(a.stdout, "%s  %s\n", s.bold(pc.Name), s.cyan("(new, "+vis+")"))
		case pc.Deleted:
			fmt.Fprintf(a.stdout, "%s  %s  %s\n", s.bold(pc.Name), s.dim(pc.ID), s.red("(deleted: removed from your library)"))
		case pc.Restored:
			label := "(restored to your library)"
			if pc.Public != nil {
				label = "(restored to your library, private)"
				if *pc.Public {
					label = "(restored to your library, public)"
				}
			}
			fmt.Fprintf(a.stdout, "%s  %s  %s\n", s.bold(pc.Name), s.dim(pc.ID), s.cyan(label))
		default:
			fmt.Fprintf(a.stdout, "%s  %s\n", s.bold(pc.Name), s.dim(pc.ID))
		}
		if pc.RenamedFrom != "" {
			fmt.Fprintf(a.stdout, "  %s %q\n", s.yellow("renamed from"), pc.RenamedFrom)
		}
		if pc.Description != nil {
			fmt.Fprintf(a.stdout, "  %s %q\n", s.yellow("description:"), *pc.Description)
		}
		// Deletes and restores go to Spotify together and count only in
		// the total.
		if (pc.Deleted || pc.Restored) && len(pc.Added)+len(pc.Removed)+pc.Moves == 0 {
			line := "  keeps its " + plural(pc.After, "track", "tracks")
			if pc.Requests > 0 {
				line += "; " + plural(pc.Requests, "request", "requests")
			}
			fmt.Fprintln(a.stdout, s.dim(line))
			continue
		}
		summary := fmt.Sprintf("  %d -> %s: %d added, %d removed", pc.Before, plural(pc.After, "track", "tracks"), len(pc.Added), len(pc.Removed))
		if pc.Moves > 0 {
			summary += ", reordered with " + plural(pc.Moves, "move", "moves")
		}
		fmt.Fprintln(a.stdout, s.dim(summary+"; "+plural(pc.Requests, "request", "requests")))
		entries("+", pc.Added, s.green)
		entries("-", pc.Removed, s.red)
	}
	fmt.Fprintln(a.stdout)
	for _, w := range res.Warnings {
		a.warn("%s", w)
	}
	fmt.Fprintf(a.stdout, "%s. Once the user agrees, apply with: %s\n",
		plural(res.Requests, "Spotify request", "Spotify requests"), s.command("spindle plan apply "+store.ShellQuote(res.File)))
}

func (a *app) planApplyCmd() *cobra.Command {
	var force, resendCreate bool
	cmd := &cobra.Command{
		Use:   "apply <plan.json>",
		Short: "Apply a checked plan to Spotify",
		Long: `Runs the Spotify requests the plan's latest check showed, after confirming
each playlist still has the entries that check saw (otherwise check again).
The plan file must be the one checked (formatting aside). Afterwards each
changed playlist is read back and stored; the apply keeps the playlists as
they were before it, so spindle undo can restore them. If the apply stops part way (rate limit, error, Ctrl-C),
rerunning plan apply resumes it: it works out from the playlists whether
the last request went through, and refuses if they changed otherwise. A
create that may have gone through is matched to a new, empty playlist of
yours with its name and description; if none shows up, it stops, and
--resend-create sends the create again (use it only when the playlist surely
was not made; otherwise you get a duplicate to delete).`,
		Example: `  spindle plan check plans/late-night.json   (review the diff)
  spindle plan apply plans/late-night.json`,
		Args: cobra.ExactArgs(1),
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
			if err := spotifyGate(ctx, db, force, "spindle plan apply --force "+store.ShellQuote(file), planBuckets(p)...); err != nil {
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
			res, err := plan.Apply(ctx, db, api, file, p, plan.ApplyOptions{ResendCreate: resendCreate})
			var ae *plan.ApplyError
			if errors.As(err, &ae) {
				// Apply recorded any rate limit itself; the requests Spotify
				// answered before it stopped still end back-offs (even after
				// an interrupt).
				if cerr := syncer.EndBackoffs(context.WithoutCancel(ctx), db, api, err); cerr != nil {
					err = errors.Join(err, cerr)
				}
				resume := "spindle plan apply " + store.ShellQuote(file)
				note := fmt.Sprintf("%d of %d requests were made (plan %d). Rerunning %s resumes, working out whether the last request went through; to roll back instead: spindle undo --plan %d -o undo.json",
					ae.Done, ae.Total, ae.PlanID, resume, ae.PlanID)
				var rl *spotify.RateLimitError
				if errors.As(err, &rl) {
					return &cliError{err: err, fix: resume, note: note + "; " + rateLimitNote(rl), code: exitRateLimit}
				}
				if cause := explain(ae.Err, cmd.CommandPath()); cause.Code == exitAuth {
					return &cliError{err: err, fix: cause.Fix, note: strings.TrimSuffix(cause.Note, ".") + ". Then: " + note, code: exitAuth}
				}
				return &cliError{err: err, fix: resume, note: note}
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
			fmt.Fprintf(a.stdout, "%s plan %d %s\n", a.color.green(verb), res.PlanID, a.color.dim("("+plural(res.Requests, "Spotify request", "Spotify requests")+")"))
			rows := make([][]string, len(res.Playlists))
			for i, p := range res.Playlists {
				note := ""
				switch {
				case p.New:
					note = "new"
				case p.Removed:
					note = "deleted"
				case !p.Changed:
					note = "unchanged"
				}
				rows[i] = []string{p.ID, p.Name, strconv.Itoa(p.Tracks), p.Snapshot, note}
			}
			a.printTable([]string{"ID", "NAME", "TRACKS", "SNAPSHOT_ID", ""}, rows)
			for _, w := range res.Warnings {
				a.warn("%s", w)
			}
			if res.Requests > 0 {
				fmt.Fprintf(a.stdout, "Undo with: %s\n", a.color.command(fmt.Sprintf("spindle undo --plan %d -o undo.json", res.PlanID)))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	cmd.Flags().BoolVar(&resendCreate, "resend-create", false, "when resuming, send again a create whose outcome is unknown and whose playlist cannot be found")
	return cmd
}

func (a *app) planLogCmd() *cobra.Command {
	var applies bool
	var limit int
	cmd := &cobra.Command{
		Use:   "log",
		Short: "List plan checks and applies, newest first (find a stopped apply, or a plan ID for undo --plan)",
		Long: `Lists recorded plan checks and applies with their status: ok, running or
partial (an apply that stopped; rerunning plan apply on its file resumes
it), and how many of their Spotify requests were made.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			res, err := store.ListPlanLog(cmd.Context(), db, applies, limit, limitHint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			rows := make([][]string, len(res.Items))
			for i, e := range res.Items {
				rows[i] = []string{strconv.FormatInt(e.ID, 10), e.Action, e.Status, fmt.Sprintf("%d/%d", e.Done, e.Total), localTime(e.CreatedAt), e.File, e.Description}
			}
			a.printRows([]string{"ID", "ACTION", "STATUS", "REQUESTS", "WHEN", "FILE", "DESCRIPTION"}, rows, res.Total, limitHint)
			for _, e := range res.Items {
				if e.Resumable {
					fmt.Fprintf(a.stdout, "%s (%s); resume with: %s\n", a.color.yellow(fmt.Sprintf("Plan %d stopped", e.ID)), e.Error, a.color.command("spindle plan apply "+store.ShellQuote(e.File)))
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&applies, "applies", false, "only applies")
	addLimitFlag(cmd, &limit)
	return cmd
}

func (a *app) undoCmd() *cobra.Command {
	var output string
	var planID int64
	var force bool
	cmd := &cobra.Command{
		Use:   "undo [<playlist>] -o <plan.json>",
		Short: "Write a plan that restores a playlist, or every playlist a plan apply changed",
		Long: `Writes a plan file that restores a playlist to how it was before the
latest plan apply that changed it (name and description too), from the
track list that apply recorded. With --plan <id> (spindle plan log
--applies) it restores every playlist that apply changed to how it was
before it; changes later applies made to those playlists are undone too,
and listed. Review and apply it like any plan:

  spindle undo "Sunday Slow" -o undo.json
  spindle plan check undo.json      (review the diff)
  spindle plan apply undo.json

The playlists are refreshed from Spotify first. Tracks they lost are added
back (with a new added date); local files cannot be added back and are
listed. A playlist the apply created is deleted; one it deleted is restored
to your library first.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			// --plan 0 is a plan ID like any other (there is none), not "absent".
			byPlan := cmd.Flags().Changed("plan")
			switch {
			case output == "":
				return usageError(cmd, errors.New("--output is required: undo writes a plan file to review and apply"))
			case output == "-":
				return usageError(cmd, errors.New("-o - is not supported: undo writes a plan file to check and then apply"))
			case len(args) == 0 && !byPlan:
				return usageError(cmd, errors.New("name what to undo: spindle undo <playlist> -o <plan.json>, or spindle undo --plan <apply id> -o <plan.json>"))
			case len(args) == 1 && byPlan:
				return usageError(cmd, errors.New("give a playlist or --plan <apply id>, not both: spindle undo <playlist> -o <plan.json>, or spindle undo --plan <apply id> -o <plan.json>"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			var ids []string
			retry := "spindle undo --force --plan " + strconv.FormatInt(planID, 10) + " -o " + store.ShellQuote(output)
			if byPlan {
				if ids, err = plan.AppliedPlaylists(ctx, db, planID); err != nil {
					return planError(err)
				}
			} else {
				id, err := store.ResolvePlaylist(ctx, db, stripType("playlist", args[0]))
				if err != nil {
					return err
				}
				ids = []string{id}
				retry = "spindle undo --force " + id + " -o " + store.ShellQuote(output)
			}
			if err := spotifyGate(ctx, db, force, retry, spotify.BucketPlaylists); err != nil {
				return err
			}
			api, err := a.spotifyClient()
			if err != nil {
				return err
			}
			_, err = syncer.RefreshPlaylists(ctx, db, api, ids)
			if err := noteRateLimit(ctx, db, api, err); err != nil {
				return err
			}
			var p *plan.Plan
			var infos []plan.UndoInfo
			if byPlan {
				p, infos, err = plan.UndoApply(ctx, db, planID)
			} else {
				p, infos, err = plan.Undo(ctx, db, ids[0])
			}
			if err != nil {
				return planError(err)
			}
			data, err := json.MarshalIndent(p, "", "  ")
			if err != nil {
				return err
			}
			if err := fsutil.WriteFileAtomic(output, append(data, '\n'), 0o644); err != nil {
				return withFix(err, "spindle undo -o <path in a writable directory>", "")
			}
			if a.jsonOut {
				return a.writeJSON(struct {
					Path      string          `json:"path"`
					Plan      *plan.Plan      `json:"plan"`
					Playlists []plan.UndoInfo `json:"playlists"`
				}{output, p, infos})
			}
			fmt.Fprintf(a.stdout, "Wrote %s: %s.\n", a.color.bold(output), p.Description)
			for _, u := range infos {
				var parts []string
				if u.Removes > 0 {
					parts = append(parts, "removes "+plural(u.Removes, "track", "tracks"))
				}
				if u.Adds > 0 {
					parts = append(parts, "adds "+plural(u.Adds, "track", "tracks"))
				}
				if u.Reorder {
					parts = append(parts, "reorders")
				}
				if u.Restore {
					parts = append([]string{"restores it to your library"}, parts...)
				}
				if u.Rename {
					parts = append(parts, "restores the name and description")
				}
				if u.Delete {
					parts = append(parts, "deletes it")
				}
				if len(parts) == 0 {
					parts = append(parts, "already as it was")
				}
				fmt.Fprintf(a.stdout, "  %s: %s\n", a.color.bold(u.Playlist), strings.Join(parts, ", "))
				if len(u.Later) > 0 {
					later := make([]string, len(u.Later))
					for i, id := range u.Later {
						later[i] = strconv.FormatInt(id, 10)
					}
					fmt.Fprintf(a.stdout, "    %s %s\n", a.color.yellow("also undoes what later applies changed:"), strings.Join(later, ", "))
				}
				for _, s := range u.Skipped {
					fmt.Fprintf(a.stdout, "    %s %s\n", a.color.yellow("cannot restore local file"), s)
				}
				for _, s := range u.KeptCopies {
					fmt.Fprintf(a.stdout, "    %s %s (removing one would remove them all)\n", a.color.yellow("keeps extra copies of local file"), s)
				}
			}
			fmt.Fprintf(a.stdout, "Review it with: %s\n", a.color.command("spindle plan check "+store.ShellQuote(output)))
			return nil
		},
	}
	cmd.Flags().Int64Var(&planID, "plan", 0, "restore every playlist this plan apply changed (IDs from spindle plan log)")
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
--stale-days. Fix what you find with a plan (spindle plan check --help):
a set op listing a playlist's entries with each track once removes its
duplicates.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if staleDays < 1 {
				return usageError(cmd, errors.New("--stale-days must be at least 1"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			res, err := store.BuildAudit(cmd.Context(), db, staleDays, limit, "Pass --limit N (0 for all).")
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			fmt.Fprintln(a.stdout, a.sectionTitle("Duplicates in playlists", res.Duplicates.Total, ""))
			rows := make([][]string, len(res.Duplicates.Items))
			for i, d := range res.Duplicates.Items {
				pos := make([]string, len(d.Positions))
				for j, p := range d.Positions {
					pos[j] = strconv.Itoa(p + 1)
				}
				rows[i] = []string{d.Playlist, d.Kind, d.Artists + " - " + d.Name, strings.Join(pos, ", ")}
			}
			a.printRows([]string{"PLAYLIST", "KIND", "TRACK", "POSITIONS"}, rows, res.Duplicates.Total, res.Duplicates.Hint)
			if res.Duplicates.Total > 0 {
				fmt.Fprintln(a.stdout, a.color.dim("To keep one copy, a plan's set op lists the playlist's entries with each track once (spindle plan check --help)."))
			}

			fmt.Fprintln(a.stdout, "\n"+a.sectionTitle("Liked songs in no playlist", res.Unplaylisted.Total, ""))
			rows = make([][]string, len(res.Unplaylisted.Items))
			for i, u := range res.Unplaylisted.Items {
				rows[i] = []string{u.URI, u.Artists + " - " + u.Name, day(u.SavedAt)}
			}
			a.printRows([]string{"URI", "TRACK", "SAVED"}, rows, res.Unplaylisted.Total, res.Unplaylisted.Hint)

			fmt.Fprintln(a.stdout, "\n"+a.sectionTitle("Stale playlists", res.Stale.Total, fmt.Sprintf("empty, or nothing added in %d days", staleDays)))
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
