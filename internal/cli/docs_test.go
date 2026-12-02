package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// shellWords splits a command line the way the docs write them: quotes
// group words, and unquoted | and && separate commands.
func shellWords(line string) [][]string {
	var cmds [][]string
	var cur []string
	var word strings.Builder
	var quote rune
	inWord := false
	flush := func() {
		if inWord {
			cur = append(cur, word.String())
		}
		word.Reset()
		inWord = false
	}
	for _, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == ' ' || r == '\n' || r == '\t':
			flush()
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	flush()
	var seg []string
	for _, w := range cur {
		if w == "|" || w == "&&" {
			cmds, seg = append(cmds, seg), nil
			continue
		}
		seg = append(seg, w)
	}
	return append(cmds, seg)
}

func docCommands(text string) []string {
	var out []string
	for _, m := range regexp.MustCompile("`(spindle [^`]+)`").FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	inSh := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "```sh"):
			inSh = true
		case strings.HasPrefix(line, "```"):
			inSh = false
		case inSh && strings.HasPrefix(line, "spindle "):
			if i := strings.Index(line, " #"); i > 0 {
				line = line[:i]
			}
			out = append(out, line)
		}
	}
	return out
}

// checkCommand reports whether words name a real command with real flags.
func checkCommand(words []string) error {
	words = slices.Clone(words)
	for i, w := range words {
		if strings.HasPrefix(w, "<") && strings.HasSuffix(w, ">") {
			words[i] = "1"
		}
	}
	root := (&app{}).rootCmd()
	root.InitDefaultHelpCmd()
	cmd, rest, err := root.Find(words[1:])
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	if args := cmd.Flags().Args(); cmd.HasSubCommands() && cmd.Name() != "help" && len(args) > 0 {
		return fmt.Errorf("%q has no subcommand %q", cmd.CommandPath(), args[0])
	}
	return nil
}

// TestDocsNameRealCommands checks that every spindle command the README,
// AGENTS.md and SKILL.md show names a real command and real flags.
func TestDocsNameRealCommands(t *testing.T) {
	for _, bad := range []string{"spindle playlist lss", "spindle plan check x.json --bogus", "spindle nope"} {
		if checkCommand(shellWords(bad)[0]) == nil {
			t.Fatalf("%q passed the check", bad)
		}
	}
	checked := 0
	for _, file := range []string{"../../README.md", "../../AGENTS.md", "../../SKILL.md"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range docCommands(string(data)) {
			for _, words := range shellWords(line) {
				if len(words) == 0 || words[0] != "spindle" {
					continue
				}
				if err := checkCommand(words); err != nil {
					t.Errorf("%s: %q: %v", file, line, err)
				}
				checked++
			}
		}
	}
	if checked < 60 {
		t.Fatalf("only %d documented commands found", checked)
	}
}

func TestHelpTopicsPrintDocs(t *testing.T) {
	for _, args := range [][]string{{"help", "agents"}, {"agents"}, {"help", "skill"}} {
		var out, errb bytes.Buffer
		a := &app{stdout: &out, stderr: &errb, docs: Docs{Agents: "# Using spindle\n", Skill: "---\nname: spindle\n"}}
		if code := a.run(context.Background(), args); code != 0 || !strings.HasPrefix(out.String(), "# Using") && !strings.HasPrefix(out.String(), "---") {
			t.Fatalf("spindle %v: %d %q %q", args, code, out.String(), errb.String())
		}
	}
}
