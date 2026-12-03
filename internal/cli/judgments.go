package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const subjectHelp = `A subject is a Spotify URI or URL, or <type>:<ref> where type is track,
artist, album or playlist and ref is an ID or a name as for spindle show
(for tracks and albums, "artist - title"). Pass - to read subjects from
stdin, one per line (blank lines and lines starting with # are skipped),
for example from spindle sql --raw "SELECT 'track:' || id FROM ...".`

const vocabHelp = `Kinds: mood is the feeling (warm, dark), energy the intensity on one
scale (low < mid < high < peak; one per subject, so adding one replaces the
last), context when to play it (focus, dinner), genre a broad bucket (spindle
profile and top tags count genres from these). Tags are not inherited: an artist's tag
does not apply to its tracks. "-" and "_" read as spaces (late-night is late
night); quote multi-word tags and r&b in the shell.`

// spotifyRef extracts the type and ID from a Spotify URI or open.spotify.com
// URL.
func spotifyRef(s string) (kind, id string, ok bool) {
	if k, id, ok := spotify.ParseURI(s); ok {
		return k, id, true
	}
	u, err := url.Parse(s)
	if err != nil || !strings.HasSuffix(u.Host, "spotify.com") {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && strings.HasPrefix(parts[0], "intl-") {
		parts = parts[1:]
	}
	if len(parts) < 2 || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// parseSubject turns a subject argument into a library item.
func parseSubject(cmd *cobra.Command, q store.Querier, s string) (store.Subject, error) {
	s = strings.TrimSpace(s)
	typ, ref := "", s
	if t, r, ok := strings.Cut(s, ":"); ok && slices.Contains(store.SubjectTypes, t) {
		typ, ref = t, strings.TrimSpace(r)
	}
	if kind, id, ok := spotifyRef(ref); ok {
		switch {
		case !slices.Contains(store.SubjectTypes, kind):
			return store.Subject{}, usageError(cmd, fmt.Errorf("%q is a %s; only a %s can be judged", s, kind, strings.Join(store.SubjectTypes, ", ")))
		case typ != "" && kind != typ:
			return store.Subject{}, usageError(cmd, fmt.Errorf("%q is a %s, not a %s", s, kind, typ))
		}
		return store.ResolveSubject(cmd.Context(), q, kind, "spotify:"+kind+":"+id)
	}
	if typ == "" || ref == "" {
		return store.Subject{}, usageError(cmd, fmt.Errorf("subject %q is not a Spotify URI or URL, or <type>:<ref> such as track:\"Khruangbin - Maria También\"", s))
	}
	return store.ResolveSubject(cmd.Context(), q, typ, ref)
}

// readLines returns stdin's non-blank lines that are not # comments, with
// their line numbers.
func readLines(r io.Reader) ([]string, []int, error) {
	var lines []string
	var nums []int
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if line := strings.TrimSpace(sc.Text()); line != "" && !strings.HasPrefix(line, "#") {
			lines, nums = append(lines, line), append(nums, n)
		}
	}
	return lines, nums, sc.Err()
}

// readSubjectRefs gathers subject arguments, reading stdin's lines for "-",
// with where each came from (argument n, stdin line n). It runs before the
// write transaction, so the lock is never held while stdin is read.
func readSubjectRefs(cmd *cobra.Command, args []string) (refs []string, where []*contract.Location, err error) {
	return readInputs(cmd, args, "subjects")
}

// readInputs reads arguments, with - standing for stdin's non-blank lines,
// and where each came from. what names the inputs in the error for empty
// stdin.
func readInputs(cmd *cobra.Command, args []string, what string) (refs []string, where []*contract.Location, err error) {
	if stdins := len(slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s != "-" })); stdins > 1 {
		return nil, nil, usageError(cmd, errors.New("- (stdin) may be given once"))
	}
	for i, arg := range args {
		if arg != "-" {
			refs, where = append(refs, arg), append(where, contract.ArgLocation(i))
			continue
		}
		lines, nums, err := readLines(cmd.InOrStdin())
		if err != nil {
			return nil, nil, err
		}
		if len(lines) == 0 {
			return nil, nil, usageError(cmd, fmt.Errorf("no %s given (stdin was empty)", what))
		}
		for j, l := range lines {
			refs, where = append(refs, l), append(where, contract.LineLocation("", nums[j], ""))
		}
	}
	return refs, where, nil
}

// resolveSubjects resolves subject refs from readSubjectRefs through q
// (the write transaction, so what is resolved is what gets written). Every
// bad subject is reported, with its argument or stdin line.
func resolveSubjects(cmd *cobra.Command, q store.Querier, refs []string, where []*contract.Location) ([]store.Subject, error) {
	var out []store.Subject
	var problems []problem
	var first error
	for i, r := range refs {
		s, err := parseSubject(cmd, q, r)
		if err != nil {
			if first == nil {
				first = err
			}
			problems = append(problems, newProblem(where[i], err))
			continue
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	switch {
	case len(problems) == 0:
		return out, nil
	case len(refs) == 1:
		return nil, first
	}
	return nil, &batchError{msg: fmt.Sprintf("%d of %d subjects could not be used; nothing was recorded", len(problems), len(refs)),
		problems: problems, fix: "spindle find <name>", note: "fix or drop those subjects, then rerun"}
}

// splitSubjects splits arguments into the leading subjects (anything with a
// ":", or - for stdin) and the tags after them. Tags never contain ":".
func splitSubjects(args []string) (subs, tags []string) {
	i := 0
	for i < len(args) && (args[i] == "-" || strings.Contains(args[i], ":")) {
		i++
	}
	return args[:i], args[i:]
}
