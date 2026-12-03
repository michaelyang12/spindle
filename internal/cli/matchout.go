package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
)

// printMatch shows a match result as a table: one row per candidate, with
// the status and paging below.
func (a *app) printMatch(m *contract.MatchResult) {
	rows := make([][]string, len(m.Candidates.Items))
	for i, c := range m.Candidates.Items {
		kind, name, artists, album, uri := entityCells(c.Entity)
		rows[i] = []string{strconv.Itoa(c.Rank), c.MatchType, kind, name, artists, album, uri}
	}
	a.printTable([]string{"#", "MATCH", "TYPE", "NAME", "ARTIST", "ALBUM", "URI"}, rows)
	line := fmt.Sprintf("%s: %s", m.Status, plural(m.Candidates.Total, "candidate", "candidates"))
	if m.Top != nil {
		_, name, _, _, uri := entityCells(m.Top.Entity)
		line += fmt.Sprintf("; the match is %s (%s)", name, uri)
	}
	if n := m.Candidates.NextOffset; n != nil {
		line += fmt.Sprintf("; %d more (--offset %d, or --limit 0 for all)", m.Candidates.Total-*n, *n)
	}
	fmt.Fprintln(a.stdout, a.color.dim(line))
}

// entityCells are a candidate entity's type, name, artists, album and URI
// for a table.
func entityCells(e any) (kind, name, artists, album, uri string) {
	names := func(refs []contract.ArtistRef) string {
		out := make([]string, len(refs))
		for i, r := range refs {
			out[i] = r.Name
		}
		return strings.Join(out, ", ")
	}
	switch x := e.(type) {
	case contract.TrackEntity:
		if x.Album != nil {
			album = x.Album.Name
		}
		return "track", x.Name, names(x.Artists), album, x.URI
	case contract.AlbumEntity:
		return "album", x.Name, names(x.Artists), "", x.URI
	case contract.ArtistEntity:
		return "artist", x.Name, "", "", x.URI
	case contract.PlaylistRef:
		return "playlist", x.Name, "", "", x.URI
	case contract.TagEntity:
		return "tag", x.Tag, "", "", ""
	}
	return "", "", "", "", ""
}
