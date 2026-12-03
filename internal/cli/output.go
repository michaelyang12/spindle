package cli

import (
	"encoding/json"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/schemas"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

const defaultLimit = 20

const narrowHint = "Narrow the search, or pass --limit N (0 for all)."

func addLimitFlag(cmd *cobra.Command, p *int) {
	cmd.Flags().IntVar(p, "limit", defaultLimit, "maximum rows to show (0 for all)")
}

// addPageFlags adds --limit (default def, 0 for no cap) and --offset.
func addPageFlags(cmd *cobra.Command, limit, offset *int, def int) {
	cmd.Flags().IntVar(limit, "limit", def, "maximum items to list (0 for all)")
	cmd.Flags().IntVar(offset, "offset", 0, "skip this many items of the ordered list")
}

// checkPage refuses a negative --limit or --offset.
func checkPage(cmd *cobra.Command, limit, offset int) error {
	switch {
	case limit < 0:
		return usageError(cmd, fmt.Errorf("--limit must be 0 (no cap) or more, not %d", limit))
	case offset < 0:
		return usageError(cmd, fmt.Errorf("--offset must be 0 or more, not %d", offset))
	}
	return nil
}

// writeJSON prints one compact JSON document per command.
func (a *app) writeJSON(v any) error {
	return writeJSONTo(a.stdout, v)
}

// writeResult writes a command's JSON result, or, when the command failed
// part way (runErr), keeps the result as the error's partial so that stdout
// stays empty (the one-document rule).
func (a *app) writeResult(schema string, out any, runErr error) error {
	if runErr != nil {
		a.partial = &contract.Partial{Schema: schemas.OutputURN(schema), Data: out}
		return runErr
	}
	return a.writeJSON(out)
}

func writeJSONTo(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// printList prints rows as a table, or the list envelope as JSON. total is
// how many rows exist before limiting; when more exist than are shown, the
// hint says how to narrow the search.
func printList[T any](a *app, cols []string, rows [][]string, items []T, total int, hint string) error {
	if hint == "" {
		hint = narrowHint
	}
	if a.jsonOut {
		return a.writeJSON(store.NewList(items, total, hint))
	}
	a.printRows(cols, rows, total, hint)
	return nil
}

// printRows prints a table and, when rows were cut, the narrowing footer.
func (a *app) printRows(cols []string, rows [][]string, total int, hint string) {
	if len(rows) == 0 {
		fmt.Fprintln(a.stdout, a.color.dim("(no results)"))
		return
	}
	a.printTable(cols, rows)
	if total > len(rows) {
		fmt.Fprintln(a.stdout, a.color.dim(fmt.Sprintf("%d of %d shown. %s", len(rows), total, hint)))
	}
}

// clipAt is the widest a clippable cell gets when the terminal width is
// unknown (pipes, files, agents).
const clipAt = 48

// tableColumn is how one column is laid out: IDs, URIs and counts are
// copied verbatim, so they are never clipped; numbers are right-aligned; a
// wrapped column continues on the next lines instead of being clipped.
type tableColumn struct {
	header   string
	verbatim bool
	right    bool
	wrap     bool
	width    int
}

func idColumn(h string) bool {
	return strings.HasSuffix(h, "ID") || strings.HasSuffix(h, "URI")
}

var number = regexp.MustCompile(`^[-+]?\d+(\.\d+)?(/\d+)?$`)

// printTable prints aligned columns sized by display width. On a terminal
// the table is fitted to its width: the last column wraps and the other
// text columns are clipped as little as possible. Elsewhere text columns
// are clipped at clipAt columns.
func (a *app) printTable(cols []string, rows [][]string) {
	n := len(cols)
	for _, r := range rows {
		n = max(n, len(r))
	}
	cells := make([][]string, len(rows))
	for i, r := range rows {
		cells[i] = make([]string, n)
		for j, c := range r {
			cells[i][j] = oneLine(c)
		}
	}
	if len(cells) > 0 {
		cols, cells = dropEmptyColumns(cols, cells)
		n = len(cells[0])
	}
	spec := make([]tableColumn, n)
	for j := range spec {
		h := ""
		if j < len(cols) {
			h = cols[j]
		}
		c := tableColumn{header: h, verbatim: idColumn(h) || h == "COUNTS", right: h == "MOVE"}
		numeric, seen := true, false
		for _, r := range cells {
			if r[j] != "" {
				seen = true
				numeric = numeric && number.MatchString(r[j])
			}
		}
		c.right = c.right || (numeric && seen)
		if h == strings.ToUpper(h) {
			c.header = strings.ReplaceAll(h, "_", " ")
		}
		c.width = textWidth(c.header)
		for _, r := range cells {
			c.width = max(c.width, textWidth(r[j]))
		}
		spec[j] = c
	}
	a.fitColumns(spec)
	headers := make([]string, n)
	for j, c := range spec {
		headers[j] = c.header
	}
	if len(cols) > 0 {
		a.tableRow(spec, headers, func(_ int, v string) string { return a.color.bold(v) })
	}
	for _, r := range cells {
		a.tableRow(spec, r, func(j int, v string) string { return a.styleCell(cols, j, v) })
	}
}

// dropEmptyColumns leaves out spindle's own columns (upper-case headers)
// that no row has a value in; columns a spindle sql query asked for stay.
func dropEmptyColumns(cols []string, cells [][]string) ([]string, [][]string) {
	var keep []int
	for j := range cells[0] {
		asked := j < len(cols) && cols[j] != strings.ToUpper(cols[j])
		if asked || slices.ContainsFunc(cells, func(r []string) bool { return r[j] != "" }) {
			keep = append(keep, j)
		}
	}
	if len(keep) == len(cells[0]) {
		return cols, cells
	}
	pick := func(r []string) []string {
		out := make([]string, 0, len(keep))
		for _, j := range keep {
			if j < len(r) {
				out = append(out, r[j])
			} else {
				out = append(out, "")
			}
		}
		return out
	}
	for i, r := range cells {
		cells[i] = pick(r)
	}
	if len(cols) > 0 {
		cols = pick(cols)
	}
	return cols, cells
}

// tableRow prints one row, and the continuation lines of a wrapped cell.
func (a *app) tableRow(spec []tableColumn, r []string, styleCell func(j int, v string) string) {
	end := -1
	for j := len(r) - 1; j >= 0; j-- {
		if r[j] != "" {
			end = j
			break
		}
	}
	var b strings.Builder
	var more []string
	indent := 0
	for j := 0; j <= end; j++ {
		c := spec[j]
		v := r[j]
		switch {
		case c.wrap:
			lines := wrapText(v, c.width)
			v, more = lines[0], lines[1:]
		case !c.verbatim:
			v = clipWidth(v, c.width)
		}
		gap := strings.Repeat(" ", max(c.width-textWidth(v), 0))
		if v != "" {
			v = styleCell(j, v)
		}
		if j > 0 {
			b.WriteString("  ")
			indent += 2
		}
		switch {
		case c.right:
			b.WriteString(gap + v)
		case j == end:
			b.WriteString(v)
		default:
			b.WriteString(v + gap)
		}
		if j < end {
			indent += c.width
		}
	}
	fmt.Fprintln(a.stdout, b.String())
	for _, l := range more {
		fmt.Fprintln(a.stdout, strings.Repeat(" ", indent)+styleCell(end, l))
	}
}

// wrapText breaks s into lines of at most n columns at spaces, splitting
// words longer than a line.
func wrapText(s string, n int) []string {
	if n <= 0 || textWidth(s) <= n {
		return []string{s}
	}
	var lines []string
	cur := ""
	for _, w := range strings.Fields(s) {
		for textWidth(w) > n {
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			head := cutWidth(w, n)
			if head == "" {
				_, size := utf8.DecodeRuneInString(w)
				head = w[:size]
			}
			lines = append(lines, head)
			w = w[len(head):]
		}
		switch {
		case cur == "":
			cur = w
		case textWidth(cur)+1+textWidth(w) <= n:
			cur += " " + w
		default:
			lines = append(lines, cur)
			cur = w
		}
	}
	if cur != "" || len(lines) == 0 {
		lines = append(lines, cur)
	}
	return lines
}

// cutWidth is the longest prefix of s that fits in n columns.
func cutWidth(s string, n int) string {
	used := 0
	for i, r := range s {
		used += runeWidth(r)
		if used > n {
			return s[:i]
		}
	}
	return s
}

// fitColumns sizes the columns. Off a terminal, text columns are clipped at
// clipAt. On a terminal that the table overflows, a text last column wraps
// and keeps what room is left (at least wrapMin), and the other text
// columns are clipped to the widest common cap that makes the row fit.
func (a *app) fitColumns(spec []tableColumn) {
	if a.width <= 0 {
		for j, c := range spec {
			if !c.verbatim {
				spec[j].width = min(c.width, clipAt)
			}
		}
		return
	}
	const wrapMin = 24
	used := 2 * (len(spec) - 1)
	for _, c := range spec {
		used += c.width
	}
	if used <= a.width || len(spec) == 0 {
		return
	}
	last := &spec[len(spec)-1]
	reserve := 0
	if !last.right {
		last.wrap = true
		reserve = min(last.width, wrapMin)
	}
	flexible := func(j int) bool {
		c := spec[j]
		return !c.verbatim && !c.right && !c.wrap
	}
	floor := func(c tableColumn, limit int) int {
		return min(c.width, max(limit, textWidth(c.header), 8))
	}
	total := func(limit int) int {
		sum := 2*(len(spec)-1) + reserve
		for j, c := range spec {
			switch {
			case c.wrap:
			case flexible(j):
				sum += floor(c, limit)
			default:
				sum += c.width
			}
		}
		return sum
	}
	widest := 0
	for _, c := range spec {
		widest = max(widest, c.width)
	}
	lo, hi := 0, widest
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if total(mid) <= a.width {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	for j, c := range spec {
		if flexible(j) {
			spec[j].width = floor(c, lo)
		}
	}
	if last.wrap {
		last.width = max(a.width-(total(lo)-reserve), reserve)
	}
}

// styleCell colours a table cell by its column and value.
func (a *app) styleCell(cols []string, j int, v string) string {
	s := a.color
	h := ""
	if j < len(cols) {
		h = cols[j]
	}
	if idColumn(h) || h == "#" || h == "TYPE" {
		return s.dim(v)
	}
	switch h {
	case "STATUS", "RESULT":
		switch {
		case v == "ok":
			return s.green(v)
		case v == "running":
			return s.yellow(v)
		}
		return s.red(v)
	case "MANAGED", "PUBLIC":
		if v == "yes" {
			return s.green(v)
		}
		return s.dim(v)
	case "MOVE":
		switch {
		case v == "new":
			return s.cyan(v)
		case strings.HasPrefix(v, "+"):
			return s.green(v)
		case strings.HasPrefix(v, "-"):
			return s.red(v)
		}
		return s.dim(v)
	case "KIND":
		return kindColor(s, v)
	case "QUALITY":
		switch v {
		case "exact":
			return s.green(v)
		case "close":
			return s.yellow(v)
		}
		return s.red(v)
	case "SOURCE":
		if v == "default" {
			return s.dim(v)
		}
	case "":
		if v == "unchanged" {
			return s.dim(v)
		}
		return s.cyan(v)
	}
	return v
}

// kindColor gives each vocabulary kind its own colour.
func kindColor(s style, kind string) string {
	return kindStyle(s, kind)(kind)
}

// kindStyle is the colour of a vocabulary kind, for its tags too.
func kindStyle(s style, kind string) func(string) string {
	switch kind {
	case "mood":
		return s.magenta
	case "energy":
		return s.yellow
	case "context":
		return s.cyan
	case "genre":
		return s.blue
	}
	return func(t string) string { return t }
}

// printFields prints label/value pairs, skipping empty values. Values may
// carry colour; labels are dimmed.
func (a *app) printFields(pairs ...string) {
	w := 0
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			w = max(w, textWidth(pairs[i]))
		}
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			continue
		}
		fmt.Fprintf(a.stdout, "%s  %s\n", a.color.dim(pad(pairs[i], w, false)), oneLine(pairs[i+1]))
	}
}

// sectionTitle heads one part of a longer report: "Stale playlists (2):
// detail".
func (a *app) sectionTitle(title string, n int, detail string) string {
	t := a.color.heading(title) + a.color.dim(fmt.Sprintf(" (%d)", n))
	if detail != "" {
		t += a.color.dim(": " + detail)
	}
	return t
}

// warn prints a warning line on stdout.
func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.stdout, "%s %s\n", a.color.yellow("warning:"), fmt.Sprintf(format, args...))
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clip(s string, n int) string {
	return clipWidth(oneLine(s), n)
}

func duration(ms int) string {
	d := time.Duration(ms) * time.Millisecond
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// shellQuote quotes s for a POSIX shell when it contains anything beyond
// plain word characters.
func shellQuote(s string) string { return store.ShellQuote(s) }
