package main

import (
	_ "embed"
	"os"

	"github.com/michaelyang12/spindle/internal/cli"
)

var (
	//go:embed AGENTS.md
	agents string
	//go:embed SKILL.md
	skill string
)

func main() {
	os.Exit(cli.Execute(cli.Docs{Agents: agents, Skill: skill}))
}
