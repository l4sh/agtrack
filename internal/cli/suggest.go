package cli

import (
	"strings"

	"github.com/l4sh/agtrack/internal/cli/argp"
)

// Section 9 of docs/improvements-2026-12.md: accept the forms agents guess,
// and make every usage error point at the right form.

// valueGlobals are the global flags that take a value (skipped when looking
// for the command words in argv).
var valueGlobals = map[string]bool{"--db": true, "-c": true, "--context": true, "-f": true, "--format": true,
	"--fields": true, "--actor": true, "--session": true, "--max-bytes": true, "--idem": true}

// commandWords returns the indexes of the leading non-flag words of argv
// (the noun and verb), skipping global flags and their values.
func commandWords(argv []string, max int) []int {
	var out []int
	for i := 0; i < len(argv) && len(out) < max; i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			if valueGlobals[a] {
				i++
			}
			continue
		}
		out = append(out, i)
	}
	return out
}

// rewriteAliases turns guessed forms into the real ones before parsing:
//
//	note add 12 "body"         -> task note 12 "body"
//	note add -t 12 "body"      -> task note 12 "body"
//	note add auth#tokens "x"   -> spec note auth#tokens "x"
func rewriteAliases(argv []string) []string {
	w := commandWords(argv, 2)
	if len(w) < 2 || argv[w[0]] != "note" || argv[w[1]] != "add" {
		return argv
	}
	rest := append([]string{}, argv[w[1]+1:]...)
	ref := ""
	for i := 0; i < len(rest); i++ {
		if (rest[i] == "-t" || rest[i] == "--task") && i+1 < len(rest) {
			ref = rest[i+1]
			rest = append(rest[:i], rest[i+2:]...)
			break
		}
		if v, ok := strings.CutPrefix(rest[i], "--task="); ok {
			ref = v
			rest = append(rest[:i], rest[i+1:]...)
			break
		}
	}
	if ref == "" {
		for i, a := range rest {
			if !strings.HasPrefix(a, "-") {
				ref = a
				rest = append(rest[:i], rest[i+1:]...)
				break
			}
		}
	}
	noun := "task"
	if strings.Contains(ref, "#") {
		noun = "spec"
	}
	out := append([]string{}, argv[:w[0]]...)
	out = append(out, noun, "note")
	if ref != "" {
		out = append(out, ref)
	}
	return append(out, rest...)
}

// knownGuesses map a wrong form an agent is likely to type to the right one.
// Keys are "<command path> <bad token>".
var knownGuesses = map[string]string{
	"spec link --scope":   "--subtree (spec link SECTION TASK --subtree)",
	"task ls --spec-ref":  "--spec SPEC[#section]",
	"task add --section":  "--spec SPEC#section",
	"task note --task":    "task note ID BODY",
	"task done --commit":  "--evidence commit:SHA",
	"task done --pr":      "--evidence pr:URL",
	"spec note --section": "spec note SPEC#section BODY",
	"log add --tasks":     "-t ID (repeatable)",
	"task show --notes":   "task notes ID",
	"spec show --rev":     "spec diff SPEC N..M, or spec export SPEC --rev N",
}

// suggestFix returns a "did you mean" hint for a usage error, or "".
func suggestFix(p *argp.Parser, argv []string, msg string) string {
	// Walk the command words through the tree.
	cmd := p.Root
	var path []string
	var bad string
	for _, i := range commandWords(argv, 4) {
		next := lookupSub(cmd, argv[i])
		if next == nil {
			if len(cmd.Subs) > 0 {
				bad = argv[i]
			}
			break
		}
		cmd = next
		path = append(path, next.Name)
	}
	pathStr := strings.Join(path, " ")
	if bad != "" {
		if s := closest(bad, subNames(cmd)); s != "" {
			return "did you mean `agtrack " + strings.TrimSpace(pathStr+" "+s) + "`?"
		}
		return ""
	}
	// An unknown flag: a known guess, else the closest flag of the command.
	if _, flags, ok := strings.Cut(msg, "unrecognized arguments: "); ok {
		for _, tok := range strings.Fields(flags) {
			if !strings.HasPrefix(tok, "-") {
				continue
			}
			name, _, _ := strings.Cut(tok, "=")
			if g, ok := knownGuesses[pathStr+" "+name]; ok {
				return "did you mean " + g + "?"
			}
			if s := closest(name, flagNames(p, cmd)); s != "" {
				return "did you mean `agtrack " + pathStr + " … " + s + "`?"
			}
		}
	}
	return ""
}

func lookupSub(c *argp.Command, name string) *argp.Command {
	for _, s := range c.Subs {
		if s.Name == name {
			return s
		}
		for _, a := range s.Aliases {
			if a == name {
				return s
			}
		}
	}
	return nil
}

// subNames lists canonical names before aliases, so a tie suggests the
// canonical spelling.
func subNames(c *argp.Command) []string {
	var names, aliases []string
	for _, s := range c.Subs {
		if !s.Hidden {
			names = append(names, s.Name)
			aliases = append(aliases, s.Aliases...)
		}
	}
	return append(names, aliases...)
}

func flagNames(p *argp.Parser, c *argp.Command) []string {
	var out []string
	for _, f := range c.Flags {
		out = append(out, f.Long)
	}
	for _, f := range p.Globals {
		out = append(out, f.Long)
	}
	return out
}

// closest is the candidate nearest to word by edit distance, when the
// distance is small for the word's length (or the word is a prefix).
func closest(word string, candidates []string) string {
	best, bestD := "", 1<<30
	for _, c := range candidates {
		if c == "" {
			continue
		}
		d := editDistance(word, c)
		if strings.HasPrefix(c, word) && len(word) >= 3 {
			d = min(d, 1)
		}
		if d < bestD {
			best, bestD = c, d
		}
	}
	limit := 2
	if len(strings.TrimLeft(word, "-")) <= 3 {
		limit = 1
	}
	if bestD <= limit {
		return best
	}
	return ""
}

// editDistance is the optimal string alignment distance: insertions,
// deletions, substitutions and adjacent transpositions ("taks" -> "task")
// each cost 1.
func editDistance(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}
