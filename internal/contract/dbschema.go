package contract

import "fmt"

// SchemaResult is the data of urn:spindle:schema:2: the database's tables
// and views, and how affinity is computed.
type SchemaResult struct {
	Database SchemaDatabase    `json:"database"`
	Tables   List[SchemaTable] `json:"tables"`
	Affinity AffinityModel     `json:"affinity"`
}

// SchemaTablesOrder is the order of SchemaResult.Tables: tables before
// views, then by name.
var SchemaTablesOrder = []string{"kind", "name"}

// SchemaDatabase names the database file and its migration version.
type SchemaDatabase struct {
	Path          string `json:"path"`
	SchemaVersion int    `json:"schema_version"`
}

// SchemaTable is one table or view.
type SchemaTable struct {
	Name        string         `json:"name"`
	Kind        string         `json:"kind"`
	Description *string        `json:"description"`
	Columns     []SchemaColumn `json:"columns"`
	PrimaryKey  []string       `json:"primary_key"`
	SQL         *string        `json:"sql"`
}

// SchemaColumn is one column of a table or view.
type SchemaColumn struct {
	Name       string     `json:"name"`
	Type       *string    `json:"type"`
	NotNull    bool       `json:"not_null"`
	References *ColumnRef `json:"references"`
}

// ColumnRef is the column a foreign key points to.
type ColumnRef struct {
	Table  string `json:"table"`
	Column string `json:"column"`
}

// AffinityModel is how track_affinity.score is computed.
type AffinityModel struct {
	Formula string          `json:"formula"`
	Weights AffinityWeights `json:"weights"`
}

// AffinityWeights are the weights of the affinity_weights view.
type AffinityWeights struct {
	Saved          float64 `json:"saved"`
	PerPlaylist    float64 `json:"per_playlist"`
	PlaylistCap    float64 `json:"playlist_cap"`
	SavedAlbum     float64 `json:"saved_album"`
	FollowedArtist float64 `json:"followed_artist"`
	TopShort       float64 `json:"top_short"`
	TopMedium      float64 `json:"top_medium"`
	TopLong        float64 `json:"top_long"`
	PerPlay        float64 `json:"per_play"`
	PlayCap        float64 `json:"play_cap"`
	PlayDecayDays  float64 `json:"play_decay_days"`
}

// NewAffinityModel pairs the weights with the formula they fill in.
func NewAffinityModel(w AffinityWeights) AffinityModel {
	formula := fmt.Sprintf("track_affinity.score = %g*saved + %g*min(playlists, %g) + %g*album_saved + %g*artist_followed"+
		" + %g*top(short_rank) + %g*top(medium_rank) + %g*top(long_rank) + %g*min(decayed_plays, %g),"+
		" where top(rank) = (51 - rank)/50 for a track in the latest top 50 of that range (else 0),"+
		" and decayed_plays sums exp(-age_days/%g) over the track's plays.",
		w.Saved, w.PerPlaylist, w.PlaylistCap, w.SavedAlbum, w.FollowedArtist,
		w.TopShort, w.TopMedium, w.TopLong, w.PerPlay, w.PlayCap, w.PlayDecayDays)
	return AffinityModel{Formula: formula, Weights: w}
}
