package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) showCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <subject> | show <type> <ref>",
		Short: "Show one track, artist, album or playlist from the local library",
		Long: `<ref> can be a Spotify ID, URI or open.spotify.com URL, or a name.
Tracks and albums also accept "artist - title". A subject as used by
spindle tag and spindle note (track:<ref>, a Spotify URI or URL) can stand
alone: spindle show track:2V5VQK8qLPMZ3eyz5JQHBZ. Ambiguous names list the
candidates.`,
		Example: `  spindle show track "Bonobo - Kerala"
  spindle show artist:Khruangbin
  spindle show spotify:playlist:6aWdjOr3Bf3yLeNhHnXmV1 --limit 0`,
		// Flags are parsed by the subcommand the subject picks.
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, args []string) error {
			typ, ref, help, first := "", "", false, ""
			for _, arg := range args {
				switch {
				case arg == "-h" || arg == "--help":
					help = true
				case strings.HasPrefix(arg, "-"):
				case first == "":
					first = arg
					typ, ref = subjectType(arg)
				}
			}
			if typ == "" {
				if help || first == "" {
					return c.Help()
				}
				return usageError(c, fmt.Errorf("unknown command %q for %q: give a type (spindle show track <ref>) or a subject (track:<ref>, a Spotify URI or URL)", first, c.CommandPath()))
			}
			sub, _, err := c.Find([]string{typ})
			if err != nil || sub == c {
				return usageError(c, fmt.Errorf("spindle cannot show %s %s", article(typ), typ))
			}
			if help {
				return sub.Help()
			}
			if ref == "" {
				return &subcommandError{sub.CommandPath(), usageError(sub, fmt.Errorf("%q names no %s", first, typ))}
			}
			if err := sub.ParseFlags(args); err != nil {
				return &subcommandError{sub.CommandPath(), usageError(sub, err)}
			}
			pos := sub.Flags().Args()
			if err := sub.ValidateArgs(pos); err != nil {
				return &subcommandError{sub.CommandPath(), err}
			}
			sub.SetContext(c.Context())
			if err := sub.RunE(sub, pos); err != nil {
				return &subcommandError{sub.CommandPath(), err}
			}
			return nil
		},
	}
	cmd.AddCommand(a.showTrackCmd(), a.showArtistCmd(), a.showAlbumCmd(), a.showPlaylistCmd())
	return cmd
}

// subjectType is the type a subject argument names (track:<ref>, a Spotify
// URI or URL) and the reference in it, or "" for anything else.
func subjectType(arg string) (typ, ref string) {
	if t, r, ok := strings.Cut(arg, ":"); ok && slices.Contains(store.SubjectTypes, t) {
		return t, strings.TrimSpace(r)
	}
	if kind, _, ok := spotifyRef(arg); ok {
		return kind, arg
	}
	return "", ""
}

func article(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an"
	}
	return "a"
}

// subcommandError is an error of a subcommand one command ran itself (show
// <subject>), so fixes name the subcommand.
type subcommandError struct {
	path string
	err  error
}

func (e *subcommandError) Error() string { return e.err.Error() }
func (e *subcommandError) Unwrap() error { return e.err }

// stripType drops a "<typ>:" subject prefix from ref.
func stripType(typ, ref string) string {
	if rest, ok := strings.CutPrefix(ref, typ+":"); ok {
		return strings.TrimSpace(rest)
	}
	return ref
}

