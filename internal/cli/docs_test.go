package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

// placeholder matches <...> in a documented command, even across spaces.
var placeholder = regexp.MustCompile(`<[^<>]+>`)

// shellWords splits a command line the way the docs write them: quotes
// group words; unquoted |, &&, || and ; separate commands; leading VAR=x
// assignments are dropped.
func shellWords(line string) [][]string {
	line = placeholder.ReplaceAllString(line, "1")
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
	redirect := false
	for _, w := range cur {
		if redirect {
			redirect = false
			continue
		}
		if w == ">" || w == ">>" || w == "2>" {
			redirect = true
			continue
		}
		if w == "|" || w == "&&" || w == "||" || w == ";" {
			cmds, seg = append(cmds, seg), nil
			continue
		}
		if len(seg) == 0 && regexp.MustCompile(`^[A-Z_]+=`).MatchString(w) {
			continue
		}
		seg = append(seg, w)
	}
	return append(cmds, seg)
}

// docLine is a documented command and whether it is a bare reference to a
// command in prose (no arguments to check).
type docLine struct {
	text  string
	prose bool
}

// docCommands finds the commands a doc shows: `spindle ...` spans in prose,
// and every line of shell code blocks (all lines when shell is true).
func docCommands(text string, shell bool) []docLine {
	var out []docLine
	for _, m := range regexp.MustCompile("`(spindle [^`]+)`").FindAllStringSubmatch(text, -1) {
		out = append(out, docLine{m[1], true})
	}
	inSh := shell
	cont := ""
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case !shell && regexp.MustCompile("^```(sh|bash|zsh|shell|console)\\b").MatchString(line):
			inSh = true
		case !shell && strings.HasPrefix(line, "```"):
			inSh = false
		case inSh:
			line = strings.TrimPrefix(line, "$ ")
			if i := strings.Index(line, " #"); i > 0 {
				line = line[:i]
			}
			if rest, ok := strings.CutSuffix(line, "\\"); ok {
				cont += rest + " "
				continue
			}
			out = append(out, docLine{cont + line, false})
			cont = ""
		}
	}
	return out
}

// checkCommand reports whether words name a real command with real flags
// and, unless it is a bare reference, valid arguments.
func checkCommand(words []string, bare bool) error {
	root := (&app{}).rootCmd()
	root.InitDefaultHelpCmd()
	if err := commandFirst(root, words[1:]); err != nil {
		return err
	}
	cmd, rest, err := root.Find(words[1:])
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(rest); errors.Is(err, pflag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	args := cmd.Flags().Args()
	switch {
	case cmd.Name() == "help":
		if len(args) > 0 {
			if c, more, err := root.Find(args); err != nil || c == root || len(more) > 0 {
				return fmt.Errorf("no help topic %q", strings.Join(args, " "))
			}
		}
		return nil
	case cmd.Name() == "show" && cmd.HasSubCommands():
		// show <subject> hands its arguments to the subcommand the subject
		// names.
		if bare && len(rest) == 0 {
			return nil
		}
		for _, arg := range rest {
			if strings.HasPrefix(arg, "-") {
				continue
			}
			typ, ref := subjectType(arg)
			if ref == "" {
				return fmt.Errorf("show: %q is not a subject", arg)
			}
			sub, _, err := cmd.Find([]string{typ})
			if err != nil || sub == cmd {
				return fmt.Errorf("show: no %s subcommand", typ)
			}
			if err := sub.ParseFlags(rest); err != nil {
				return err
			}
			return sub.ValidateArgs(sub.Flags().Args())
		}
		return fmt.Errorf("show: no subject")
	case cmd.HasSubCommands() && len(args) > 0:
		return fmt.Errorf("%q has no subcommand %q", cmd.CommandPath(), args[0])
	case bare && len(rest) == 0:
		return nil
	}
	if err := cmd.ValidateArgs(args); err != nil {
		return err
	}
	return cmd.ValidateRequiredFlags()
}

// TestDocsNameRealCommands checks that every spindle command the README,
// AGENTS.md and SKILL.md show names a real command and real flags.
func TestDocsNameRealCommands(t *testing.T) {
	for _, bad := range []string{"spindle playlist lss", "spindle plan check x.json --bogus", "spindle nope", "spindle help agnets",
		"spindle discover Bonobo", "spindle plan check --json", "spindle --json plan apply x.json", "spindle help show trak",
		"spindle show trak:1 --json", "spindle show Bonobo", "spindle show track:1 --limt 0", "spindle show track:"} {
		if checkCommand(shellWords(bad)[0], false) == nil {
			t.Fatalf("%q passed the check", bad)
		}
	}
	if got := docCommands("```bash\nX=1 spindle sycn \\\n  --json\nprintf x | spindle tag aply -\n```\n", false); len(got) != 2 ||
		!slices.Equal(shellWords(got[0].text)[0], []string{"spindle", "sycn", "--json"}) || shellWords(got[1].text)[1][1] != "tag" {
		t.Fatalf("docCommands = %+v", got)
	}
	checked := 0
	for _, file := range []string{"../../README.md", "../../AGENTS.md", "../../SKILL.md", "../../.goreleaser.yaml"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		yaml := strings.HasSuffix(file, ".yaml")
		if yaml {
			_, text, _ = strings.Cut(text, "caveats: |")
			text, _, _ = strings.Cut(text, "\n    repository:")
		}
		for _, line := range docCommands(text, yaml) {
			for _, words := range shellWords(line.text) {
				if len(words) == 0 || words[0] != "spindle" {
					continue
				}
				if err := checkCommand(words, line.prose); err != nil {
					t.Errorf("%s: %q: %v", file, line.text, err)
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
	docs := Docs{Agents: "# Using spindle\n", Skill: "---\nname: spindle\n"}
	for args, want := range map[string]string{"help agents": docs.Agents, "agents": docs.Agents, "help skill": docs.Skill, "skill --help": docs.Skill} {
		var out, errb bytes.Buffer
		a := &app{stdout: &out, stderr: &errb, docs: docs}
		if code := a.run(context.Background(), strings.Fields(args)); code != 0 || out.String() != want {
			t.Fatalf("spindle %s: %d %q %q", args, code, out.String(), errb.String())
		}
	}
}

func TestReadmePermissionsMatchRepoSettings(t *testing.T) {
	settings, err := os.ReadFile("../../.claude/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```json\n(\\{\n  \"permissions\".*?)\n```").FindSubmatch(readme)
	if m == nil {
		t.Fatal("README has no permissions block")
	}
	var a, b any
	if err := json.Unmarshal(settings, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(m[1], &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("README permissions differ from .claude/settings.json:\n%s", m[1])
	}
}
