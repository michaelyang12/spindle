package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// showSpec is one show subcommand: how it finds its subject, reads it and
// prints it as text.
type showSpec[T any] struct {
	typ, short, list string
	resolve          func(context.Context, store.Querier, string) (string, error)
	read             func(context.Context, store.Querier, string, int, int) (*T, error)
	print            func(*T)
}

// showCommand builds a show subcommand: --limit and --offset page its main
// list (spec.list); --json writes urn:spindle:show.<typ>:2.
func showCommand[T any](a *app, spec showSpec[T]) *cobra.Command {
	var limit, offset int
	cmd := &cobra.Command{
		Use:   spec.typ + " <ref>",
		Short: spec.short,
		Long:  fmt.Sprintf("Local: never calls Spotify. --limit and --offset page the %s; tags and notes are always complete.", spec.list),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkPage(cmd, limit, offset); err != nil {
				return err
			}
			ctx := cmd.Context()
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			id, err := spec.resolve(ctx, db, stripType(spec.typ, args[0]))
			if err != nil {
				return err
			}
			d, err := spec.read(ctx, db, id, limit, offset)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("show."+spec.typ, d, nil)
			}
			spec.print(d)
			return nil
		},
	}
	addPageFlags(cmd, &limit, &offset, defaultLimit)
	return cmd
}

func (a *app) showTrackCmd() *cobra.Command {
	return showCommand(a, showSpec[contract.TrackDetail]{
		typ: "track", short: "Show a track: artists, album, saved date, plays, affinity, playlists", list: "playlists the track is in",
		resolve: store.ResolveTrack, read: store.ShowTrack, print: a.printTrack,
	})
}

func (a *app) showArtistCmd() *cobra.Command {
	return showCommand(a, showSpec[contract.ArtistDetail]{
		typ: "artist", short: "Show an artist: genres, follow status, tracks in your library", list: "artist's tracks",
		resolve: store.ResolveArtist, read: store.ShowArtist, print: a.printArtist,
	})
}

func (a *app) showAlbumCmd() *cobra.Command {
	return showCommand(a, showSpec[contract.AlbumDetail]{
		typ: "album", short: "Show an album: artists, release, saved date, its tracks stored locally, tags and notes", list: "album's tracks",
		resolve: store.ResolveAlbum, read: store.ShowAlbum, print: a.printAlbum,
	})
}

func (a *app) showPlaylistCmd() *cobra.Command {
	return showCommand(a, showSpec[contract.PlaylistDetail]{
		typ: "playlist", short: "Show a playlist and its current items", list: "playlist's entries",
		resolve: store.ResolvePlaylist, read: store.ShowPlaylist, print: a.printPlaylist,
	})
}

const limitHint = "Pass --limit N (0 for all)."

func (a *app) printTrack(t *contract.TrackDetail) {
	pls := make([]string, len(t.Playlists.Items))
	for i, p := range t.Playlists.Items {
		pls[i] = fmt.Sprintf("%s (#%d)", p.Playlist.Name, p.Position+1)
	}
	if more := moreNote(t.Playlists); more != "" {
		pls = append(pls, more)
	}
	album, released, length := "", "", ""
	if t.Album != nil {
		album = t.Album.Name
	}
	if t.Release != nil {
		released = t.Release.Date
	}
	if t.DurationMS != nil {
		length = duration(*t.DurationMS)
	}
	a.printFields(
		"track", a.color.bold(t.Name),
		"id", a.color.dim(t.ID),
		"artists", artistNames(t.Artists),
		"album", album,
		"released", released,
		"length", length,
		"explicit", yesNo(t.Explicit),
		"isrc", deref(t.ISRC),
		"saved", deref(t.SavedAt),
		"playlists", strings.Join(pls, "; "),
		"plays", plays(t),
		"affinity", strconv.FormatFloat(t.Affinity.Score, 'f', 2, 64)+" (spindle schema track_affinity)",
		"tags", a.judgedTags(t.Tags),
	)
	a.printNotes(t.Notes.Items)
}

