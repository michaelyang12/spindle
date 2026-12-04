package store

import (
	"cmp"
	"context"
	"slices"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/match"
)

// dupEntry is a playlist entry as the duplicate check sees it.
type dupEntry struct {
	playlist, uri, trackID, title, albumID, artistID string
	pos                                              int
}

// dupGroup is a duplicate group before its entries are loaded.
type dupGroup struct {
	playlist, nameKey string
	kind              string
	positions         []int
}

// auditDuplicates lists one page of the duplicate groups in the user's
// playlists still in the library.
//
// Copies are the same track when they have the same URI. Track entries
// with different IDs are the same song when their first credited artist
// is the same (by ID), their titles have the same edition key (the match
// key without edition segments such as "- Remastered 2009" or "(feat. X)";
// docs/contract/matching.md), and they come from at least two albums:
// different tracks of one album that share a title are not taken for one
// song.
func auditDuplicates(ctx context.Context, q Querier, limit, offset int) (contract.List[Duplicate], error) {
	rows, err := q.QueryContext(ctx, `SELECT c.playlist_id, match_key(c.playlist_name), c.position, c.uri, coalesce(c.track_id, ''),
			coalesce(t.name, ''), coalesce(t.album_id, ''),
			coalesce((SELECT ta.artist_id FROM track_artists ta WHERE ta.track_id = c.track_id ORDER BY ta.position LIMIT 1), '')
		FROM playlist_current c LEFT JOIN tracks t ON t.id = c.track_id
		WHERE c.uri IS NOT NULL ORDER BY c.playlist_id, c.position`)
	if err != nil {
		return contract.List[Duplicate]{}, err
	}
	var entries []dupEntry
	nameKeys := map[string]string{}
	for rows.Next() {
		var e dupEntry
		var nameKey string
		if err := rows.Scan(&e.playlist, &nameKey, &e.pos, &e.uri, &e.trackID, &e.title, &e.albumID, &e.artistID); err != nil {
			rows.Close()
			return contract.List[Duplicate]{}, err
		}
		nameKeys[e.playlist] = nameKey
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return contract.List[Duplicate]{}, err
	}
	var groups []dupGroup
	for start := 0; start < len(entries); {
		end := start
		for end < len(entries) && entries[end].playlist == entries[start].playlist {
			end++
		}
		for _, g := range duplicateGroups(entries[start:end]) {
			g.nameKey = nameKeys[g.playlist]
			groups = append(groups, g)
		}
		start = end
	}
	slices.SortFunc(groups, func(a, b dupGroup) int {
		return cmp.Or(cmp.Compare(a.nameKey, b.nameKey), cmp.Compare(a.playlist, b.playlist), cmp.Compare(a.positions[0], b.positions[0]))
	})
	page := contract.Page(groups, limit, offset, DuplicatesOrder)
	items, err := loadDuplicates(ctx, q, page.Items)
	if err != nil {
		return contract.List[Duplicate]{}, err
	}
	return contract.NewList(items, page.Total, limit, offset, DuplicatesOrder), nil
}

// duplicateGroups finds the duplicate groups among one playlist's entries
// (in position order). Each group's positions ascend.
func duplicateGroups(entries []dupEntry) []dupGroup {
	buckets := map[string][]dupEntry{}
	var keys []string
	for _, e := range entries {
		key := "uri\x00" + e.uri
		if e.trackID != "" {
			if k, ok := songKey(e.artistID, e.title); ok {
				key = "song\x00" + k
			}
		}
		if _, seen := buckets[key]; !seen {
			keys = append(keys, key)
		}
		buckets[key] = append(buckets[key], e)
	}
	var out []dupGroup
	for _, k := range keys {
		b := buckets[k]
		if len(b) < 2 {
			continue
		}
		uris := distinct(b, func(e dupEntry) string { return e.uri })
		albums := distinct(b, func(e dupEntry) string { return e.albumID })
		switch {
		case len(uris) == 1:
			out = append(out, newDupGroup(SameTrack, b))
		case len(albums) >= 2:
			out = append(out, newDupGroup(SameSong, b))
		default:
			for _, u := range uris {
				same := slices.DeleteFunc(slices.Clone(b), func(e dupEntry) bool { return e.uri != u })
				if len(same) >= 2 {
					out = append(out, newDupGroup(SameTrack, same))
				}
			}
		}
	}
	return out
}

func newDupGroup(kind string, entries []dupEntry) dupGroup {
	positions := make([]int, len(entries))
	for i, e := range entries {
		positions[i] = e.pos
	}
	return dupGroup{playlist: entries[0].playlist, kind: kind, positions: positions}
}

// distinct lists the non-empty values of key over entries, in first-seen
// order.
func distinct(entries []dupEntry, key func(dupEntry) string) []string {
	var out []string
	for _, e := range entries {
		if v := key(e); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// loadDuplicates builds the groups of one page with their playlists and
// entries, reading each playlist's entries once.
func loadDuplicates(ctx context.Context, q Querier, groups []dupGroup) ([]Duplicate, error) {
	type loaded struct {
		ref     contract.PlaylistRef
		entries map[int]contract.PlaylistEntry
	}
	// Only the duplicate positions on this page are loaded.
	wanted := map[string][]int{}
	for _, g := range groups {
		wanted[g.playlist] = append(wanted[g.playlist], g.positions...)
	}
	cache := map[string]loaded{}
	out := make([]Duplicate, len(groups))
	for i, g := range groups {
		l, ok := cache[g.playlist]
		if !ok {
			ref, err := PlaylistRefOf(ctx, q, g.playlist)
			if err != nil {
				return nil, err
			}
			some, err := PlaylistEntriesAt(ctx, q, g.playlist, wanted[g.playlist])
			if err != nil {
				return nil, err
			}
			l = loaded{ref: ref, entries: map[int]contract.PlaylistEntry{}}
			for _, e := range some {
				l.entries[e.Position] = e
			}
			cache[g.playlist] = l
		}
		copies := make([]contract.PlaylistEntry, len(g.positions))
		for j, p := range g.positions {
			copies[j] = l.entries[p]
		}
		out[i] = Duplicate{Playlist: l.ref, Kind: g.kind, Copies: copies}
	}
	return out, nil
}

// songKey is the key under which a track entry counts as the same song:
// its first credited artist's ID and its title's edition key. ok is false
// when either is missing.
func songKey(artistID, title string) (string, bool) {
	ek := match.EditionKey(title)
	if artistID == "" || ek == "" {
		return "", false
	}
	return artistID + "\x00" + ek, true
}
