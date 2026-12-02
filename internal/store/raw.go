package store

import (
	"bytes"
	"encoding/json"

	"github.com/michaelyang12/spindle/internal/spotify"
)

// Raw columns keep what Spotify sent minus what spindle stores elsewhere:
// fields held in columns or linked tables, and the links rebuilt from the ID
// (uri, href, external_urls, type). Fields spindle does not model stay,
// including any Spotify adds later. Migration 0008 applies the same rules to
// rows stored before them.

var rebuilt = []string{"external_urls", "href", "uri", "type"}

// trimJSON returns the JSON object raw with drop applied to its fields, or
// raw unchanged when it is not an object.
func trimJSON(raw json.RawMessage, drop func(m map[string]json.RawMessage)) string {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m == nil {
		return string(raw)
	}
	drop(m)
	b, err := encode(m)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// encode marshals v without escaping <, > and &, as Spotify sent them.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func remove(m map[string]json.RawMessage, keys ...string) {
	for _, k := range keys {
		delete(m, k)
	}
}

// allLinked reports whether every artist has an ID, so the link tables hold
// them all.
func allLinked(artists []spotify.SimpleArtist) bool {
	for _, a := range artists {
		if a.ID == "" {
			return false
		}
	}
	return true
}

// removeNested drops keys from the object under field, and the field itself
// once nothing is left in it.
func removeNested(m map[string]json.RawMessage, field string, keys ...string) {
	var sub map[string]json.RawMessage
	if json.Unmarshal(m[field], &sub) != nil || sub == nil {
		return
	}
	remove(sub, keys...)
	if len(sub) == 0 {
		delete(m, field)
		return
	}
	if b, err := encode(sub); err == nil {
		m[field] = b
	}
}

func trackRaw(t *spotify.Track) string {
	return trimJSON(t.Raw, func(m map[string]json.RawMessage) {
		remove(m, rebuilt...)
		remove(m, "id", "name", "duration_ms", "explicit", "disc_number", "track_number")
		removeNested(m, "external_ids", "isrc")
		if t.Album.ID != "" {
			delete(m, "album")
		}
		if allLinked(t.Artists) {
			delete(m, "artists")
		}
	})
}

func albumRaw(a *spotify.Album) string {
	return trimJSON(a.Raw, func(m map[string]json.RawMessage) {
		remove(m, rebuilt...)
		remove(m, "id", "name", "album_type", "release_date", "total_tracks")
		if allLinked(a.Artists) {
			delete(m, "artists")
		}
	})
}

func artistRaw(a *spotify.Artist) string {
	return trimJSON(a.Raw, func(m map[string]json.RawMessage) {
		remove(m, rebuilt...)
		remove(m, "id", "name", "genres")
	})
}

// playlistRaw keeps the snapshot_id Spotify reported, which can be newer
// than the column's (the snapshot whose items are stored), and the owner's
// display name.
func playlistRaw(p *spotify.Playlist) string {
	return trimJSON(p.Raw, func(m map[string]json.RawMessage) {
		remove(m, rebuilt...)
		remove(m, "id", "name", "description", "public", "collaborative", "items", "tracks")
		removeNested(m, "owner", append(rebuilt, "id")...)
	})
}
