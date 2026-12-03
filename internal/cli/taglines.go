package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/jsontree"
	"github.com/michaelyang12/spindle/internal/store"
)

// tagLineSpec is a tag apply line (urn:spindle:tag-apply-line:1) that
// passed the schema checks.
type tagLineSpec struct {
	index   int // among value lines
	num     int
	subject string
	add     []string
	remove  []string
	reason  string
}

// parseTagLines checks each line against the tag apply line schema,
// adding problems to in; it returns the lines that passed.
func parseTagLines(in *lineInput) []tagLineSpec {
	var out []tagLineSpec
	for i, l := range in.lines {
		n := l.node
		if n.Kind != jsontree.Object {
			in.wrongType(l.num, n, "", "an object with subject, add, remove and reason")
			continue
		}
		before := len(in.probs)
		in.closed(l.num, n, "", "version", "subject", "add", "remove", "reason")
		spec := tagLineSpec{index: i, num: l.num}
		if v := n.Get("subject"); v == nil {
			in.add(contract.MissingField, l.num, "", "the line needs a subject", nil)
		} else {
			spec.subject, _ = in.subjectRef(l.num, v, "/subject")
		}
		for _, f := range []struct {
			key string
			dst *[]string
		}{{"add", &spec.add}, {"remove", &spec.remove}} {
			if v := n.Get(f.key); v != nil {
				*f.dst, _ = in.stringList(l.num, v, "/"+f.key)
			}
		}
		switch v := n.Get("reason"); {
		case v == nil:
			in.add(contract.ReasonRequired, l.num, "", "the line needs a reason: say why, so the judgment can be reviewed later", nil)
		case v.Kind != jsontree.String:
			in.wrongType(l.num, v, "/reason", "a string")
		case strings.TrimSpace(v.Str) == "":
			in.add(contract.ReasonRequired, l.num, "/reason", "the reason is blank: say why, so the judgment can be reviewed later", v.Str)
		default:
			spec.reason = v.Str
		}
		if n.Get("add") == nil && n.Get("remove") == nil || len(spec.add) == 0 && len(spec.remove) == 0 && len(in.probs) == before {
			in.add(contract.NoChanges, l.num, "", "the line has no tags to add or remove", nil)
		}
		if len(in.probs) == before {
			out = append(out, spec)
		}
	}
	return out
}

// tagLineError refuses a tag apply batch.
func tagLineError(problems []problem, lines int) error {
	return &batchError{msg: fmt.Sprintf("%s in %s; nothing was recorded", plural(len(problems), "problem", "problems"), plural(lines, "line", "lines")),
		problems: sortProblems(problems), fix: "spindle tag apply --help",
		note: "fix those lines and rerun; subjects resolve as in spindle show, tags as in spindle vocab ls"}
}

// resolveTagLines resolves each line's subject and tags through q and
// checks the energy, overlap and duplicate rules, returning one request per
// line, or an error listing every problem.
func resolveTagLines(cmd *cobra.Command, q store.Querier, in *lineInput, specs []tagLineSpec) ([]tagRequest, error) {
	var out []tagRequest
	var problems []problem
	type seen struct{ num int }
	subjects := map[string]seen{}
	for _, sp := range specs {
		before := len(problems)
		loc := func(ptr string) *contract.Location { return contract.LineLocation(in.path, sp.num, ptr) }
		sub, m, err := parseSubject(cmd, q, sp.subject)
		if err != nil {
			problems = append(problems, newProblem(loc("/subject"), err))
		}
		req := tagRequest{subject: resolvedSubject{index: sp.index, loc: loc("/subject"), subject: sub, match: m},
			op: store.TagOp{Subject: sub, Reason: sp.reason}, tagLocs: map[string][]*contract.Location{}}
		for _, f := range []struct {
			key   string
			names []string
			dst   *[]store.ResolvedTag
		}{{"add", sp.add, &req.op.Add}, {"remove", sp.remove, &req.op.Remove}} {
			for i, name := range f.names {
				ptr := fmt.Sprintf("/%s/%d", f.key, i)
				found, err := store.LookupTags(cmd.Context(), q, []string{name})
				if err != nil {
					problems = append(problems, newProblem(loc(ptr), err))
					continue
				}
				*f.dst = append(*f.dst, found[0])
				req.tagLocs[f.key] = append(req.tagLocs[f.key], loc(ptr))
			}
		}
		if len(problems) > before {
			continue
		}
		problems = append(problems, tagRuleProblems(req)...)
		key := sub.Type + ":" + sub.ID
		if first, dup := subjects[key]; dup {
			p := contract.NewProblem(contract.DuplicateSubject, fmt.Sprintf("%s %s is also on line %d; give each subject one line", sub.Type, sub.Name, first.num), loc("/subject"))
			p.Related = append(p.Related, *contract.LineLocation(in.path, first.num, "/subject"))
			problems = append(problems, problem{ready: &p})
		} else {
			subjects[key] = seen{sp.num}
		}
		out = append(out, req)
	}
	if len(problems) > 0 {
		return nil, tagLineError(problems, len(specs))
	}
	return out, nil
}

// tagRuleProblems checks one resolved line: at most one energy tag added,
// and no tag both added and removed.
func tagRuleProblems(req tagRequest) []problem {
	var out []problem
	var energy []string
	for i, t := range req.op.Add {
		if t.Kind != "energy" {
			continue
		}
		if len(energy) > 0 && energy[0] != t.Name {
			p := contract.NewProblem(contract.MultipleEnergy, fmt.Sprintf("a subject has one energy level; %s and %s are both added", energy[0], t.Name), req.tagLocs["add"][i])
			out = append(out, problem{ready: &p})
		}
		energy = append(energy, t.Name)
	}
	for i, r := range req.op.Remove {
		for j, t := range req.op.Add {
			if t.Name == r.Name {
				p := contract.NewProblem(contract.AddRemoveOverlap, fmt.Sprintf("%q is both added and removed", r.Name), req.tagLocs["remove"][i])
				p.Related = append(p.Related, *req.tagLocs["add"][j])
				out = append(out, problem{ready: &p})
			}
		}
	}
	return out
}
