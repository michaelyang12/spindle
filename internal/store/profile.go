package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
)

// Profile is the taste profile: the data of urn:spindle:profile:2. Every
// paged section is cut by the same Paging; decades, play gaps and gaps are
// always complete.
type Profile struct {
	Library          LibraryCounts                       `json:"library"`
	Plays            PlayCounts                          `json:"plays"`
	TopArtists       map[string]contract.List[TopArtist] `json:"top_artists"`
	TopTracks        map[string]contract.List[TopTrack]  `json:"top_tracks"`
	MostLikedArtists contract.List[LikedArtist]          `json:"most_liked_artists"`
	Tags             contract.List[TagUse]               `json:"tags"`
	Notes            contract.List[SubjectNote]          `json:"notes"`
	TagCoverage      TagCoverage                         `json:"tag_coverage"`
	Genres           contract.List[GenreCount]           `json:"genres"`
	Decades          contract.List[DecadeCount]          `json:"decades"`
	RecentSaves      contract.List[SavedTrack]           `json:"recent_saves"`
	OnRepeat         contract.List[PlayedTrack]          `json:"on_repeat"`
	TopAffinity      contract.List[AffinityTrack]        `json:"top_affinity"`
	PlaylistsBySize  contract.List[contract.PlaylistRef] `json:"playlists_by_size"`
	PlayGaps         contract.List[PlayGap]              `json:"play_gaps"`
	Gaps             contract.List[Gap]                  `json:"gaps"`
}

// Section orders (the schema's order consts).
var (
	OrderMostLiked     = []string{"-saved_track_count", "name_key", "id"}
	OrderTagUse        = []string{"-subject_count", "tag"}
	OrderNotes         = []string{"-judgment_id"}
	OrderGenreCount    = []string{"-liked_song_count", "genre"}
	OrderDecades       = []string{"decade"}
	OrderRecentSaves   = []string{"-saved_at", "id"}
	OrderOnRepeat      = []string{"-play_count", "name_key", "id"}
	OrderTopAffinity   = []string{"-affinity", "name_key", "id"}
	OrderPlaylistsSize = []string{"-track_count", "name_key", "id"}
	OrderPlayGaps      = []string{"after", "before"}
	OrderGaps          = []string{"code", "details.kind", "details.range"}
)

// Profile windows, in days before the evaluation time.
const (
	RecentPlayDays = 7
	OnRepeatDays   = 30
	PlayGapDays    = 30
)

// LibraryCounts counts what the library holds.
type LibraryCounts struct {
	SavedTrackCount      int `json:"saved_track_count"`
	SavedAlbumCount      int `json:"saved_album_count"`
	FollowedArtistCount  int `json:"followed_artist_count"`
	PlaylistCount        int `json:"playlist_count"`
	ManagedPlaylistCount int `json:"managed_playlist_count"`
}

// PlayCounts counts recorded plays.
type PlayCounts struct {
	PlayCount        int     `json:"play_count"`
	FirstPlayedAt    *string `json:"first_played_at"`
	RecentPlayCount  int     `json:"recent_play_count"`
	RecentWindowDays int     `json:"recent_window_days"`
}

// TopArtist is an artist of the latest top capture.
type TopArtist struct {
	Rank   int                `json:"rank"`
	Artist contract.ArtistRef `json:"artist"`
	ArtistGenres
}

// TopTrack is a track of the latest top capture.
type TopTrack struct {
	Rank  int               `json:"rank"`
	Track contract.TrackRef `json:"track"`
}

// LikedArtist is an artist with the liked songs crediting it.
type LikedArtist struct {
	Artist          contract.ArtistRef `json:"artist"`
	SavedTrackCount int                `json:"saved_track_count"`
	ArtistGenres
}

// SubjectTypeCounts counts subjects per type.
type SubjectTypeCounts struct {
	Track    int `json:"track"`
	Artist   int `json:"artist"`
	Album    int `json:"album"`
	Playlist int `json:"playlist"`
}

// TagUse is a vocabulary tag in use.
type TagUse struct {
	Tag                string            `json:"tag"`
	Kind               string            `json:"kind"`
	SubjectCount       int               `json:"subject_count"`
	SubjectCountByType SubjectTypeCounts `json:"subject_count_by_type"`
}

// SubjectNote is a note with the subject it is on.
type SubjectNote struct {
	JudgmentID int64  `json:"judgment_id"`
	Subject    any    `json:"subject"`
	Text       string `json:"text"`
	CreatedAt  string `json:"created_at"`
}

// KindCounts counts liked songs per tag kind.
type KindCounts struct {
	Mood    int `json:"mood"`
	Energy  int `json:"energy"`
	Context int `json:"context"`
	Genre   int `json:"genre"`
}

// TagCoverage says how much is tagged. Liked songs count only their own
// tags; artist and album tags are not inherited.
type TagCoverage struct {
	LikedSongCount             int               `json:"liked_song_count"`
	TaggedLikedSongCount       int               `json:"tagged_liked_song_count"`
	TaggedLikedSongCountByKind KindCounts        `json:"tagged_liked_song_count_by_kind"`
	TaggedSubjectCount         int               `json:"tagged_subject_count"`
	TaggedSubjectCountByType   SubjectTypeCounts `json:"tagged_subject_count_by_type"`
}