func (a *app) printArtist(ar *contract.ArtistDetail) {
	genres := strings.Join(ar.Genres, ", ")
	if genres == "" {
		genres = "(none from Spotify)"
	}
	a.printFields(
		"artist", a.color.bold(ar.Name),
		"id", a.color.dim(ar.ID),
		"genres", genres,
		"followed", yesNo(ar.Followed),
		"saved tracks", strconv.Itoa(ar.SavedTrackCount),
		"saved albums", strconv.Itoa(ar.SavedAlbumCount),
		"tags", a.judgedTags(ar.Tags),
	)
	a.printNotes(ar.Notes.Items)
	if ar.Tracks.Total > 0 {
		fmt.Fprintln(a.stdout)
		rows := make([][]string, len(ar.Tracks.Items))
		for i, t := range ar.Tracks.Items {
			rows[i] = []string{t.Track.ID, t.Track.Name}
		}
		printPage(a, []string{"TRACK_ID", "NAME"}, rows, ar.Tracks)
	}
}

func (a *app) printAlbum(al *contract.AlbumDetail) {
	typ, released, total := "", "", ""
	if al.AlbumType != nil {
		typ = *al.AlbumType
	}
	if al.Release != nil {
		released = al.Release.Date
	}
	if al.TotalTrackCount != nil {
		total = strconv.Itoa(*al.TotalTrackCount)
	}
	a.printFields(
		"album", a.color.bold(al.Name),
		"id", a.color.dim(al.ID),
		"artists", artistNames(al.Artists),
		"type", typ,
		"released", released,
		"tracks", total,
		"saved", deref(al.SavedAt),
		"tags", a.judgedTags(al.Tags),
	)
	a.printNotes(al.Notes.Items)
	if al.Tracks.Total > 0 {
		fmt.Fprintln(a.stdout)
		rows := make([][]string, len(al.Tracks.Items))
		for i, t := range al.Tracks.Items {
			rows[i] = []string{t.Track.ID, t.Track.Name}
		}
		printPage(a, []string{"TRACK_ID", "NAME"}, rows, al.Tracks)
	}
}

func (a *app) printPlaylist(p *contract.PlaylistDetail) {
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
		"description", deref(p.Description),
		"flags", strings.Join(flags, ", "),
		"snapshot", a.color.dim(deref(p.SnapshotID)),
		"removed", deref(p.RemovedAt),
		"tags", a.judgedTags(p.Tags),
	)
	a.printNotes(p.Notes.Items)
	fmt.Fprintln(a.stdout)
	rows := make([][]string, len(p.Entries.Items))
	for i, e := range p.Entries.Items {
		name, artists := deref(e.Name), ""
		if e.Kind == "unavailable" {
			name = a.color.dim("(unavailable)")
		}
		if e.Track != nil {
			artists = artistNames(e.Track.Artists)
		}
		rows[i] = []string{strconv.Itoa(e.Position + 1), deref(e.URI), name, artists}
	}
	printPage(a, []string{"#", "URI", "NAME", "ARTISTS"}, rows, p.Entries)
}

// printPage prints one page of a List as a table, with a footer saying how
// to reach the rest when the page does not hold every item.
func printPage[T any](a *app, cols []string, rows [][]string, l contract.List[T]) {
	hint := "Pass --offset 0 --limit 0 for all."
	if l.NextOffset != nil {
		hint = fmt.Sprintf("Pass --offset %d for more, or --limit 0 for all.", *l.NextOffset)
	}
	a.printRows(cols, rows, l.Total, hint)
}

// moreNote says how many items of a List the page left out, or "".
func moreNote[T any](l contract.List[T]) string {
	if l.NextOffset == nil {
		return ""
	}
	return fmt.Sprintf("%d more (--offset %d)", l.Total-*l.NextOffset, *l.NextOffset)
}

func artistNames(refs []contract.ArtistRef) string {
	names := make([]string, len(refs))
	for i, r := range refs {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

func plays(t *contract.TrackDetail) string {
	if t.PlayCount == 0 {
		return ""
	}
	return fmt.Sprintf("%d, last %s", t.PlayCount, localTime(deref(t.LastPlayedAt)))
}

// judgedTags renders tags recorded with spindle tag, with their kinds.
func (a *app) judgedTags(tags []contract.TagEntry) string {
	parts := make([]string, len(tags))
	for i, t := range tags {
		parts[i] = kindStyle(a.color, t.Kind)(t.Tag) + a.color.dim(" ("+t.Kind+")")
	}
	return strings.Join(parts, ", ")
}

func (a *app) printNotes(notes []contract.NoteEntry) {
	for _, n := range notes {
		fmt.Fprintf(a.stdout, "%s %s\n", a.color.yellow("note "+localDate(n.CreatedAt)+":"), oneLine(n.Text))
	}
}
