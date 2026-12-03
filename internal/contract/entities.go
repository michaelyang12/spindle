package contract

// Entity shapes shared by outputs (schemas/common.v2.json: TrackRef,
// ArtistRef, AlbumBrief, AlbumRef, PlaylistRef).

// ArtistRef names an artist.
type ArtistRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	URI  string `json:"uri"`
	Name string `json:"name"`
}

// NewArtistRef builds an artist reference from its ID and name.
func NewArtistRef(id, name string) ArtistRef {
	return ArtistRef{Type: "artist", ID: id, URI: "spotify:artist:" + id, Name: name}
}

// AlbumBrief names an album on a track.
type AlbumBrief struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	URI  string `json:"uri"`
	Name string `json:"name"`
	Year *int   `json:"year"`
}

// NewAlbumBrief builds an album reference; year 0 is unknown.
func NewAlbumBrief(id, name string, year int) AlbumBrief {
	b := AlbumBrief{Type: "album", ID: id, URI: "spotify:album:" + id, Name: name}
	if year > 0 {
		b.Year = &year
	}
	return b
}

// AlbumRef is an album with its credited artists.
type AlbumRef struct {
	AlbumBrief
	Artists []ArtistRef `json:"artists"`
}

// TrackRef names a track with its credits and album.
type TrackRef struct {
	Type       string      `json:"type"`
	ID         string      `json:"id"`
	URI        string      `json:"uri"`
	Name       string      `json:"name"`
	Artists    []ArtistRef `json:"artists"`
	Album      *AlbumBrief `json:"album"`
	DurationMS *int        `json:"duration_ms"`
}

// PlaylistRef names a playlist.
type PlaylistRef struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	URI        string `json:"uri"`
	Name       string `json:"name"`
	Managed    bool   `json:"managed"`
	TrackCount int    `json:"track_count"`
	Public     *bool  `json:"public"`
}

// Candidate entities add what a chooser needs to the reference.

// TrackEntity is a track candidate.
type TrackEntity struct {
	TrackRef
	Saved    bool     `json:"saved"`
	Affinity *float64 `json:"affinity"`
}

// ArtistEntity is an artist candidate.
type ArtistEntity struct {
	ArtistRef
	Followed        bool `json:"followed"`
	SavedTrackCount int  `json:"saved_track_count"`
}

// AlbumEntity is an album candidate.
type AlbumEntity struct {
	AlbumRef
	Saved bool `json:"saved"`
}

// TagEntity is a vocabulary tag candidate.
type TagEntity struct {
	Type        string  `json:"type"`
	Tag         string  `json:"tag"`
	Kind        string  `json:"kind"`
	Description *string `json:"description"`
}

// Match results (docs/contract/matching.md).

// Interpretation is one artist/title reading of a track or album query.
type Interpretation struct {
	Artists []string `json:"artists"`
	Title   string   `json:"title"`
}

// Query is a parsed lookup.
type Query struct {
	Raw             string           `json:"raw"`
	Type            *string          `json:"type"`
	Key             string           `json:"key"`
	MatchKeyVersion int              `json:"match_key_version"`
	Interpretations []Interpretation `json:"interpretations"`
}

// Candidate is one possible match.
type Candidate struct {
	Rank          int      `json:"rank"`
	Score         float64  `json:"score"`
	MatchType     string   `json:"match_type"`
	MatchedFields []string `json:"matched_fields"`
	Source        string   `json:"source"`
	SourceRank    *int     `json:"source_rank"`
	RetrievedAt   *string  `json:"retrieved_at"`
	Entity        any      `json:"entity"`
}

// MatchResult is a lookup's outcome.
type MatchResult struct {
	Query      Query           `json:"query"`
	Status     string          `json:"status"`
	Top        *Candidate      `json:"top"`
	TieBreak   *string         `json:"tie_break"`
	Candidates List[Candidate] `json:"candidates"`
}
