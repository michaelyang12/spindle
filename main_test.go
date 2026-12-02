package main

import (
	"strings"
	"testing"
)

func TestEmbeddedDocs(t *testing.T) {
	if !strings.HasPrefix(docs.Agents, "# Using spindle\n") || !strings.Contains(agents, contributing) || strings.Contains(docs.Agents, contributing) {
		t.Fatalf("agents topic: %.40q ... %q", docs.Agents, docs.Agents[max(0, len(docs.Agents)-60):])
	}
	if !strings.HasPrefix(docs.Skill, "---\nname: spindle\n") {
		t.Fatalf("skill topic: %.40q", docs.Skill)
	}
}
