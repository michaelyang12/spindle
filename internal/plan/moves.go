package plan

import "slices"

// Move is one Spotify reorder request: Length items starting at Start go
// before InsertBefore (positions in the list before the move). Moves keep
// each item's added_at, unlike replacing the whole list.
type Move struct {
	Start        int `json:"range_start"`
	InsertBefore int `json:"insert_before"`
	Length       int `json:"range_length"`
}

// ApplyMove returns items after m, as Spotify applies it.
func ApplyMove[T any](items []T, m Move) []T {
	moved := slices.Clone(items[m.Start : m.Start+m.Length])
	rest := slices.Concat(items[:m.Start], items[m.Start+m.Length:])
	at := m.InsertBefore
	if at > m.Start {
		at -= m.Length
	}
	return slices.Insert(rest, at, moved...)
}

// Moves returns range moves that turn cur into want, a permutation of cur
// (distinct identities): the shorter of two strategies, filling positions
// from the front, or keeping the longest run already in order in place.
func Moves(cur, want []int) []Move {
	a, b := frontFill(cur, want), keepLongest(cur, want)
	if len(b) < len(a) {
		return b
	}
	return a
}

// frontFill fills positions from the front, moving the longest run that
// already follows want in one request.
func frontFill(cur, want []int) []Move {
	c := slices.Clone(cur)
	var out []Move
	for i := range want {
		if c[i] == want[i] {
			continue
		}
		j := slices.Index(c[i+1:], want[i]) + i + 1
		n := 1
		for j+n < len(c) && i+n < len(want) && c[j+n] == want[i+n] {
			n++
		}
		m := Move{Start: j, InsertBefore: i, Length: n}
		c = ApplyMove(c, m)
		out = append(out, m)
	}
	return out
}

// keepLongest leaves the longest subsequence of cur already in want's
// order where it is and moves every other entry, in want's order, to just
// after its predecessor in want (runs that are already together move as
// one).
func keepLongest(cur, want []int) []Move {
	rank := make(map[int]int, len(want))
	for i, x := range want {
		rank[x] = i
	}
	seq := make([]int, len(cur))
	for i, x := range cur {
		seq[i] = rank[x]
	}
	keep := increasing(seq, len(want))
	c := slices.Clone(cur)
	var out []Move
	for j := 0; j < len(want); {
		if keep[j] {
			j++
			continue
		}
		from := slices.Index(c, want[j])
		n := 1
		for j+n < len(want) && !keep[j+n] && from+n < len(c) && c[from+n] == want[j+n] {
			n++
		}
		to := 0
		if j > 0 {
			to = slices.Index(c, want[j-1]) + 1
		}
		if to != from {
			m := Move{Start: from, InsertBefore: to, Length: n}
			c = ApplyMove(c, m)
			out = append(out, m)
		}
		j += n
	}
	return out
}

// increasing marks the values of a longest increasing subsequence of seq,
// a permutation of 0..n-1.
func increasing(seq []int, n int) []bool {
	var tails []int
	prev := make([]int, len(seq))
	for i, v := range seq {
		k, _ := slices.BinarySearchFunc(tails, v, func(t, v int) int { return seq[t] - v })
		prev[i] = -1
		if k > 0 {
			prev[i] = tails[k-1]
		}
		if k == len(tails) {
			tails = append(tails, i)
		} else {
			tails[k] = i
		}
	}
	keep := make([]bool, n)
	if len(tails) > 0 {
		for i := tails[len(tails)-1]; i >= 0; i = prev[i] {
			keep[seq[i]] = true
		}
	}
	return keep
}

// Identities numbers the entries of cur 0..n-1 and maps want, a list of
// the same URIs in another order, onto them: the k-th copy of a URI in want
// is the k-th copy in cur, so duplicates keep their added_at. missing lists
// URIs of cur absent from want, extra URIs of want absent from cur.
func Identities(cur, want []string) (ids []int, missing, extra []string) {
	at := map[string][]int{}
	for i, u := range cur {
		at[u] = append(at[u], i)
	}
	for _, u := range want {
		if q := at[u]; len(q) > 0 {
			ids = append(ids, q[0])
			at[u] = q[1:]
		} else {
			extra = append(extra, u)
		}
	}
	for _, u := range cur {
		if q := at[u]; len(q) > 0 {
			missing = append(missing, u)
			at[u] = q[1:]
		}
	}
	return ids, missing, extra
}
