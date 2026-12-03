package planfile

import "github.com/michaelyang12/spindle/internal/contract"

// Contract is the problem in the contract's shape, located in the plan
// read from src. Actions are left to the caller, which knows the commands.
func (p Problem) Contract(src contract.PlanSource) contract.Problem {
	var cp contract.Problem
	if p.Severity == "warning" {
		cp = contract.NewWarning(contract.Code(p.Code), p.Message)
	} else {
		cp = contract.NewProblem(contract.Code(p.Code), p.Message, nil)
	}
	loc := &contract.Location{Source: src.Kind, Path: src.Path, Pointer: p.Pointer}
	if loc.Source == "" {
		loc.Source = "stdin"
	}
	if p.Line > 0 {
		line, col := p.Line, p.Column
		loc.Line, loc.Column = &line, &col
	}
	cp.Location = loc
	for _, r := range p.Related {
		ptr := r
		cp.Related = append(cp.Related, contract.Location{Source: loc.Source, Path: src.Path, Pointer: &ptr})
	}
	if p.Phase != "" {
		phase := p.Phase
		cp.Phase = &phase
	}
	cp.Value, cp.Match = p.Value, p.Match
	if p.Details != nil {
		cp.Details = p.Details
	}
	return cp
}
