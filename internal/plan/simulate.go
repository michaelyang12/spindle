package plan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/michaelyang12/spindle/internal/spotify"
)

// MaxPlaylistItems is Spotify's limit on a playlist's length.
const MaxPlaylistItems = 10000

// source is the plan element that produced a diff entry: its pointer and
// why (the track item's, else its op's).
type source struct {
	ptr string
	why *string
}

// trackSource is the source of track j of op i.
func (c *checker) trackSource(i, j int) source {
	o := c.plan.Ops[i]
	why := o.Why
	if j < len(o.TrackWhy) && o.TrackWhy[j] != nil {
		why = o.TrackWhy[j]
	}
	return source{fmt.Sprintf("/ops/%d/tracks/%d", i, j), why}
}

func trackPtr(i, j int) string { return fmt.Sprintf("/ops/%d/tracks/%d", i, j) }

func (c *checker) simulate(i int, o Op) {
	if c.skip[i] {
		return
	}
	for k, key := range c.keys[i] {
		if t := c.targets[key]; t != nil {
			c.simulateOn(i, o.RefPointer(i, k), o, t)
		}
	}
}

// simulateOn applies op i to one of its playlists, named at ref.
func (c *checker) simulateOn(i int, ref string, o Op, t *target) {
	if t.removed && o.Op != "restore" {
		c.at(ref, "playlist_deleted", "simulate", fmt.Sprintf("%s (%s) is not in your library at this op (it was deleted); a restore op before this one brings it back", t.name, t.id), "")
		return
	}
	switch o.Op {
	case "create":
		desc := ""
		if o.Description != nil {
			desc = *o.Description
		}
		name := o.Name
		c.request(t, Request{Kind: "create", Name: &name, Description: &desc, Public: o.Public != nil && *o.Public})
		if len(o.Tracks) > 0 {
			c.addTracks(i, t, nil, false)
		}
	case "add":
		c.addTracks(i, t, o.Position, o.AllowDuplicates)
	case "remove":
		c.removeTracks(i, t, o.AllCopies)
	case "reorder":
		c.reorderTo(i, t, o.Tracks)
	case "set":
		c.set(i, t, o.Tracks)
	case "rename":
		c.rename(i, t, o)
	case "delete":
		if t.isNew {
			c.at(ref, "op_on_created_playlist", "simulate", "a plan cannot delete a playlist it creates; leave out the create", "")
			return
		}
		c.request(t, Request{Kind: "delete"})
		t.removed = true
	case "restore":
		if !t.removed {
			c.at(ref, "not_deleted", "simulate", fmt.Sprintf("%s (%s) is in your library at this op; restore brings back a deleted playlist", t.name, t.id), "")
			return
		}
		// Visibility stays as it was unless public asks to make it public.
		public := o.Public != nil && *o.Public
		c.request(t, Request{Kind: "restore", Public: public})
		t.removed = false
		if public {
			t.public = &public
			t.publicBy = &source{fmt.Sprintf("/ops/%d", i), o.Why}
		}
	}
}

// addable reports, as problems, tracks that cannot be added; idx are their
// positions in op i's tracks.
func (c *checker) addable(i int, uris []string, idx []int) bool {
	ok := true
	for k, u := range uris {
		switch {
		case isLocal(u):
			c.at(trackPtr(i, idx[k]), "local_track_not_allowed", "resolve", fmt.Sprintf("%s is a local file; the Web API cannot add local files", u), "")
			ok = false
		case c.info[u].missing:
			c.at(trackPtr(i, idx[k]), "not_found", "resolve", fmt.Sprintf("Spotify has no track %s", u), `spindle resolve "<artist> - <title>"`)
			ok = false
		}
	}
	return ok
}

