package store

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// CheckReadOnlyQuery allows exactly one statement that starts with SELECT,
// WITH, VALUES or EXPLAIN. The connection is read-only, but VACUUM INTO and
// ATTACH can still create files, and spindle may run without prompts.
func CheckReadOnlyQuery(q string) error {
	body, rest, err := SplitStatement(q)
	if err != nil {
		return err
	}
	if strings.TrimSpace(rest) != "" {
		return errors.New("sql runs one statement; remove everything after the first ';'")
	}
	word := strings.ToUpper(firstWord(body))
	switch word {
	case "SELECT", "WITH", "VALUES", "EXPLAIN":
		return nil
	case "":
		return errors.New("empty query")
	}
	return fmt.Errorf("sql only runs SELECT, WITH, VALUES or EXPLAIN queries, not %s", word)
}

// SplitStatement returns the first statement with comments blanked out, and
// whatever follows its terminating semicolon (comments and whitespace only
// are allowed there).
func SplitStatement(q string) (string, string, error) {
	var b strings.Builder
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case c == '\'' || c == '"' || c == '`' || c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			j := i + 1
			for j < len(q) && q[j] != end {
				j++
			}
			if j >= len(q) {
				return "", "", errors.New("unterminated quote in query")
			}
			b.WriteString(q[i : j+1])
			i = j
		case c == '-' && i+1 < len(q) && q[i+1] == '-':
			for i < len(q) && q[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(q) && q[i+1] == '*':
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return "", "", errors.New("unterminated comment in query")
			}
			i += end + 3
			b.WriteByte(' ')
		case c == ';':
			rest, _, err := SplitStatement(q[i+1:])
			return b.String(), rest, err
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), "", nil
}

func firstWord(s string) string {
	s = strings.TrimLeftFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '(' })
	end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	if end < 0 {
		return s
	}
	return s[:end]
}
