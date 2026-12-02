package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) showCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show one track, artist or playlist from the local library",
		Long: `<ref> can be a Spotify ID, URI or open.spotify.com URL, or a name.
Tracks also accept "artist - title". Ambiguous names list the candidates.`,
	}
	cmd.AddCommand(a.showTrackCmd(), a.showArtistCmd(), a.showPlaylistCmd())
	return cmd
}

func (a *app) showTrackCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "track <ref>",
		Short: "Show a track: artists, album, saved date, playlists",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := store.ResolveTrack(ctx, db, args[0])
			if err != nil {
				return err
			}
			t, err := store.GetTrack(ctx, db, id)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(t)
			}
			names := make([]string, len(t.Artists))
			for i, ar := range t.Artists {
				names[i] = ar.Name
			}
			pls := make([]string, len(t.Playlists))
			for i, p := range t.Playlists {
				pls[i] = fmt.Sprintf("%s (#%d)", p.Name, p.Position+1)
			}
			a.printFields(
				"track", t.Name,
				"id", t.ID,
				"artists", strings.Join(names, ", "),
				"album", t.Album.Name,
				"released", t.ReleaseDate,
				"length", duration(t.DurationMS),
				"explicit", yesNo(t.Explicit),
				"isrc", t.ISRC,
				"saved", t.SavedAt,
				"playlists", strings.Join(pls, "; "),
			)
			return nil
		},
	}
}

func (a *app) showArtistCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "artist <ref>",
		Short: "Show an artist: genres, follow status, tracks in your library",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := store.ResolveArtist(ctx, db, args[0])
			if err != nil {
				return err
			}
			ar, err := store.GetArtist(ctx, db, id, limitOrAll(limit))
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(ar)
			}
			genres := strings.Join(ar.Genres, ", ")
			if genres == "" {
				genres = "(none from Spotify)"
			}
			a.printFields(
				"artist", ar.Name,
				"id", ar.ID,
				"genres", genres,
				"followed", yesNo(ar.Followed),
				"saved tracks", strconv.Itoa(ar.SavedTracks),
				"saved albums", strconv.Itoa(ar.SavedAlbums),
			)
			if len(ar.Tracks) > 0 {
				fmt.Fprintln(a.stdout)
				rows := make([][]string, len(ar.Tracks))
				for i, t := range ar.Tracks {
					rows[i] = []string{t.ID, t.Name}
				}
				return a.printList([]string{"TRACK_ID", "NAME"}, rows, ar.Tracks, ar.TrackCount, "Pass --limit N (0 for all).")
			}
			return nil
		},
	}
	addLimitFlag(cmd, &limit)
	return cmd
}

func limitOrAll(limit int) int {
	if limit <= 0 {
		return -1
	}
	return limit
}

func (a *app) showPlaylistCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "playlist <ref>",
		Short: "Show a playlist and its current items",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := store.ResolvePlaylist(ctx, db, args[0])
			if err != nil {
				return err
			}
			p, err := store.GetPlaylist(ctx, db, id, limit)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(p)
			}
			flags := []string{}
			if p.Managed {
				flags = append(flags, "managed")
			}
			if p.CreatedBySpindle {
				flags = append(flags, "created by spindle")
			}
			if p.Collaborative {
				flags = append(flags, "collaborative")
			}
			if p.Public != nil && *p.Public {
				flags = append(flags, "public")
			}
			a.printFields(
				"playlist", p.Name,
				"id", p.ID,
				"description", p.Description,
				"flags", strings.Join(flags, ", "),
				"snapshot", p.SnapshotID,
				"snapshots", strconv.Itoa(p.Snapshots),
				"removed", p.RemovedAt,
			)
			fmt.Fprintln(a.stdout)
			rows := make([][]string, len(p.Items))
			for i, e := range p.Items {
				id := e.TrackID
				if id == "" {
					id = e.URI
				}
				rows[i] = []string{strconv.Itoa(e.Position + 1), id, e.Name, e.Artists}
			}
			return a.printList([]string{"#", "TRACK_ID", "NAME", "ARTISTS"}, rows, p.Items, p.Total, "Pass --limit N (0 for all).")
		},
	}
	addLimitFlag(cmd, &limit)
	return cmd
}
