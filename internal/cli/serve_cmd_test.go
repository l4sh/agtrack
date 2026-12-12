package cli

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runResult is one in-process `agtrack` run that may block (a server).
type runResult struct {
	out, err string
	code     int
}

// goRun starts e.run in the background; the channel yields its result.
func (e *env) goRun(args ...string) <-chan runResult {
	ch := make(chan runResult, 1)
	go func() {
		out, errs, code := e.run(args...)
		ch <- runResult{out, errs, code}
	}()
	return ch
}

func waitRun(t *testing.T, ch <-chan runResult, within time.Duration, what string) runResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(within):
		t.Fatalf("%s did not return within %s", what, within)
	}
	return runResult{}
}

// waitRecord polls the serve record until ok accepts it.
func waitRecord(t *testing.T, path string, ok func(*serveRecord) bool, what string) *serveRecord {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			var r serveRecord
			if json.Unmarshal(data, &r) == nil && ok(&r) {
				return &r
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("serve record: %s", what)
	return nil
}

// T2, T3: `agtrack serve` end to end, through Run, with real servers. Every
// server here runs in this process, so the recorded pid is the test's own:
// --restart must stop the server through POST /api/shutdown, never a signal.
func TestServeCommandEndToEnd(t *testing.T) {
	e := newEnv(t)
	seedBrowse(e)
	e.actor = "agent1"
	path := serveRecordPath(e.db)
	fixed := freePort(t)
	e.ok("config", "set", "serve.port", strconv.Itoa(fixed))

	first := e.goRun("serve", "--idle", "1m")
	rec := waitRecord(t, path, func(r *serveRecord) bool { return r.Port > 0 }, "never written")
	if rec.Port != fixed {
		t.Fatalf("listening on %d, want serve.port %d", rec.Port, fixed)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("record mode: %v %v", st, err)
	}
	if rec.PID != os.Getpid() || rec.As != "human" || rec.Token == "" || rec.Root != cwdRoot() || rec.DB == "" {
		t.Fatalf("record: %+v", rec)
	}
	// T3: the record checks out against the real server.
	if live := liveServeRecord(path); live == nil || live.Port != rec.Port {
		t.Fatalf("live record not recognised: %+v", live)
	}
	base := rec.base()
	if r := call(t, "GET", base+"/api/ping?t="+url.QueryEscape(rec.Token), "", "", ""); r.code != 403 {
		t.Errorf("ping with ?t= and no header: %d", r.code)
	}
	if r := call(t, "GET", base+"/api/ping", rec.Token, "", ""); r.code != 200 || !strings.Contains(r.body, `"mode":"browse"`) {
		t.Errorf("ping: %d %s", r.code, r.body)
	}

	// Same --as: the running server's link, and no second server.
	out := e.ok("serve")
	if !strings.Contains(out, "already running at "+base+"/?t="+rec.Token) {
		t.Errorf("reuse: %q", out)
	}

	// A different --as gets its own, unrecorded server.
	other := e.goRun("serve", "--as", "bob", "--idle", "1s")
	r := waitRun(t, other, 10*time.Second, "serve --as bob")
	if r.code != 0 || !strings.Contains(r.err, "runs as human; starting another for bob") || !strings.Contains(r.out, "serving agtrack at") {
		t.Errorf("--as bob: %+v", r)
	}
	// A server beside the recorded one gets a one-off token and a random port,
	// so rotating the saved token never leaves it accepting the old one.
	if strings.Contains(r.out, rec.Token) || strings.Contains(r.out, base) {
		t.Errorf("--as bob reused the saved token or the fixed port: %s", r.out)
	}
	// --new starts one more regardless, also unrecorded.
	r = waitRun(t, e.goRun("serve", "--new", "--idle", "1s"), 10*time.Second, "serve --new")
	if r.code != 0 || !strings.Contains(r.out, "serving agtrack at") || strings.Contains(r.out, base) {
		t.Errorf("--new: %+v", r)
	}
	if now := liveServeRecord(path); now == nil || now.Port != rec.Port {
		t.Fatalf("another server replaced the record: %+v", now)
	}

	// --restart stops the recorded server (by request) and takes its place,
	// on the same port with the same token: the old link keeps working.
	restarted := e.goRun("serve", "--restart", "--idle", "1m")
	r = waitRun(t, first, 10*time.Second, "the restarted server")
	if r.code != 0 || !strings.Contains(r.out, "shutdown requested") {
		t.Errorf("first server: %+v", r)
	}
	next := waitRecord(t, path, func(x *serveRecord) bool { return x.StartedAt != rec.StartedAt }, "not replaced by --restart")
	if next.Port != fixed || next.Token != rec.Token {
		t.Errorf("restart moved the link: %+v, was %+v", next, rec)
	}
	if r := call(t, "GET", base+"/?t="+url.QueryEscape(rec.Token), "", "", ""); r.code != 200 {
		t.Errorf("the old link after a restart: %d", r.code)
	}
	// --rotate-token replaces the token and restarts the server: the old
	// link stops working, the new one is saved.
	rotated := e.goRun("serve", "--rotate-token", "--idle", "1s")
	r = waitRun(t, restarted, 10*time.Second, "serve --restart")
	if r.code != 0 || !strings.Contains(r.out, "shutdown requested") {
		t.Errorf("restarted server: %+v", r)
	}
	last := waitRecord(t, path, func(x *serveRecord) bool { return x.StartedAt != next.StartedAt }, "not replaced by --rotate-token")
	if last.Port != fixed || last.Token == rec.Token {
		t.Errorf("rotate: %+v", last)
	}
	if saved, _ := os.ReadFile(serveTokenPath(e.db)); strings.TrimSpace(string(saved)) != last.Token {
		t.Errorf("saved token %q, server holds %q", saved, last.Token)
	}
	if r := call(t, "GET", base+"/?t="+url.QueryEscape(rec.Token), "", "", ""); r.code != 403 || !strings.Contains(r.body, "needs its full link") {
		t.Errorf("the rotated-out link: %d %s", r.code, r.body)
	}
	// The idle exit removes the record.
	r = waitRun(t, rotated, 10*time.Second, "serve --rotate-token")
	if r.code != 0 || !strings.Contains(r.out, "idle for") {
		t.Errorf("rotated server: %+v", r)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("record kept after the idle exit: %v", err)
	}
}

var linkRE = regexp.MustCompile(`http://127\.0\.0\.1:\d+/s/[^?\s]+\?t=\S+`)

// T4: `spec serve` hands out a deep link on a running browse server, and
// reuses it only under R7's root rule.
func TestSpecServeReuse(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	e.actor = "agent1"
	path := serveRecordPath(e.db)
	e.ok("config", "set", "serve.port", "0")
	server := e.goRun("serve", "--idle", "1m")
	rec := waitRecord(t, path, func(r *serveRecord) bool { return r.Port > 0 }, "never written")
	t.Cleanup(func() {
		requestShutdown(rec)
		waitRun(t, server, 10*time.Second, "agtrack serve")
	})
	if rec.Root != cwdRoot() {
		t.Fatalf("record root %q, cwd root %q", rec.Root, cwdRoot())
	}

	// From the server's own checkout: reused, and the link opens that spec.
	out := e.ok("spec", "serve", "auth")
	link := linkRE.FindString(out)
	if !strings.Contains(out, "reusing agtrack serve") || !strings.HasPrefix(link, rec.base()+"/s/w%2Forbiter%2Fauth?t=") {
		t.Fatalf("reuse: %q", out)
	}
	if r := call(t, "GET", link, "", "", ""); r.code != 200 || !strings.Contains(r.body, "app.js") {
		t.Errorf("deep link: %d", r.code)
	}
	model := call(t, "GET", rec.base()+"/api/spec/w%2Forbiter%2Fauth", rec.Token, "", "")
	var m struct {
		Spec struct {
			Slug string `json:"slug"`
		} `json:"spec"`
	}
	if model.code != 200 || json.Unmarshal([]byte(model.body), &m) != nil || m.Spec.Slug != "auth" {
		t.Errorf("spec model: %d %.200s", model.code, model.body)
	}

	// Outside any repository the spec's file is not in "this checkout": reused.
	t.Chdir(t.TempDir())
	if out := e.ok("spec", "serve", "auth"); !strings.Contains(out, "reusing agtrack serve") {
		t.Errorf("from outside a repo: %q", out)
	}

	// From another repository that does not hold the spec: reused.
	elsewhere := t.TempDir()
	git(t, elsewhere, "init", "-q")
	t.Chdir(elsewhere)
	if out := e.ok("spec", "serve", "auth"); !strings.Contains(out, "reusing agtrack serve") {
		t.Errorf("from an unrelated repo: %q", out)
	}

	// From the checkout that holds the spec's file, which is not the server's:
	// its own viewer, and one line saying why.
	t.Chdir(filepath.Join(e.repo, "specs"))
	r := waitRun(t, e.goRun("spec", "serve", "auth", "--idle", "1s"), 10*time.Second, "spec serve in the spec's checkout")
	if r.code != 0 || strings.Contains(r.out, "reusing") || !strings.Contains(r.out, "serving auth at") ||
		!strings.Contains(r.err, "specs/auth.md is in this checkout") || !strings.Contains(r.err, "starting a viewer here") {
		t.Errorf("own viewer: %+v", r)
	}
}

// freePort is a loopback port nothing listens on right now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// The token is saved once (mode 0600) and reused. A file someone else could
// have read (loose mode, a symlink) is replaced by a fresh token, never
// adopted, and two first starts agree on one token.
func TestServeTokenPersists(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "t.db")
	a, err := serveToken(dbPath, false)
	if err != nil || !validToken(a) {
		t.Fatalf("first token %q: %v", a, err)
	}
	if b, _ := serveToken(dbPath, false); b != a {
		t.Errorf("not reused: %q then %q", a, b)
	}
	p := serveTokenPath(dbPath)
	os.Chmod(p, 0o644)
	if b, _ := serveToken(dbPath, false); b == a {
		t.Error("a token in a world-readable file was adopted")
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	c, _ := serveToken(dbPath, false)
	if d, _ := serveToken(dbPath, true); d == c || !validToken(d) {
		t.Errorf("rotate kept %q", d)
	}
	os.WriteFile(p, []byte("short\n"), 0o600)
	if d, _ := serveToken(dbPath, false); !validToken(d) {
		t.Errorf("damaged file kept: %q", d)
	}

	// A symlink to another valid-looking file: not followed, not adopted,
	// and the target is left alone.
	other := filepath.Join(dir, "other")
	planted := strings.Repeat("A", 43)
	os.WriteFile(other, []byte(planted+"\n"), 0o600)
	os.Remove(p)
	if err := os.Symlink(other, p); err != nil {
		t.Fatal(err)
	}
	if e, _ := serveToken(dbPath, false); e == planted {
		t.Error("followed the symlink")
	}
	if st, _ := os.Lstat(p); st.Mode()&os.ModeSymlink != 0 {
		t.Error("the symlink is still the token file")
	}
	if got, _ := os.ReadFile(other); string(got) != planted+"\n" {
		t.Error("the symlink's target was changed")
	}

	// First starts racing agree on one token.
	race := filepath.Join(t.TempDir(), "r.db")
	got := make(chan string, 8)
	for i := 0; i < 8; i++ {
		go func() { tok, _ := serveToken(race, false); got <- tok }()
	}
	first := <-got
	for i := 1; i < 8; i++ {
		if tok := <-got; tok != first {
			t.Fatalf("racing first starts disagree: %q vs %q", first, tok)
		}
	}
	if saved, _ := os.ReadFile(serveTokenPath(race)); strings.TrimSpace(string(saved)) != first {
		t.Error("the saved token is not the one handed out")
	}
}

// Bad ports and --new --rotate-token are refused before anything is stopped
// or rotated.
func TestServeRefusesBeforeRotating(t *testing.T) {
	e := newEnv(t)
	e.actor = "agent1"
	tok, err := serveToken(e.db, false)
	if err != nil {
		t.Fatal(err)
	}
	e.fails(2, "serve", "--port", "-5")
	e.fails(2, "serve", "--rotate-token", "--port", "70000")
	e.fails(2, "serve", "--new", "--rotate-token")
	if now, _ := serveToken(e.db, false); now != tok {
		t.Error("a refused command rotated the token")
	}
}

// A busy serve.port is an error that names the setting, not a silent move.
func TestServePortBusy(t *testing.T) {
	e := newEnv(t)
	e.actor = "agent1"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	e.ok("config", "set", "serve.port", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	if out := e.fails(1, "serve", "--idle", "1s"); !strings.Contains(out, "serve.port") {
		t.Errorf("busy port: %q", out)
	}
	e.fails(1, "config", "set", "serve.port", "80")
	e.fails(1, "config", "set", "serve.port", "port")
}
