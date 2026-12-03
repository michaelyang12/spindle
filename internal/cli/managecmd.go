package cli

import (
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// managedPlaylist is one playlist argument resolved.
type managedPlaylist struct {
	index int
	id    string
	match *contract.MatchResult
}

// resolvePlaylists resolves playlist arguments by ID, URI, URL or exact
// name through q, once per distinct playlist, or returns an error listing
// every argument that did not resolve.
func resolvePlaylists(cmd *cobra.Command, q store.Querier, refs []string) ([]managedPlaylist, error) {
	var out []managedPlaylist
	var problems []problem
	var first error
	for i, r := range refs {
		id, m, err := store.Lookup(cmd.Context(), q, "playlist", stripType("playlist", r), "")
		if err != nil {
			var nf *store.NotFoundError
			if errors.As(err, &nf) && !nf.ByID {
				err = &cliError{err: relabel(fmt.Sprintf("you have no playlist named exactly %q", nf.Query), err), fix: "spindle playlist ls"}
			}
			if first == nil {
				first = err
			}
			problems = append(problems, newProblem(contract.ArgLocation(i), err))
			continue
		}
		if !slices.ContainsFunc(out, func(p managedPlaylist) bool { return p.id == id }) {
			out = append(out, managedPlaylist{index: i, id: id, match: m})
		}
	}
	switch {
	case len(problems) == 0:
		return out, nil
	case len(refs) == 1:
		return nil, first
	}
	return nil, &batchError{msg: fmt.Sprintf("%d of %d playlists not found; nothing changed", len(problems), len(refs)),
		problems: problems, fix: "spindle playlist ls"}
}

// manageData is the data of urn:spindle:playlist.manage:2.
type manageData struct {
	Command string         `json:"command"`
	Managed bool           `json:"managed"`
	Results []manageResult `json:"results"`
	Counts  manageCounts   `json:"counts"`
}

type manageResult struct {
	Index         int                   `json:"index"`
	Location      *contract.Location    `json:"location"`
	Playlist      contract.PlaylistRef  `json:"playlist"`
	Match         *contract.MatchResult `json:"match"`
	Changed       bool                  `json:"changed"`
	Collaborative bool                  `json:"collaborative"`
}

type manageCounts struct {
	PlaylistCount int `json:"playlist_count"`
	ChangedCount  int `json:"changed_count"`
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
items first. Every playlist changes in one transaction, or none does.
Agents: managing a playlist is the user's decision; ask first.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			var pls []managedPlaylist
			changed, err := store.SetManaged(cmd.Context(), db, manage, func(q store.Querier) ([]string, error) {
				if pls, err = resolvePlaylists(cmd, q, args); err != nil {
					return nil, err
				}
				ids := make([]string, len(pls))
				for i, p := range pls {
					ids[i] = p.id
				}
				return ids, nil
			})
			if err != nil {
				var nf *store.NotFoundError
				var ce *cliError
				var be *batchError
				if errors.As(err, &nf) || errors.As(err, &ce) || errors.As(err, &be) {
					return err
				}
				return withFix(err, "spindle sync --only playlists", "")
			}
			d := manageData{Command: "playlist " + use, Managed: manage, Results: make([]manageResult, len(pls))}
			for i, p := range pls {
				ref, err := store.PlaylistRefOf(cmd.Context(), db, p.id)
				if err != nil {
					return err
				}
				info, err := store.GetPlaylistInfo(cmd.Context(), db, p.id)
				if err != nil {
					return err
				}
				d.Results[i] = manageResult{Index: p.index, Location: contract.ArgLocation(p.index), Playlist: ref, Match: p.match,
					Changed: changed[i], Collaborative: info.Collaborative}
				if changed[i] {
					d.Counts.ChangedCount++
				}
			}
			d.Counts.PlaylistCount = len(d.Results)
			if a.jsonOut {
				return a.writeDoc("playlist.manage", d, nil)
			}
			state := map[bool]string{true: "managed", false: "not managed"}[manage]
			for _, r := range d.Results {
				name := a.color.bold(r.Playlist.Name) + " " + a.color.dim("("+r.Playlist.ID+")")
				if r.Changed {
					fmt.Fprintf(a.stdout, "%s is now %s.\n", name, state)
				} else {
					fmt.Fprintf(a.stdout, "%s was already %s.\n", name, state)
				}
				if manage && r.Changed && r.Collaborative {
					fmt.Fprintln(a.stdout, "  It is collaborative: others can change it too; plan apply refuses if it changed since plan check.")
				}
			}
			return nil
		},
	}
}
