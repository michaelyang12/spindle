package spotify

import (
	"strings"
	"sync"
)

// Quota buckets. Spotify groups endpoints into buckets that share a quota
// (per developer account, over what behaves like a rolling 24 hours) but
// does not publish the groups, so these follow spindle's own use: a quota
// error on one group pauses only what uses that group.
const (
	BucketPlaylists = "playlists" // /me/playlists, /playlists/...
	BucketLibrary   = "library"   // /me/tracks, /me/albums, /me/following, /me/library
	BucketPlays     = "plays"     // /me/player/...
	BucketTop       = "top"       // /me/top/...
	BucketCatalog   = "catalog"   // /artists, /tracks, /albums, /search
)

// Buckets lists every bucket.
var Buckets = []string{BucketPlaylists, BucketLibrary, BucketPlays, BucketTop, BucketCatalog}

// BucketOf names the quota bucket of an API path ("/me/playlists"). /me
// (the account) has none: which bucket it counts against is unknown, so a
// quota error on it pauses everything.
func BucketOf(path string) string {
	switch {
	case path == "/me/playlists" || strings.HasPrefix(path, "/playlists/"):
		return BucketPlaylists
	case strings.HasPrefix(path, "/me/player"):
		return BucketPlays
	case strings.HasPrefix(path, "/me/top"):
		return BucketTop
	case strings.HasPrefix(path, "/me/"):
		return BucketLibrary
	case path == "/me":
		return ""
	}
	return BucketCatalog
}

// bucketCounts counts successful requests per bucket.
type bucketCounts struct {
	mu sync.Mutex
	n  map[string]int64
}

func (b *bucketCounts) add(bucket string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n == nil {
		b.n = map[string]int64{}
	}
	b.n[bucket]++
}

func (b *bucketCounts) get(bucket string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n[bucket]
}

// Answered reports how many requests in bucket Spotify answered without a
// rate limit (any status but 429): proof that the bucket is not blocked.
func (c *Client) Answered(bucket string) int64 { return c.answered.get(bucket) }

// AnsweredAny reports how many requests Spotify answered without a rate
// limit, in any bucket or none (/me).
func (c *Client) AnsweredAny() int64 {
	n := c.answered.get("")
	for _, b := range Buckets {
		n += c.answered.get(b)
	}
	return n
}
