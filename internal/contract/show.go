package contract

// Data of the show commands (schemas/out/show.*.v2.json).

// Declared orders of the show lists.
var (
	NotesOrder          = []string{"-judgment_id"}
	TrackPlaylistsOrder = []string{"playlist.name_key", "playlist.id", "position"}
	ArtistTracksOrder   = []string{"-saved_at", "name_key", "id"}
	AlbumTracksOrder    = []string{"disc_number", "track_number", "name_key", "id"}
	PlaylistEntryOrder  = []string{"position"}
)

// TrackDetail is one library track with its context (show.track).
type TrackDetail struct {
	TrackRef
	Release      *Release               `json:"release"`
	Explicit     bool                   `json:"explicit"`
	ISRC         *string                `json:"isrc"`
	SavedAt      *string                `json:"saved_at"`
	PlayCount    int                    `json:"play_count"`
	LastPlayedAt *string                `json:"last_played_at"`
	Affinity     Affinity               `json:"affinity"`
	Tags         []TagEntry             `json:"tags"`
	Notes        List[NoteEntry]        `json:"notes"`
	Playlists    List[PlaylistPosition] `json:"playlists"`
}

// PlaylistPosition is one entry of a track in a playlist.
type PlaylistPosition struct {
	Playlist PlaylistRef `json:"playlist"`
	Position int         `json:"position"`
}

// ArtistDetail is one library artist (show.artist).
type ArtistDetail struct {
	ArtistRef
	Genres          []string          `json:"genres"`
	Followed        bool              `json:"followed"`
	FetchedAt       *string           `json:"fetched_at"`
	SavedTrackCount int               `json:"saved_track_count"`
	SavedAlbumCount int               `json:"saved_album_count"`
	Tags            []TagEntry        `json:"tags"`
	Notes           List[NoteEntry]   `json:"notes"`
	Tracks          List[ArtistTrack] `json:"tracks"`
}

// ArtistTrack is a stored track crediting an artist.
type ArtistTrack struct {
	Track   TrackRef `json:"track"`
	SavedAt *string  `json:"saved_at"`
}

// AlbumDetail is one library album (show.album).
type AlbumDetail struct {
	AlbumRef
	AlbumType       *string          `json:"album_type"`
	Release         *Release         `json:"release"`
	TotalTrackCount *int             `json:"total_track_count"`
	SavedAt         *string          `json:"saved_at"`
	Tags            []TagEntry       `json:"tags"`
	Notes           List[NoteEntry]  `json:"notes"`
	Tracks          List[AlbumTrack] `json:"tracks"`
}

// AlbumTrack is a stored track of an album; disc and track numbers are
// 1-based, null when unknown.
type AlbumTrack struct {
	DiscNumber  *int     `json:"disc_number"`
	TrackNumber *int     `json:"track_number"`
	Track       TrackRef `json:"track"`
}

// PlaylistDetail is one of the user's playlists (show.playlist).
type PlaylistDetail struct {
	PlaylistRef
	Description      *string             `json:"description"`
	OwnerID          string              `json:"owner_id"`
	Collaborative    bool                `json:"collaborative"`
	CreatedBySpindle bool                `json:"created_by_spindle"`
	SnapshotID       *string             `json:"snapshot_id"`
	FetchedAt        *string             `json:"fetched_at"`
	RemovedAt        *string             `json:"removed_at"`
	Tags             []TagEntry          `json:"tags"`
	Notes            List[NoteEntry]     `json:"notes"`
	Entries          List[PlaylistEntry] `json:"entries"`
}
