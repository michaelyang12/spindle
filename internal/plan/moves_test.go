package plan

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func TestMovesReachTarget(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for trial := range 500 {
		n := r.IntN(40)
		cur := make([]int, n)
		for i := range cur {
			cur[i] = i
		}
		want := slices.Clone(cur)
		switch trial % 3 {
		case 0:
			r.Shuffle(n, func(i, j int) { want[i], want[j] = want[j], want[i] })
		case 1:
			if n > 2 {
				a, b := r.IntN(n), r.IntN(n)
				want = ApplyMove(want, Move{Start: min(a, b), InsertBefore: max(a, b), Length: 1})
			}
		default:
			slices.Reverse(want)
		}
		moves := Moves(cur, want)
		got := slices.Clone(cur)
		for _, m := range moves {
			if m.Start < 0 || m.Length < 1 || m.Start+m.Length > n || m.InsertBefore < 0 || m.InsertBefore > n {
				t.Fatalf("out of range move %+v for n=%d", m, n)
			}
			got = ApplyMove(got, m)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("trial %d: %v -> %v via %v, want %v", trial, cur, got, moves, want)
		}
		if len(moves) > max(0, n-1) {
			t.Fatalf("trial %d: %d moves for %d items", trial, len(moves), n)
		}
	}
	if m := Moves([]int{9, 0, 1, 2, 3}, []int{0, 1, 2, 3, 9}); len(m) != 1 || m[0] != (Move{1, 0, 4}) {
		t.Fatalf("run moved as one: %v", m)
	}
}

func TestIdentitiesKeepDuplicateOrder(t *testing.T) {
	ids, missing, extra := Identities([]string{"a", "b", "a", "c"}, []string{"a", "a", "c", "b"})
	if !slices.Equal(ids, []int{0, 2, 3, 1}) || missing != nil || extra != nil {
		t.Fatalf("ids = %v %v %v", ids, missing, extra)
	}
	_, missing, extra = Identities([]string{"a", "b", "a"}, []string{"a", "b", "x"})
	if !slices.Equal(missing, []string{"a"}) || !slices.Equal(extra, []string{"x"}) {
		t.Fatalf("missing %v extra %v", missing, extra)
	}
}

// Small edits cost at most one request per track moved.
func TestMovesSmallEditsAreCheap(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 300 {
		n, k := 20+r.IntN(80), 1+r.IntN(6)
		cur := make([]int, n)
		for i := range cur {
			cur[i] = i
		}
		want := slices.Clone(cur)
		for range k {
			a, b := r.IntN(n), r.IntN(n+1)
			want = ApplyMove(want, Move{Start: a, InsertBefore: b, Length: 1})
		}
		moves := Moves(cur, want)
		got := slices.Clone(cur)
		for _, m := range moves {
			got = ApplyMove(got, m)
		}
		if !slices.Equal(got, want) || len(moves) > k {
			t.Fatalf("%d single moves took %d requests (reached: %v)", k, len(moves), slices.Equal(got, want))
		}
	}
}

func TestChangedCountsUnsureRequests(t *testing.T) {
	st := &State{Requests: []Request{{Kind: "create", Playlist: "new:1"}, {Kind: "add", Playlist: "A"}, {Kind: "add", Playlist: "B"}},
		Created: map[string]string{"new:1": "N"}}
	cases := []struct {
		status string
		unsure bool
		want   []string
	}{
		{"partial", false, []string{"N"}},
		{"partial", true, []string{"N", "A"}},
		{"running", false, []string{"N", "A"}},
		{"ok", false, []string{"N"}},
	}
	for _, c := range cases {
		st.Unsure = c.unsure
		if got := Changed(st, 1, c.status); !slices.Equal(got, c.want) {
			t.Fatalf("%s unsure=%v: %v, want %v", c.status, c.unsure, got, c.want)
		}
	}
}