func indexes(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func (c *checker) addTracks(i int, t *target, position *int, allowDup bool) {
	uris := c.plan.Ops[i].Tracks
	ok := c.addable(i, uris, indexes(len(uris)))
	if !allowDup {
		first := map[string]int{}
		for j, it := range t.items {
			if _, seen := first[it.uri]; !seen {
				first[it.uri] = j
			}
		}
		listed := map[string]int{}
		for j, u := range uris {
			if prev, dup := listed[u]; dup {
				p := c.at(trackPtr(i, j), "duplicate_track", "simulate", fmt.Sprintf("%s is listed twice", c.label(u)), "")
				p.Related = []string{trackPtr(i, prev)}
				ok = false
				continue
			}
			listed[u] = j
			if at, has := first[u]; has {
				c.at(trackPtr(i, j), "duplicate_track", "simulate", fmt.Sprintf("%s is already in %s (position %d); set \"allow_duplicates\": true to add another copy", c.label(u), t.name, at), "")
				ok = false
			}
		}
	}
	pos := len(t.items)
	if position != nil {
		ptr := fmt.Sprintf("/ops/%d/position", i)
		switch {
		case t.missing > 0:
			c.at(ptr, "position_with_unavailable", "simulate", fmt.Sprintf("%s has %d unavailable entries that shift positions; add without position (appends), or remove them in Spotify first", t.name, t.missing), "")
			return
		case *position > len(t.items):
			p := c.at(ptr, "position_out_of_range", "simulate", fmt.Sprintf("position %d is outside 0..%d (the playlist's length at this op)", *position, len(t.items)), "")
			p.Details["max"] = len(t.items)
			return
		}
		pos = *position
	}
	if n := len(t.items) + t.missing + len(uris); n > MaxPlaylistItems {
		p := c.at(fmt.Sprintf("/ops/%d/tracks", i), "invalid_value", "simulate", fmt.Sprintf("%s would have %d entries; Spotify allows %d", t.name, n, MaxPlaylistItems), "")
		p.Details["limit"] = MaxPlaylistItems
		return
	}
	if ok {
		srcs := make([]source, len(uris))
		for j := range uris {
			srcs[j] = c.trackSource(i, j)
		}
		c.insert(t, uris, srcs, position != nil, pos)
	}
}

func (c *checker) insert(t *target, uris []string, srcs []source, positioned bool, pos int) {
	for start := 0; start < len(uris); start += spotify.MaxItemsPerWrite {
		r := Request{Kind: "add", URIs: uris[start:min(start+spotify.MaxItemsPerWrite, len(uris))]}
		if positioned {
			at := pos + start
			r.Position = &at
		}
		c.request(t, r)
	}
	added := make([]item, len(uris))
	for j, u := range uris {
		added[j] = item{uri: u, orig: -1, src: srcs[j]}
	}
	t.items = slices.Insert(t.items, pos, added...)
}

func (c *checker) removeTracks(i int, t *target, allCopies bool) {
	o := c.plan.Ops[i]
	ok := true
	seen := map[string]bool{}
	var drop []string
	srcs := map[string]source{}
	for j, u := range o.Tracks {
		if seen[u] {
			continue
		}
		seen[u] = true
		pos := positions(t.items, u)
		switch {
		case len(pos) == 0:
			c.at(trackPtr(i, j), "track_not_in_playlist", "simulate", fmt.Sprintf("%s is not in %s at this op", c.label(u), t.name), t.showFix())
			ok = false
		case len(pos) > 1 && !allCopies:
			p := c.at(trackPtr(i, j), "copies_need_all_copies", "simulate", fmt.Sprintf("%s is in %s %d times (positions %s) and remove takes out every copy; set \"all_copies\": true, or keep one copy with a set op listing it once",
				c.label(u), t.name, len(pos), joinInts(pos)), "spindle plan check --help")
			p.Details["positions"] = pos
			ok = false
		}
		drop = append(drop, u)
		srcs[u] = c.trackSource(i, j)
	}
	if ok {
		c.remove(t, drop, func(u string) source { return srcs[u] })
	}
}

// remove takes every copy of drop out of the playlist; srcOf names the
// plan element that removed each, kept for entries the playlist held.
func (c *checker) remove(t *target, drop []string, srcOf func(string) source) {
	for start := 0; start < len(drop); start += spotify.MaxItemsPerWrite {
		c.request(t, Request{Kind: "remove", URIs: drop[start:min(start+spotify.MaxItemsPerWrite, len(drop))]})
	}
	gone := map[string]bool{}
	for _, u := range drop {
		gone[u] = true
	}
	for _, it := range t.items {
		if gone[it.uri] && it.orig >= 0 {
			t.removedBy[it.orig] = srcOf(it.uri)
		}
	}
	t.items = slices.DeleteFunc(t.items, func(it item) bool { return gone[it.uri] })
}

// reorderTo moves the playlist's entries into the order of want, which
// must list each entry exactly once.
func (c *checker) reorderTo(i int, t *target, want []string) {
	ptr := fmt.Sprintf("/ops/%d/tracks", i)
	if t.missing > 0 {
		c.at(ptr, "position_with_unavailable", "simulate", fmt.Sprintf("%s has %d unavailable entries that shift positions, so it cannot be reordered safely; remove them in Spotify first", t.name, t.missing), "")
		return
	}
	cur := t.uris()
	ids, missing, extra := Identities(cur, want)
	if len(missing) > 0 || len(extra) > 0 {
		msg := fmt.Sprintf("reorder must list every entry of %s exactly once, as the playlist stands at this op (%d entries, %d listed)", t.name, len(cur), len(want))
		if len(missing) > 0 {
			msg += "; missing: " + c.labels(missing)
		}
		if len(extra) > 0 {
			msg += "; not in the playlist (or listed too often): " + c.labels(extra)
		}
		p := c.at(ptr, "reorder_mismatch", "simulate", msg, t.showFix())
		p.Details["missing"], p.Details["extra"] = nonNil(missing), nonNil(extra)
		return
	}
	identity := indexes(len(cur))
	moves := Moves(identity, ids)
	if len(moves) == 0 && c.plan.Ops[i].Op == "reorder" {
		c.warn(fmt.Sprintf("/ops/%d", i), "noop_reorder", fmt.Sprintf("%s is already in that order", t.name))
	}
	for _, m := range moves {
		c.request(t, Request{Kind: "move", Move: &m})
		t.items = ApplyMove(t.items, m)
	}
	t.moves += len(moves)
}

func nonNil(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

// set makes the playlist exactly the given entries: it removes tracks the
// playlist has too many copies of (every copy), appends what is missing,
// and moves everything into order.
func (c *checker) set(i int, t *target, want []string) {
	drop, add := SetDiff(t.uris(), want)
	idx := make([]int, len(add))
	srcs := make([]source, len(add))
	used := map[int]bool{}
	for k, u := range add {
		for j, w := range want {
			if w == u && !used[j] {
				used[j], idx[k], srcs[k] = true, j, c.trackSource(i, j)
				break
			}
		}
	}
	if !c.addable(i, add, idx) {
		return
	}
	if len(want)+t.missing > MaxPlaylistItems {
		p := c.at(fmt.Sprintf("/ops/%d/tracks", i), "invalid_value", "simulate", fmt.Sprintf("set leaves %d entries; Spotify allows %d", len(want)+t.missing, MaxPlaylistItems), "")
		p.Details["limit"] = MaxPlaylistItems
		return
	}
	if len(drop) > 0 {
		opSrc := source{fmt.Sprintf("/ops/%d", i), c.plan.Ops[i].Why}
		c.remove(t, drop, func(string) source { return opSrc })
	}
	if len(add) > 0 {
		c.insert(t, add, srcs, false, len(t.items))
	}
	if !slices.Equal(t.uris(), want) {
		c.reorderTo(i, t, want)
	}
}

func (c *checker) rename(i int, t *target, o Op) {
	ptr := fmt.Sprintf("/ops/%d", i)
	if t.isNew {
		c.at(o.RefPointer(i, 0), "op_on_created_playlist", "simulate", "set the name and description in the create op instead", "")
		return
	}
	src := &source{ptr, o.Why}
	r := Request{Kind: "details", Description: o.Description}
	noop := true
	if o.Name != "" {
		name := o.Name
		r.Name = &name
		noop = noop && name == t.name
		t.name, t.nameBy = name, src
	}
	if o.Description != nil {
		noop = noop && t.description != nil && *o.Description == *t.description
		t.description, t.descriptionBy = o.Description, src
	}
	if noop {
		c.warn(ptr, "noop_rename", fmt.Sprintf("%s already has that name and description", t.name))
	}
	c.request(t, r)
}

// SetDiff returns what turns cur into a list with want's entries: tracks to
// remove (every copy; those cur has more of than want) and tracks to
// append, in want's order. Reordering may still be needed.
func SetDiff(cur, want []string) (drop, add []string) {
	curN, wantN := counts(cur), counts(want)
	dropped := map[string]bool{}
	for _, u := range cur {
		if curN[u] > wantN[u] && !dropped[u] {
			dropped[u] = true
			drop = append(drop, u)
		}
	}
	have := map[string]int{}
	for _, u := range cur {
		if !dropped[u] {
			have[u]++
		}
	}
	for _, u := range want {
		if have[u] > 0 {
			have[u]--
			continue
		}
		add = append(add, u)
	}
	return drop, add
}

func counts(xs []string) map[string]int {
	m := map[string]int{}
	for _, x := range xs {
		m[x]++
	}
	return m
}

func (c *checker) labels(uris []string) string {
	const show = 5
	var out []string
	for _, u := range uris[:min(len(uris), show)] {
		out = append(out, c.label(u))
	}
	if len(uris) > show {
		out = append(out, fmt.Sprintf("and %d more", len(uris)-show))
	}
	return strings.Join(out, "; ")
}

func positions(items []item, u string) []int {
	var out []int
	for i, it := range items {
		if it.uri == u {
			out = append(out, i)
		}
	}
	return out
}

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}
