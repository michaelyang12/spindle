package plan

import (
	"reflect"
	"testing"
)

func TestJoinDeletes(t *testing.T) {
	in := []Op{
		{Op: "delete", Playlist: "a"},
		{Op: "delete", Playlist: "b"},
		{Op: "restore", Playlist: "c"},
		{Op: "delete", Playlist: "d"},
		{Op: "delete", Playlists: []string{"e", "f"}},
	}
	want := []Op{
		{Op: "delete", Playlists: []string{"a", "b"}},
		{Op: "restore", Playlist: "c"},
		{Op: "delete", Playlists: []string{"d", "e", "f"}},
	}
	got := joinDeletes(in)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("joinDeletes = %+v, want %+v", got, want)
	}
	if in[0].Playlists != nil || len(in[4].Playlists) != 2 {
		t.Fatalf("joinDeletes changed its input: %+v", in)
	}
}
