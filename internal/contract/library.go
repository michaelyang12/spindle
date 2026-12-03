package contract

import "regexp"

// AffinityMax is the highest affinity score: the weights' maxima summed.
const AffinityMax = 24

// Affinity is spindle's blend of likes, playlists, top ranks and decayed
// plays for one track (urn:spindle:common:2#/$defs/Affinity).
type Affinity struct {
	Score      float64            `json:"score"`
	Max        int                `json:"max"`
	Components AffinityComponents `json:"components"`
}

// AffinityComponents are the weighted parts of an affinity score.
type AffinityComponents struct {
	Saved          float64 `json:"saved"`
	Playlists      float64 `json:"playlists"`
	SavedAlbum     float64 `json:"saved_album"`
	FollowedArtist float64 `json:"followed_artist"`
	TopShort       float64 `json:"top_short"`
	TopMedium      float64 `json:"top_medium"`
	TopLong        float64 `json:"top_long"`
	Plays          float64 `json:"plays"`
}

// TagEntry is a tag a subject currently carries.
type TagEntry struct {
	Tag        string `json:"tag"`
	Kind       string `json:"kind"`
	TaggedAt   string `json:"tagged_at"`
	Reason     string `json:"reason"`
	JudgmentID int64  `json:"judgment_id"`
}

// Release is a date of variable precision.
type Release struct {
	Date      string `json:"date"`
	Precision string `json:"precision"`
}

var releaseRe = regexp.MustCompile(`^[0-9]{4}(-[0-9]{2}(-[0-9]{2})?)?$`)

// ReleaseOf reads a Spotify release date ("1975", "1975-06",
// "1975-06-02"); nil when there is none or it has another form.
func ReleaseOf(date string) *Release {
	if !releaseRe.MatchString(date) {
		return nil
	}
	p := map[int]string{4: "year", 7: "month", 10: "day"}[len(date)]
	return &Release{Date: date, Precision: p}
}

// PlaylistEntry is one position of a playlist.
type PlaylistEntry struct {
	Position int       `json:"position"`
	Kind     string    `json:"kind"`
	URI      *string   `json:"uri"`
	Track    *TrackRef `json:"track"`
	Name     *string   `json:"name"`
	AddedAt  *string   `json:"added_at"`
}
