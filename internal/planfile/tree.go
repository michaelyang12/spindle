package planfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// kind is a JSON type, named as JSON Schema names them.
type kind string

const (
	kObject  kind = "object"
	kArray   kind = "array"
	kString  kind = "string"
	kNumber  kind = "number"
	kBoolean kind = "boolean"
	kNull    kind = "null"
)

// node is a parsed JSON value with the byte offset where it starts, so a
// problem can name its line and column.
type node struct {
	kind    kind
	off     int
	members []member // objects, in document order
	items   []*node  // arrays
	str     string
	num     json.Number
	boolean bool
}

type member struct {
	key string
	val *node
}

// get is the value of key, or nil.
func (n *node) get(key string) *node {
	for _, m := range n.members {
		if m.key == key {
			return m.val
		}
	}
	return nil
}

// integer reports the value of a number without a fraction or exponent.
func (n *node) integer() (int, bool) {
	if n.kind != kNumber {
		return 0, false
	}
	i, err := strconv.Atoi(n.num.String())
	return i, err == nil
}

// typeName is the JSON type of n; integers are "integer".
func (n *node) typeName() string {
	if _, ok := n.integer(); ok {
		return "integer"
	}
	return string(n.kind)
}

// value is n as plain Go data, for a problem's value.
func (n *node) value() any {
	switch n.kind {
	case kString:
		return n.str
	case kNumber:
		if i, ok := n.integer(); ok {
			return i
		}
		f, _ := n.num.Float64()
		return f
	case kBoolean:
		return n.boolean
	case kArray:
		out := make([]any, len(n.items))
		for i, it := range n.items {
			out[i] = it.value()
		}
		return out
	case kObject:
		out := make(map[string]any, len(n.members))
		for _, m := range n.members {
			out[m.key] = m.val.value()
		}
		return out
	}
	return nil
}

// SyntaxError is JSON that does not parse, at a 1-based line and column.
type SyntaxError struct {
	Msg          string
	Line, Column int
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("line %d, column %d: %s", e.Line, e.Column, e.Msg)
}

// parseTree reads exactly one JSON value.
func parseTree(data []byte) (*node, error) {
	if bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) {
		return nil, &SyntaxError{Msg: "the file starts with a byte-order mark; save it as UTF-8 without one", Line: 1, Column: 1}
	}
	if !utf8.Valid(data) {
		off := 0
		for off < len(data) {
			r, size := utf8.DecodeRune(data[off:])
			if r == utf8.RuneError && size <= 1 {
				break
			}
			off += size
		}
		line, col := lineCol(data, off)
		return nil, &SyntaxError{Msg: "invalid UTF-8", Line: line, Column: col}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t := &treeReader{dec: dec, data: data}
	root, err := t.value()
	if err == nil {
		if _, err2 := dec.Token(); err2 != io.EOF {
			off := skipSpace(data, int(dec.InputOffset()))
			line, col := lineCol(data, off)
			return nil, &SyntaxError{Msg: "more than one JSON value", Line: line, Column: col}
		}
		return root, nil
	}
	var se *SyntaxError
	if errors.As(err, &se) {
		return nil, se
	}
	off := int(dec.InputOffset())
	var jse *json.SyntaxError
	if errors.As(err, &jse) {
		off = int(jse.Offset)
	}
	msg := strings.TrimPrefix(err.Error(), "json: ")
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		msg, off = "unexpected end of the file", len(data)
	}
	line, col := lineCol(data, off)
	return nil, &SyntaxError{Msg: msg, Line: line, Column: col}
}

type treeReader struct {
	dec  *json.Decoder
	data []byte
}

func (t *treeReader) value() (*node, error) {
	start := skipSpace(t.data, int(t.dec.InputOffset()))
	tok, err := t.dec.Token()
	if err != nil {
		return nil, err
	}
	n := &node{off: start}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			n.kind = kObject
			seen := map[string]bool{}
			for t.dec.More() {
				keyOff := skipSpace(t.data, int(t.dec.InputOffset()))
				kt, err := t.dec.Token()
				if err != nil {
					return nil, err
				}
				key := kt.(string)
				if seen[key] {
					line, col := lineCol(t.data, keyOff)
					return nil, &SyntaxError{Msg: fmt.Sprintf("key %q appears twice in one object", key), Line: line, Column: col}
				}
				seen[key] = true
				val, err := t.value()
				if err != nil {
					return nil, err
				}
				n.members = append(n.members, member{key, val})
			}
		case '[':
			n.kind = kArray
			n.items = []*node{}
			for t.dec.More() {
				it, err := t.value()
				if err != nil {
					return nil, err
				}
				n.items = append(n.items, it)
			}
		default:
			line, col := lineCol(t.data, start)
			return nil, &SyntaxError{Msg: fmt.Sprintf("unexpected %q", rune(v)), Line: line, Column: col}
		}
		if _, err := t.dec.Token(); err != nil {
			return nil, err
		}
	case string:
		n.kind, n.str = kString, v
	case json.Number:
		n.kind, n.num = kNumber, v
	case bool:
		n.kind, n.boolean = kBoolean, v
	case nil:
		n.kind = kNull
	}
	return n, nil
}

// skipSpace moves past whitespace and the separators between JSON values.
func skipSpace(data []byte, off int) int {
	for off < len(data) {
		switch data[off] {
		case ' ', '\t', '\n', '\r', ',', ':':
			off++
		default:
			return off
		}
	}
	return off
}

// lineCol is the 1-based line and column (in code points) of a byte offset.
func lineCol(data []byte, off int) (int, int) {
	off = min(max(off, 0), len(data))
	before := data[:off]
	line := bytes.Count(before, []byte("\n")) + 1
	start := bytes.LastIndexByte(before, '\n') + 1
	return line, utf8.RuneCount(before[start:]) + 1
}