// GenreCount counts liked songs in a genre.
type GenreCount struct {
	Genre          string `json:"genre"`
	LikedSongCount int    `json:"liked_song_count"`
}

// DecadeCount counts liked songs released in a decade (1990 for the
// 1990s).
type DecadeCount struct {
	Decade         int `json:"decade"`
	LikedSongCount int `json:"liked_song_count"`
}

// SavedTrack is a liked song and when it was liked.
type SavedTrack struct {
	Track   contract.TrackRef `json:"track"`
	SavedAt string            `json:"saved_at"`
}

// PlayedTrack is a track and its plays in a window.
type PlayedTrack struct {
	Track     contract.TrackRef `json:"track"`
	PlayCount int               `json:"play_count"`
}

// AffinityTrack is a track and its affinity.
type AffinityTrack struct {
	Track    contract.TrackRef `json:"track"`
	Affinity contract.Affinity `json:"affinity"`
}

// ActionsFunc turns a fix command line and a note into contract actions.
type ActionsFunc func(fix, note string) []contract.Action

// ProfileOptions configure BuildProfile.
type ProfileOptions struct {
	Paging
	// AsOf is the evaluation time; the play windows end at it.
	AsOf time.Time
	// Actions builds the actions of each gap; nil leaves them empty.
	Actions ActionsFunc
}

// BuildProfile gathers the taste profile.
func BuildProfile(ctx context.Context, q Querier, o ProfileOptions) (*Profile, error) {
	p := &Profile{TopArtists: map[string]contract.List[TopArtist]{}, TopTracks: map[string]contract.List[TopTrack]{}}
	var err error
	if p.Library, err = libraryCounts(ctx, q); err != nil {
		return nil, err
	}
	if p.Plays, err = playCounts(ctx, q, o.AsOf); err != nil {
		return nil, err
	}
	for _, r := range TopRanges {
		if p.TopArtists[r], err = profileTopArtists(ctx, q, r, o.Paging); err != nil {
			return nil, err
		}
		if p.TopTracks[r], err = profileTopTracks(ctx, q, r, o.Paging); err != nil {
			return nil, err
		}
	}
	steps := []func() error{
		func() (err error) { p.MostLikedArtists, err = mostLikedArtists(ctx, q, o.Paging); return },
		func() (err error) { p.Tags, err = tagUses(ctx, q, o.Paging); return },
		func() (err error) { p.Notes, err = subjectNotes(ctx, q, o.Paging); return },
		func() (err error) { p.TagCoverage, err = tagCoverage(ctx, q); return },
		func() (err error) { p.Genres, err = genreCounts(ctx, q, o.Paging); return },
		func() (err error) { p.Decades, err = decadeCounts(ctx, q); return },
		func() (err error) { p.RecentSaves, err = recentSaves(ctx, q, o.Paging); return },
		func() (err error) { p.OnRepeat, err = onRepeat(ctx, q, o.AsOf, o.Paging); return },
		func() (err error) { p.TopAffinity, err = topAffinity(ctx, q, o.Paging); return },
		func() (err error) { p.PlaylistsBySize, err = playlistsBySize(ctx, q, o.Paging); return },
		func() (err error) { p.PlayGaps, err = recentPlayGaps(ctx, q, o.AsOf); return },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return nil, err
		}
	}
	if p.Gaps, err = profileGaps(ctx, q, p, o.Actions); err != nil {
		return nil, err
	}
	return p, nil
}

func libraryCounts(ctx context.Context, q Querier) (LibraryCounts, error) {
	var c LibraryCounts
	err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM saved_tracks), (SELECT count(*) FROM saved_albums),
		(SELECT count(*) FROM followed_artists), (SELECT count(*) FROM playlists WHERE removed_at IS NULL),
		(SELECT count(*) FROM playlists WHERE removed_at IS NULL AND managed = 1)`).
		Scan(&c.SavedTrackCount, &c.SavedAlbumCount, &c.FollowedArtistCount, &c.PlaylistCount, &c.ManagedPlaylistCount)
	return c, err
}

// window gives the bounds of the days before asOf, in the form plays are
// stored in (MilliTime), so they compare as strings.
func window(asOf time.Time, days int) (from, to string) {
	asOf = asOf.UTC()
	return asOf.AddDate(0, 0, -days).Format(MilliTime), asOf.Format(MilliTime)
}

func playCounts(ctx context.Context, q Querier, asOf time.Time) (PlayCounts, error) {
	c := PlayCounts{RecentWindowDays: RecentPlayDays}
	from, to := window(asOf, RecentPlayDays)
	var first sql.NullString
	err := q.QueryRowContext(ctx, `SELECT count(*), min(played_at),
		(SELECT count(*) FROM plays WHERE played_at > ? AND played_at <= ?) FROM plays`, from, to).
		Scan(&c.PlayCount, &first, &c.RecentPlayCount)
	c.FirstPlayedAt = contract.StoredTimeOrNull(first.String)
	return c, err
}
