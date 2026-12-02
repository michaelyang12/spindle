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
