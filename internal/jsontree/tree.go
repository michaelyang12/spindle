// Package jsontree parses one JSON value into a tree that keeps each
// value's byte offset, so a problem can name its line and column. It
// refuses a byte-order mark, invalid UTF-8, duplicate keys and trailing
// values, which encoding/json accepts or reports without a position.
package jsontree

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

// Kind is a JSON type, named as JSON Schema names them.
type Kind string

const (
	Object  Kind = "object"
	Array   Kind = "array"
	String  Kind = "string"
	Number  Kind = "number"
	Boolean Kind = "boolean"
	Null    Kind = "null"
)

// Node is a parsed JSON value with the byte offset where it starts, so a
// problem can name its line and column.
type Node struct {
	Kind    Kind
	Off     int
	Members []Member // objects, in document order
	Items   []*Node  // arrays
	Str     string
	Num     json.Number
	Bool    bool
}

// Member is one key of an object.
type Member struct {
	Key string
	Val *Node
}

// Get is the value of key, or nil.
func (n *Node) Get(key string) *Node {
	for _, m := range n.Members {
		if m.Key == key {
			return m.Val
		}
	}
	return nil
}

// Integer reports the value of a number without a fraction or exponent.
func (n *Node) Integer() (int, bool) {
	if n.Kind != Number {
		return 0, false
	}
	i, err := strconv.Atoi(n.Num.String())
	return i, err == nil
}

// TypeName is the JSON type of n; integers are "integer".
func (n *Node) TypeName() string {
	if _, ok := n.Integer(); ok {
		return "integer"
	}
	return string(n.Kind)
}

// Value is n as plain Go data, for a problem's value.
func (n *Node) Value() any {
	switch n.Kind {
	case String:
		return n.Str
	case Number:
		if i, ok := n.Integer(); ok {
			return i
		}
		f, _ := n.Num.Float64()
		return f
	case Boolean:
		return n.Bool
	case Array:
		out := make([]any, len(n.Items))
		for i, it := range n.Items {
			out[i] = it.Value()
		}
		return out
	case Object:
		out := make(map[string]any, len(n.Members))
		for _, m := range n.Members {
			out[m.Key] = m.Val.Value()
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

// Parse reads exactly one JSON value.
func Parse(data []byte) (*Node, error) {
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
		line, col := LineCol(data, off)
		return nil, &SyntaxError{Msg: "invalid UTF-8", Line: line, Column: col}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t := &treeReader{dec: dec, data: data}
	root, err := t.Value()
	if err == nil {
		if _, err2 := dec.Token(); err2 != io.EOF {
			off := skipSpace(data, int(dec.InputOffset()))
			line, col := LineCol(data, off)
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
		// The streaming decoder's offsets vary by error; a whole-document
		// check reports the bytes read up to and including the bad one.
		var v any
		if uerr := json.Unmarshal(data, &v); errors.As(uerr, &jse) && jse.Offset > 0 {
			err, off = uerr, int(jse.Offset)-1
		} else {
			off = int(jse.Offset)
		}
	}
	msg := strings.TrimPrefix(err.Error(), "json: ")
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		msg, off = "unexpected end of the file", len(data)
	}
	line, col := LineCol(data, off)
	return nil, &SyntaxError{Msg: msg, Line: line, Column: col}
}

type treeReader struct {
	dec  *json.Decoder
	data []byte
}

func (t *treeReader) Value() (*Node, error) {
	start := skipSpace(t.data, int(t.dec.InputOffset()))
	tok, err := t.dec.Token()
	if err != nil {
		return nil, err
	}
	n := &Node{Off: start}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			n.Kind = Object
			seen := map[string]bool{}
			for t.dec.More() {
				keyOff := skipSpace(t.data, int(t.dec.InputOffset()))
				kt, err := t.dec.Token()
				if err != nil {
					return nil, err
				}
				key := kt.(string)
				if seen[key] {
					line, col := LineCol(t.data, keyOff)
					return nil, &SyntaxError{Msg: fmt.Sprintf("key %q appears twice in one object", key), Line: line, Column: col}
				}
				seen[key] = true
				val, err := t.Value()
				if err != nil {
					return nil, err
				}
				n.Members = append(n.Members, Member{key, val})
			}
		case '[':
			n.Kind = Array
			n.Items = []*Node{}
			for t.dec.More() {
				it, err := t.Value()
				if err != nil {
					return nil, err
				}
				n.Items = append(n.Items, it)
			}
		default:
			line, col := LineCol(t.data, start)
			return nil, &SyntaxError{Msg: fmt.Sprintf("unexpected %q", rune(v)), Line: line, Column: col}
		}
		if _, err := t.dec.Token(); err != nil {
			return nil, err
		}
	case string:
		n.Kind, n.Str = String, v
	case json.Number:
		n.Kind, n.Num = Number, v
	case bool:
		n.Kind, n.Bool = Boolean, v
	case nil:
		n.Kind = Null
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

// LineCol is the 1-based line and column (in code points) of a byte offset.
func LineCol(data []byte, off int) (int, int) {
	off = min(max(off, 0), len(data))
	before := data[:off]
	line := bytes.Count(before, []byte("\n")) + 1
	start := bytes.LastIndexByte(before, '\n') + 1
	return line, utf8.RuneCount(before[start:]) + 1
}