func (a *app) showAlbumCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "album <ref>",
		Short: "Show an album: artists, release, saved date, its tracks stored locally, tags and notes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := store.ResolveAlbum(ctx, db, stripType("album", args[0]))
			if err != nil {
				return err
			}
			al, err := store.GetAlbum(ctx, db, id, limit, limitHint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(al)
			}
			names := make([]string, len(al.Artists))
			for i, ar := range al.Artists {
				names[i] = ar.Name
			}
			a.printFields(
				"album", a.color.bold(al.Name),
				"id", a.color.dim(al.ID),
				"artists", strings.Join(names, ", "),
				"type", al.AlbumType,
				"released", al.ReleaseDate,
				"tracks", strconv.Itoa(al.TotalTracks),
				"saved", al.SavedAt,
				"tags", a.judgedTags(al.Tags),
			)
			a.printNotes(al.Notes)
			if al.Tracks.Total > 0 {
				fmt.Fprintln(a.stdout)
				rows := make([][]string, len(al.Tracks.Items))
				for i, t := range al.Tracks.Items {
					rows[i] = []string{t.ID, t.Name}
				}
				a.printRows([]string{"TRACK_ID", "NAME"}, rows, al.Tracks.Total, limitHint)
			}
			return nil
		},
	}
	addLimitFlag(cmd, &limit)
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
			id, err := store.ResolveTrack(ctx, db, stripType("track", args[0]))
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
				"track", a.color.bold(t.Name),
				"id", a.color.dim(t.ID),
				"artists", strings.Join(names, ", "),
				"album", t.Album.Name,
				"released", t.ReleaseDate,
				"length", duration(t.DurationMS),
				"explicit", yesNo(t.Explicit),
				"isrc", t.ISRC,
				"saved", t.SavedAt,
				"playlists", strings.Join(pls, "; "),
				"plays", plays(t),
				"affinity", strconv.FormatFloat(t.Affinity, 'f', 2, 64)+" (spindle schema track_affinity)",
				"lastfm tags", tagCounts(t.LastfmTags),
				"tags", a.judgedTags(t.Tags),
			)
			a.printNotes(t.Notes)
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
			id, err := store.ResolveArtist(ctx, db, stripType("artist", args[0]))
			if err != nil {
				return err
			}
			ar, err := store.GetArtist(ctx, db, id, limit, limitHint)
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
				"artist", a.color.bold(ar.Name),
				"id", a.color.dim(ar.ID),
				"lastfm tags", tagCounts(ar.LastfmTags),
				"genres", genres,
				"followed", yesNo(ar.Followed),
				"saved tracks", strconv.Itoa(ar.SavedTracks),
				"saved albums", strconv.Itoa(ar.SavedAlbums),
				"tags", a.judgedTags(ar.Tags),
			)
			a.printNotes(ar.Notes)
			if ar.Tracks.Total > 0 {
				fmt.Fprintln(a.stdout)
				rows := make([][]string, len(ar.Tracks.Items))
				for i, t := range ar.Tracks.Items {
					rows[i] = []string{t.ID, t.Name}
				}
				a.printRows([]string{"TRACK_ID", "NAME"}, rows, ar.Tracks.Total, limitHint)
			}
			return nil
		},
	}
	addLimitFlag(cmd, &limit)
	return cmd
}

const limitHint = "Pass --limit N (0 for all)."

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
			id, err := store.ResolvePlaylist(ctx, db, stripType("playlist", args[0]))
			if err != nil {
				return err
			}
			p, err := store.GetPlaylist(ctx, db, id, limit, limitHint)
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
				"playlist", a.color.bold(p.Name),
				"id", a.color.dim(p.ID),
				"description", p.Description,
				"flags", strings.Join(flags, ", "),
				"snapshot", a.color.dim(p.SnapshotID),
				"snapshots", strconv.Itoa(p.Snapshots),
				"removed", p.RemovedAt,
				"tags", a.judgedTags(p.Tags),
			)
			a.printNotes(p.Notes)
			fmt.Fprintln(a.stdout)
			rows := make([][]string, len(p.Tracks.Items))
			for i, e := range p.Tracks.Items {
				rows[i] = []string{strconv.Itoa(e.Position + 1), e.URI, e.Name, e.ArtistNames}
			}
			a.printRows([]string{"#", "URI", "NAME", "ARTISTS"}, rows, p.Tracks.Total, limitHint)
			return nil
		},
	}
	addLimitFlag(cmd, &limit)
	return cmd
}

func plays(t *store.TrackDetail) string {
	if t.Plays == 0 {
		return ""
	}
	return fmt.Sprintf("%d, last %s", t.Plays, localTime(t.LastPlayed))
}

// judgedTags renders tags recorded with spindle tag, with their kinds.
func tagCounts(tags []store.TagCount) string {
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = fmt.Sprintf("%s (%d)", t.Name, t.Count)
	}
	return strings.Join(out, ", ")
}

func (a *app) judgedTags(tags []store.CurrentTag) string {
	parts := make([]string, len(tags))
	for i, t := range tags {
		parts[i] = kindStyle(a.color, t.Kind)(t.Tag) + a.color.dim(" ("+t.Kind+")")
	}
	return strings.Join(parts, ", ")
}

func (a *app) printNotes(notes []store.Note) {
	for _, n := range notes {
		fmt.Fprintf(a.stdout, "%s %s\n", a.color.yellow("note "+localDate(n.CreatedAt)+":"), oneLine(n.Text))
	}
}
