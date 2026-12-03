package planfile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Normalized is normalize(plan) of docs/contract/inputs.md: the plan's
// effect and nothing else.
func (p *Plan) Normalized() map[string]any {
	ops := make([]any, len(p.Ops))
	for i, o := range p.Ops {
		m := map[string]any{"op": o.Op}
		if o.Op == "delete" || o.Op == "restore" {
			refs := make([]any, 0, len(o.Refs()))
			for _, r := range o.Refs() {
				refs = append(refs, CanonicalPlaylist(r))
			}
			m["playlists"] = refs
		} else if o.Playlist != "" {
			m["playlist"] = CanonicalPlaylist(o.Playlist)
		}
		if o.Name != "" {
			m["name"] = o.Name
		}
		if o.Description != nil && (*o.Description != "" || o.Op != "create") {
			m["description"] = *o.Description
		}
		if o.Public != nil && *o.Public {
			m["public"] = true
		}
		if o.Tracks != nil && (len(o.Tracks) > 0 || o.Op != "create") {
			ts := make([]any, len(o.Tracks))
			for j, t := range o.Tracks {
				ts[j] = t
			}
			m["tracks"] = ts
		}
		if o.Position != nil {
			m["position"] = *o.Position
		}
		if o.AllowDuplicates {
			m["allow_duplicates"] = true
		}
		if o.AllCopies {
			m["all_copies"] = true
		}
		ops[i] = m
	}
	return map[string]any{"version": Version, "ops": ops}
}

// Hash is the plan hash: lowercase hex SHA-256 of JCS(normalize(plan)).
func (p *Plan) Hash() string {
	sum := sha256.Sum256([]byte(Canonical(p.Normalized())))
	return hex.EncodeToString(sum[:])
}

// HashDocument is the SHA-256 of a file's bytes, for audit.
func HashDocument(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HashJSON parses a plan and returns its hash, or "" when it does not parse.
func HashJSON(data []byte) string {
	p, err := Parse(data)
	if err != nil {
		return ""
	}
	return p.Hash()
}

// Canonical is the RFC 8785 (JCS) form of v, which holds maps, slices,
// strings, integers and booleans: keys sorted by UTF-16 code units, no
// whitespace, strings escaped as ECMAScript's JSON.stringify does.
func Canonical(v any) string {
	var b strings.Builder
	writeJCS(&b, v)
	return b.String()
}

func writeJCS(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case json.Number:
		b.WriteString(x.String())
	case string:
		writeJCSString(b, x)
	case []any:
		b.WriteByte('[')
		for i, it := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJCS(b, it)
		}
		b.WriteByte(']')
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		writeJCS(b, items)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return utf16Less(keys[i], keys[j]) })
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJCSString(b, k)
			b.WriteByte(':')
			writeJCS(b, x[k])
		}
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("planfile: no canonical form for %T", v))
	}
}

func writeJCSString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte("0123456789abcdef"[r>>4])
				b.WriteByte("0123456789abcdef"[r&0xf])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// utf16Less orders strings by UTF-16 code units, as JCS sorts keys.
func utf16Less(a, b string) bool {
	for a != "" && b != "" {
		ra, na := utf8.DecodeRuneInString(a)
		rb, nb := utf8.DecodeRuneInString(b)
		ua, ub := utf16First(ra), utf16First(rb)
		if ua != ub {
			return ua < ub
		}
		if ra != rb {
			return ra < rb
		}
		a, b = a[na:], b[nb:]
	}
	return len(a) < len(b)
}

// utf16First is the first UTF-16 code unit of r.
func utf16First(r rune) rune {
	if r >= 0x10000 {
		return 0xd800 + ((r - 0x10000) >> 10)
	}
	return r
}
