package match

import (
	"slices"
	"testing"
)

func TestTitleForms(t *testing.T) {
	for _, c := range []struct{ in, edition, root string }{
		{"Something - Remastered 2009", "something", "something"},
		{"Texas Sun (feat. Leon Bridges)", "texas sun", "texas sun"},
		{"Song (Single Version)", "song", "song"},
		{"Kerala - Live", "kerala live", "kerala"},
		{"Cirrus (Remix)", "cirrus remix", "cirrus"},
		{"Song (Taylor's Version)", "song taylors version", "song"},
		{"Song - Radio Edit", "song radio edit", "song"},
		{"Abbey Road (2019 Mix) [Deluxe Edition]", "abbey road 2019 mix", "abbey road"},
		{"Abbey Road [Super Deluxe Edition]", "abbey road super deluxe edition", "abbey road"}, // super is not an edition word
		{"Moonlight - 40th Anniversary Edition - Live", "moonlight live", "moonlight"},
	} {
		if got := EditionKey(c.in); got != c.edition {
			t.Errorf("EditionKey(%q) = %q, want %q", c.in, got, c.edition)
		}
		if got := RootKey(c.in); got != c.root {
			t.Errorf("RootKey(%q) = %q, want %q", c.in, got, c.root)
		}
	}
}

func TestInterpretations(t *testing.T) {
	got := Interpretations("Bonobo - Cirrus - Live")
	want := []Interpretation{{[]string{}, "Bonobo - Cirrus - Live"}, {[]string{"Bonobo"}, "Cirrus - Live"}, {[]string{"Bonobo - Cirrus"}, "Live"}}
	if !slices.EqualFunc(got, want, func(a, b Interpretation) bool { return a.Title == b.Title && slices.Equal(a.Artists, b.Artists) }) {
		t.Errorf("Interpretations = %q", got)
	}
	got = Interpretations("Simon & Garfunkel feat. Art - Song")
	if len(got) != 3 || !slices.Equal(got[2].Artists, []string{"Simon", "Garfunkel", "Art"}) || got[1].Artists[0] != "Simon & Garfunkel feat. Art" {
		t.Errorf("split artists = %q", got)
	}
	if got := SplitArtists("Tyler, The Creator"); !slices.Equal(got, []string{"Tyler", "The Creator"}) {
		t.Errorf("SplitArtists = %q", got)
	}
	if got := SplitArtists("Withered Hand"); !slices.Equal(got, []string{"Withered Hand"}) {
		t.Errorf("with inside a word split: %q", got)
	}
}

func TestClassify(t *testing.T) {
	track := func(name string, artists ...string) Candidate {
		return Candidate{Kind: "track", Name: name, Artists: artists, Album: "An Album"}
	}
	for _, c := range []struct {
		query string
		cand  Candidate
		want  string
	}{
		// Punctuation and diacritics compare by match key.
		{"Dont Know Why", track("Don’t Know Why", "Norah Jones"), Exact},
		{"Maria Tambien", track("María También", "Khruangbin"), Exact},
		{"khruangbin - maria tambien", track("María También", "Khruangbin"), Exact},
		{"Royksopp - Eple", track("Eple", "Röyksopp"), Exact},
		// "The" before an artist and comma names.
		{"Beatles - Something", track("Something", "The Beatles"), Exact},
		{"Tyler, The Creator - EARFQUAKE", track("EARFQUAKE", "Tyler, The Creator"), Exact},
		{"Simon & Garfunkel - The Boxer", track("The Boxer", "Simon & Garfunkel"), Exact},
		{"Khruangbin & Leon Bridges - Texas Sun", track("Texas Sun", "Khruangbin", "Leon Bridges"), Exact},
		// feat. and remasters are editions; live and remixes are versions.
		{"Khruangbin - Texas Sun", track("Texas Sun (feat. Leon Bridges)", "Khruangbin", "Leon Bridges"), Edition},
		{"Beatles - Something", track("Something - Remastered 2009", "The Beatles"), Edition},
		{"Bonobo - Kerala", track("Kerala - Live", "Bonobo"), Version},
		{"Bonobo - Cirrus", track("Cirrus (Remix)", "Bonobo"), Version},
		// A wrong artist does not match by title; words still can.
		{"Tycho - Kerala", track("Kerala", "Bonobo"), ""},
		{"kerala bonobo", track("Kerala", "Bonobo"), Prefix},
		{"bon ker", track("Kerala", "Bonobo"), Prefix},
		{"art", track("Heart", "Bonobo"), ""},
		{"Kerala", track("Kerala", "Bonobo"), Exact},
	} {
		r, ok := Classify(ParseName(c.query, true), c.cand)
		if got := r.Type; !ok && got != "" || ok && got != c.want || !ok && c.want != "" {
			t.Errorf("%q vs %q by %q: %q (%v), want %q", c.query, c.cand.Name, c.cand.Artists, r.Type, ok, c.want)
		}
	}
	if r, ok := Classify(ParseName("The Beatles", false), Candidate{Kind: "artist", Name: "Beatles"}); !ok || r.Type != Exact {
		t.Errorf("artist key: %+v", r)
	}
	if r, _ := Classify(ParseName("bon", false), Candidate{Kind: "artist", Name: "Bonobo"}); r.Type != Prefix || r.Score != 0.6 {
		t.Errorf("prefix score: %+v", r)
	}
	if got := FuzzyScore([]string{"texas", "sun"}, []string{"texas", "moon"}); got != 0.067 {
		t.Errorf("fuzzy = %v", got)
	}
}
