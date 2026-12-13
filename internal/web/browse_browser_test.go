//go:build devui

package web_test

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4sh/agtrack/internal/cli"
)

// TestBrowseKeyboardBrowser drives the browse app (`agtrack serve`) against a real
// temporary database: the command palette (projects, tasks, notes), j/k/Enter, g-chords,
// one-step resolve with undo on a handoff, and an untrusted task title in the palette
// (testdata/browse-keyboard.js). Same requirements as the other browser checks.
func TestBrowseKeyboardBrowser(t *testing.T) {
	pwDir := os.Getenv("AGTRACK_PW_DIR")
	if pwDir == "" {
		t.Skip("AGTRACK_PW_DIR not set (directory whose node_modules holds playwright)")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("AGTRACK_PW_DIR is set but node was not found")
	}
	db := filepath.Join(t.TempDir(), "browse.db")
	run := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := cli.Run(append([]string{"--db", db, "--actor", "agent1"}, args...), cli.Streams{Out: &out, Err: &errb}); code != 0 {
			t.Fatalf("%v: exit %d: %s%s", args, code, out.String(), errb.String())
		}
		return out.String()
	}
	run("ctx", "add", "acme", "--use")
	run("project", "add", "shop")
	run("project", "add", "api")
	run("task", "add", "-p", "shop", "Rotate refresh tokens")
	run("task", "add", "-p", "shop", `Rate <img src=x onerror="window.__xss=1"> limiter`)
	run("task", "add", "-p", "api", "Paginate the order list")
	run("task", "note", "1", "--kind", "handoff", "pick up the rotation step")
	guide := filepath.Join(t.TempDir(), "guide.md")
	if err := os.WriteFile(guide, []byte("# Guide\n\n## Setup\n\nInstall it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("spec", "add", "guide", "-p", "shop", "--stored", "--from", guide)

	// `agtrack serve` in-process; its first line is the URL.
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		done <- cli.Run([]string{"--db", db, "--actor", "agent1", "serve", "--as", "human", "--idle", "5m", "--port", "0"}, cli.Streams{Out: pw, Err: io.Discard})
		pw.Close()
	}()
	urlc := make(chan string, 1)
	var once sync.Once
	go func() {
		buf := make([]byte, 4096)
		var acc strings.Builder
		for {
			n, err := pr.Read(buf)
			acc.Write(buf[:n])
			if m := regexp.MustCompile(`http://127\.0\.0\.1:\d+/\?t=[A-Za-z0-9_-]+`).FindString(acc.String()); m != "" {
				once.Do(func() { urlc <- m })
			}
			if err != nil {
				return
			}
		}
	}()
	var url string
	select {
	case url = <-urlc:
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not start")
	}
	t.Cleanup(func() {
		base, tok, _ := strings.Cut(url, "/?t=")
		req, _ := http.NewRequest("POST", base+"/api/shutdown", strings.NewReader("{}"))
		req.Header.Set("X-Agtrack-Token", tok)
		req.Header.Set("Content-Type", "application/json")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})

	cmd := exec.Command(node, filepath.Join("testdata", "browse-keyboard.js"), url)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser checks failed: %v", err)
	}
}
