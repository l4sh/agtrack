package cli

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/l4sh/agtrack/internal/cli/argp"
)

// Section 9: every `agtrack …` command shown in a fenced block of the README
// or the skill must parse. The command is never executed.
func TestDocumentedCommandsParse(t *testing.T) {
	root := filepath.Join("..", "..")
	files := []string{filepath.Join(root, "README.md")}
	_ = filepath.Walk(filepath.Join(root, "skills"), func(p string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(p, ".md") {
			files = append(files, p)
		}
		return nil
	})
	cmdRE := regexp.MustCompile(`(?:^(?:\$\s+)?|\$\(|&&\s*|;\s*|\|\s*)agtrack\s+([^|;&)]*)`)
	commentRE := regexp.MustCompile(`\s#\s.*$|\s{2,}#.*$`)
	// A <placeholder> stands for one value; 1 also satisfies integer flags.
	placeholderRE := regexp.MustCompile(`<[^>]*>`)
	p := NewParser()
	checked := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		inFence := false
		for n, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				inFence = !inFence
				continue
			}
			if !inFence {
				continue
			}
			line = placeholderRE.ReplaceAllString(commentRE.ReplaceAllString(line, ""), "1")
			for _, m := range cmdRE.FindAllStringSubmatch(strings.TrimSpace(line), -1) {
				argv := shellWords(m[1])
				if len(argv) == 0 || strings.Contains(m[1], "...") || strings.Contains(m[1], "…") {
					continue
				}
				checked++
				if _, err := p.Parse(argv); err != nil {
					var help *argp.HelpRequest
					if errors.As(err, &help) {
						continue
					}
					t.Errorf("%s:%d: agtrack %s\n  %v", filepath.Base(f), n+1, strings.Join(argv, " "), err)
				}
			}
		}
	}
	if checked < 50 {
		t.Errorf("only %d documented commands found; is the extraction broken?", checked)
	}
}

// shellWords splits a command line on spaces, honouring single and double
// quotes; enough for documentation examples.
func shellWords(s string) []string {
	var out []string
	var cur strings.Builder
	quote := rune(0)
	inWord := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		case r == '\\':
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}
