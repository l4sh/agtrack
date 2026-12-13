package cli

import (
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/l4sh/agtrack/internal/db"
	"github.com/l4sh/agtrack/internal/web"
)

// A running `agtrack serve` records itself next to the database
// (<db>.serve.json, mode 0600) so a later `agtrack serve` or `spec serve`
// reuses it instead of starting another server. The record is trusted only
// after the process is alive and answers GET /api/ping with its token; a
// record that fails either check is stale and is deleted.

type serveRecord struct {
	PID   int    `json:"pid"`
	Port  int    `json:"port"`
	Token string `json:"token"`
	As    string `json:"as"`
	Build string `json:"build"`
	DB    string `json:"db"`
	// Root is the git toplevel the server was started in: where it finds
	// spec files and writes section pins back (R7).
	Root      string `json:"root"`
	StartedAt string `json:"started_at"`
}

func (r *serveRecord) base() string { return fmt.Sprintf("http://127.0.0.1:%d", r.Port) }

func serveRecordPath(dbPath string) string { return db.ResolvePath(dbPath) + ".serve.json" }

// buildID names the running binary well enough to notice a rebuild: the
// version plus the executable's size and modification time.
func buildID() string {
	exe, err := os.Executable()
	if err != nil {
		return Version
	}
	st, err := os.Stat(exe)
	if err != nil {
		return Version
	}
	return fmt.Sprintf("%s+%d-%d", Version, st.Size(), st.ModTime().Unix())
}

// liveServeRecord returns the recorded server if it is really running, and
// otherwise deletes the stale record and returns nil.
func liveServeRecord(path string) *serveRecord {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var r serveRecord
	if json.Unmarshal(data, &r) != nil || r.PID <= 0 || r.Port <= 0 || r.Token == "" || !pingServer(&r) {
		// Only the record just read: a server that replaced it meanwhile
		// keeps its own.
		withRecordLock(path, func() {
			if now, err := os.ReadFile(path); err == nil && string(now) == string(data) {
				os.Remove(path)
			}
		})
		return nil
	}
	return &r
}

// localClient talks to a recorded server: short timeout, and never follows a
// redirect (a header must not be forwarded off the recorded port).
var localClient = &http.Client{Timeout: 2 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// pingServer: the process exists and the server on the recorded port is that
// process and holds the recorded token. It proves the token through a
// challenge (GET /api/ping with a nonce, answered with an HMAC of it) and
// never sends it: the port may now belong to another service.
func pingServer(r *serveRecord) bool {
	if err := syscall.Kill(r.PID, 0); err != nil && err != syscall.EPERM {
		return false
	}
	nonce, err := web.NewToken()
	if err != nil {
		return false
	}
	req, err := http.NewRequest(http.MethodGet, r.base()+"/api/ping", nil)
	if err != nil {
		return false
	}
	req.Header.Set(web.ChallengeHeader, nonce)
	resp, err := localClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var got struct {
		PID   int    `json:"pid"`
		Proof string `json:"proof"`
	}
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&got) == nil &&
		got.PID == r.PID && hmac.Equal([]byte(got.Proof), []byte(web.Proof(r.Token, nonce)))
}

// withRecordLock runs f holding an exclusive lock on <record>.lock, so
// publishing a record and every compare-and-delete of it do not interleave.
func withRecordLock(path string, f func()) {
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		f()
		return
	}
	defer lf.Close()
	if syscall.Flock(int(lf.Fd()), syscall.LOCK_EX) == nil {
		defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	}
	f()
}

// writeServeRecord writes the record atomically, readable by the owner only.
func writeServeRecord(path string, r *serveRecord) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	withRecordLock(path, func() { err = writePrivate(path, append(data, '\n')) })
	return err
}

