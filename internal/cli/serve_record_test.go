package cli

import (
	"encoding/json"
	"github.com/l4sh/agtrack/internal/web"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func writeRecord(t *testing.T, path string, r serveRecord) {
	t.Helper()
	if err := writeServeRecord(path, &r); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("record mode %v, want 0600", st.Mode().Perm())
	}
}

// pingStub answers the /api/ping challenge like a live server with the given
// pid holding token.
func pingStub(t *testing.T, pid int, token string) int {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := r.Header.Get(web.ChallengeHeader)
		if r.URL.Path != "/api/ping" || nonce == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"pid": pid, "proof": web.Proof(token, nonce)})
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	return n
}

func TestServeRecordLiveIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db.serve.json")
	port := pingStub(t, os.Getpid(), "tok")
	writeRecord(t, path, serveRecord{PID: os.Getpid(), Port: port, Token: "tok", As: "human"})
	if r := liveServeRecord(path); r == nil || r.Port != port {
		t.Fatalf("live record not returned: %+v", r)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("live record removed: %v", err)
	}
}

func TestServeRecordStaleIsRemoved(t *testing.T) {
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Skip("no `true` binary")
	}
	livePort := pingStub(t, os.Getpid(), "tok")
	cases := map[string]serveRecord{
		// The process is gone.
		"dead pid": {PID: dead.Process.Pid, Port: livePort, Token: "tok"},
		// The process is alive but nothing listens on the port.
		"no server": {PID: os.Getpid(), Port: 1, Token: "tok"},
		// Something listens, but it is another process's server.
		"other pid": {PID: os.Getppid(), Port: livePort, Token: "tok"},
		// The server does not accept the recorded token.
		"wrong token": {PID: os.Getpid(), Port: livePort, Token: "nope"},
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "t.db.serve.json")
			writeRecord(t, path, rec)
			if r := liveServeRecord(path); r != nil {
				t.Fatalf("stale record returned: %+v", r)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("stale record not removed (%v)", err)
			}
		})
	}
	t.Run("garbage", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "t.db.serve.json")
		os.WriteFile(path, []byte("{not json"), 0o600)
		if liveServeRecord(path) != nil {
			t.Fatal("garbage accepted")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Error("garbage record not removed")
		}
	})
}

func TestServeRecordRemoveOnlyOwn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db.serve.json")
	own := serveRecord{PID: 4242, Port: 1, Token: "x", StartedAt: "t1"}
	writeRecord(t, path, own)
	for _, other := range []serveRecord{{PID: 4243, Port: 1, Token: "x", StartedAt: "t1"},
		{PID: 4242, Port: 1, Token: "other-token", StartedAt: "t1"},
		{PID: 4242, Port: 2, Token: "x", StartedAt: "t1"},
		{PID: 4242, Port: 1, Token: "x", StartedAt: "t0"}} { // same process, an earlier server
		removeServeRecord(path, other)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("another server's record was removed")
	}
	removeServeRecord(path, own)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("own record kept: %v", err)
	}
}

// R12: a server without POST /api/shutdown gets SIGTERM, but only while its
// ping still names the recorded pid; anything else is never signalled.
func TestStopServerFallback(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no `sleep` binary")
	}
	start := func() (*exec.Cmd, *atomic.Bool) {
		child := exec.Command("sleep", "30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		var exited atomic.Bool
		go func() { child.Wait(); exited.Store(true) }()
		t.Cleanup(func() { child.Process.Kill() })
		return child, &exited
	}
	// stub answers the ping challenge with pid() while the child runs, holding
	// token key; it has no shutdown endpoint. sawToken records whether a
	// client ever sent it the real token.
	var sawToken atomic.Bool
	stub := func(pid func() int, exited *atomic.Bool, key string) int {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Agtrack-Token") == "tok" {
				sawToken.Store(true)
			}
			nonce := r.Header.Get(web.ChallengeHeader)
			if r.URL.Path != "/api/ping" || nonce == "" || exited.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"pid": pid(), "proof": web.Proof(key, nonce)})
		}))
		t.Cleanup(srv.Close)
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		n, _ := strconv.Atoi(port)
		return n
	}

	child, exited := start()
	port := stub(func() int { return child.Process.Pid }, exited, "tok")
	if err := stopServer(&serveRecord{PID: child.Process.Pid, Port: port, Token: "tok"}); err != nil {
		t.Fatalf("fallback stop: %v", err)
	}
	if !exited.Load() {
		t.Error("the identified server was not signalled")
	}

	// The ping names another pid: the recorded one is not this server's.
	bystander, gone := start()
	port = stub(func() int { return bystander.Process.Pid + 1 }, gone, "tok")
	if err := stopServer(&serveRecord{PID: bystander.Process.Pid, Port: port, Token: "tok"}); err != nil {
		t.Fatalf("stop of an unidentified server: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if gone.Load() {
		t.Error("a process the ping did not identify was signalled")
	}

	// Another service took the port: it names the pid but cannot prove the
	// token, so it is never sent the token and nothing is signalled.
	sawToken.Store(false)
	victim, killed := start()
	port = stub(func() int { return victim.Process.Pid }, killed, "a different key")
	if err := stopServer(&serveRecord{PID: victim.Process.Pid, Port: port, Token: "tok"}); err != nil {
		t.Fatalf("stop against an impostor: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if killed.Load() || sawToken.Load() {
		t.Errorf("impostor: signalled %v, sent the token %v", killed.Load(), sawToken.Load())
	}
}
