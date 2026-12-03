package resolve

import "testing"

func TestQuality(t *testing.T) {
	cases := []struct {
		artist, title, got string
		gotArtists         []string
		want               string
	}{
		{"Khruangbin", "Maria También", "María También", []string{"Khruangbin"}, Exact},
		{"The Beatles", "Let It Be", "Let It Be - Remastered 2009", []string{"Beatles"}, Exact},
		{"Bonobo", "Kerala", "Kerala (Live at Alexandra Palace)", []string{"Bonobo"}, Close},
		{"Bonobo", "Kerala (Live)", "Kerala", []string{"Bonobo"}, Close},
		{"Bonobo", "Kerala (Live)", "Kerala - Live", []string{"Bonobo"}, Exact},
		{"Simon & Garfunkel", "Mrs. Robinson", "Mrs Robinson", []string{"Simon and Garfunkel"}, Exact},
		{"", "Texas Sun", "Texas Sun", []string{"Khruangbin"}, Close},
		{"Bonobo", "Kerala", "Kerala", []string{"Someone Else"}, Weak},
		{"Bonobo", "Kerala", "Cirrus", []string{"Bonobo"}, Weak},
		{"Pearl Jam", "Alive", "Alive - Live", []string{"Pearl Jam"}, Close},
		{"Tycho", "Awake", "Awakening", []string{"Tycho"}, Weak},
		{"Imagine Dragons", "Demons", "Demons - Demo", []string{"Imagine Dragons"}, Close},
		{"Bonobo", "Kerala", "Kerala Live", []string{"Bonobo"}, Close},
		{"Bonobo", "Kerala (Live)", "Kerala (Live) [Remastered]", []string{"Bonobo"}, Exact},
		{"Daft Punk & Pharrell Williams", "Get Lucky", "Get Lucky", []string{"Daft Punk", "Pharrell Williams", "Nile Rodgers"}, Exact},
		{"Tycho", "Go", "Going to Space", []string{"Tycho"}, Weak},
		{"Oasis", "Live Forever", "Live Forever - Live at Knebworth", []string{"Oasis"}, Close},
		{"Taylor Swift", "Love Story", "Love Story (Taylor's Version)", []string{"Taylor Swift"}, Close},
		{"Pink Floyd", "Echoes - Part 1", "Echoes - Part 2", []string{"Pink Floyd"}, Close},
		{"Earth, Wind & Fire", "September", "September", []string{"Fire"}, Weak},
		{"Earth, Wind & Fire", "September", "September - Single Version", []string{"Earth, Wind & Fire"}, Exact},
		{"", "Song", "Song", []string{"!!!"}, Close},
	}
	for _, c := range cases {
		if got := quality(c.artist, c.title, c.got, c.gotArtists); got != c.want {
			t.Errorf("quality(%q, %q, %q, %v) = %s, want %s", c.artist, c.title, c.got, c.gotArtists, got, c.want)
		}
	}
}

func TestSplitQuery(t *testing.T) {
	if a, ti := SplitQuery("Men I Trust - Show Me How - Live"); a != "Men I Trust" || ti != "Show Me How - Live" {
		t.Fatalf("%q %q", a, ti)
	}
	if a, ti := SplitQuery("  Texas Sun "); a != "" || ti != "Texas Sun" {
		t.Fatalf("%q %q", a, ti)
	}
}