// writePrivate replaces path atomically with data, mode 0600.
func writePrivate(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".serve-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// The browse app's token lives next to the database (<db>.serve.token, mode
// 0600) and is reused by every `agtrack serve`, so the link it prints, and
// the browser's history and bookmarks of it, keep working across restarts.
// `agtrack serve --rotate-token` replaces it.
func serveTokenPath(dbPath string) string { return db.ResolvePath(dbPath) + ".serve.token" }

// serveToken returns the persisted token, minting it on first use or when
// rotate is set. The file is trusted only as a regular file of this user,
// mode 0600, read without following a symlink; anything else may have been
// read by someone else, so it is replaced by a fresh token, never adopted.
// Two first starts racing agree on one token: the file is created
// exclusively and the loser reads the winner's.
func serveToken(dbPath string, rotate bool) (string, error) {
	path := serveTokenPath(dbPath)
	if !rotate {
		if tok, ok := readTokenFile(path); ok {
			return tok, nil
		}
	}
	tok, err := web.NewToken()
	if err != nil {
		return "", err
	}
	if !rotate {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			if created, err := createPrivate(path, []byte(tok+"\n")); err != nil {
				return "", err
			} else if !created {
				if won, ok := readTokenFile(path); ok {
					return won, nil
				}
			} else {
				return tok, nil
			}
		}
	}
	if err := writePrivate(path, []byte(tok+"\n")); err != nil {
		return "", err
	}
	return tok, nil
}

// readTokenFile reads a token file that only this user could have read.
func readTokenFile(path string) (string, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return "", false
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Getuid() {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return "", false
	}
	tok := strings.TrimSpace(string(data))
	return tok, validToken(tok)
}

// createPrivate creates path with data (mode 0600) only if nothing is there:
// false, nil when another writer got there first.
func createPrivate(path string, data []byte) (bool, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".serve-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// validToken: 43 base64url characters, what web.NewToken mints.
func validToken(tok string) bool {
	if len(tok) != 43 {
		return false
	}
	for _, r := range tok {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// removeServeRecord deletes the record only if it is still this server's
// (same pid, port, token and start time), so a server that replaced it (a
// --restart, or a second server in the same process) keeps its record.
func removeServeRecord(path string, mine serveRecord) {
	withRecordLock(path, func() {
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var r serveRecord
		if json.Unmarshal(data, &r) == nil && r.PID == mine.PID && r.Port == mine.Port && r.Token == mine.Token && r.StartedAt == mine.StartedAt {
			os.Remove(path)
		}
	})
}

// stopServer asks a recorded server to exit and waits until it is gone. It
// asks through the authenticated POST /api/shutdown, so no process is
// signalled on the strength of a pid alone; SIGTERM is the fallback for a
// server without that endpoint, and only while the ping still identifies the
// recorded pid as that server.
func stopServer(r *serveRecord) error {
	// The token goes only to a server that just proved it holds it.
	if !pingServer(r) {
		return nil
	}
	if !requestShutdown(r) && pingServer(r) {
		if err := syscall.Kill(r.PID, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			return err
		}
	}
	for i := 0; i < 50; i++ {
		if !pingServer(r) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("agtrack serve (pid %d) did not stop", r.PID)
}

// requestShutdown posts the token-authenticated shutdown request; true when
// the server accepted it (202).
func requestShutdown(r *serveRecord) bool {
	req, err := http.NewRequest(http.MethodPost, r.base()+"/api/shutdown", strings.NewReader("{}"))
	if err != nil {
		return false
	}
	req.Header.Set("X-Agtrack-Token", r.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := localClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusAccepted
}

var (
	exitMu    sync.Mutex
	exitHooks []func()
)

// AtExit registers cleanup for an interrupted run: main exits on SIGINT and
// SIGTERM without unwinding the stack, so deferred calls do not run.
func AtExit(f func()) {
	exitMu.Lock()
	exitHooks = append(exitHooks, f)
	exitMu.Unlock()
}

// RunExitHooks runs the registered cleanup once; main calls it on a signal.
func RunExitHooks() {
	exitMu.Lock()
	hooks := exitHooks
	exitHooks = nil
	exitMu.Unlock()
	for _, f := range hooks {
		f()
	}
}
