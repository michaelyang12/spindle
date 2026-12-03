package planfile

import (
	"slices"
	"strconv"
	"strings"
)

// Sort orders problems as docs/contract/errors.md requires: by line, then
// pointer segment by segment (array indexes numerically). Syntax problems,
// with no pointer, come first on their line.
func Sort(ps []Problem) {
	slices.SortStableFunc(ps, func(a, b Problem) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return ComparePointers(ptrOf(a), ptrOf(b))
	})
}

func ptrOf(p Problem) string {
	if p.Pointer == nil {
		return ""
	}
	return *p.Pointer
}

// ComparePointers orders JSON Pointers segment by segment, numeric segments
// by value.
func ComparePointers(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == bs[i] {
			continue
		}
		ai, aerr := strconv.Atoi(as[i])
		bi, berr := strconv.Atoi(bs[i])
		if aerr == nil && berr == nil {
			return ai - bi
		}
		return strings.Compare(as[i], bs[i])
	}
	return len(as) - len(bs)
}
