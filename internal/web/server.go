// Package web serves the spec viewer: a loopback-only HTTP server with a
// capability token, through which a human reviews a spec in a browser and
// comments reach the running agent (go-rewrite-spec §9).
//
// Every item of go-rewrite-spec §7.4 is a requirement here, not a nicety:
// 127.0.0.1 only, a 32-byte crypto/rand token compared in constant time,
// Host validation against DNS rebinding, no CORS, a CSP forbidding anything
// external, sanitised rendering (internal/spec.RenderHTML), and an idle
// timeout so no mutating server outlives the session. Mutations go through
// the same store, transactions and attribution as the CLI.
package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/l4sh/agtrack/internal/errs"
	"github.com/l4sh/agtrack/internal/render"
	"github.com/l4sh/agtrack/internal/row"
	"github.com/l4sh/agtrack/internal/store"
)

// CSP forbids external script, style and connect; everything ships from embed.
// Inline *styles* are allowed because Mermaid's SVG output carries a <style>
// block; inline and external scripts stay forbidden.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Backend is the slice of the store the viewer uses. *store.Store implements
// it; tests use a fake.
type Backend interface {
	SpecModel(specID int64) (*row.Row, error)
	SpecTasks(specID int64) (*row.Row, error)
	SpecAddNote(specID int64, in store.SpecNoteInput) (note *row.Row, pinned string, fileModified bool, err error)
	SpecRelease(specID int64) (released int, cursor int64, err error)
	SpecApprove(specID int64, note string, buildNotes []string) (approval *row.Row, buildNoteRows []*row.Row, err error)
	SpecApproveRevision(specID, rev int64, note string, buildNotes []string) (approval *row.Row, buildNoteRows []*row.Row, err error)
	SpecEventsAfter(specID, after int64, limit int) ([]*row.Row, error)
	SpecNoteBelongs(specID, noteID int64) (bool, error)
	ResolveNote(id int64, rationale string, reopen bool) (*row.Row, bool, error)
	ReopenNoteThread(id int64) (*row.Row, bool, error)
	SpecDiff(specID int64, from, to int) ([]*row.Row, error)
	SpecVersions(specID int64) ([]*row.Row, error)
	SpecExport(specID int64, rev int, pins bool) (slug string, n int64, body []byte, err error)
}

// Modes of a serving session.
const (
	// ModeSpec (`spec serve`) is bound to one spec and refuses API calls for
	// any other.
	ModeSpec = "spec"
	// ModeBrowse (`agtrack serve`) resolves any spec per request and serves
	// the browse app at /.
	ModeBrowse = "browse"
)

// Options configure one serving session.
type Options struct {
	// Mode is ModeSpec (the default) or ModeBrowse.
	Mode string
	// Store serves the spec API. In ModeSpec it is bound to SpecID/SpecRef;
	// in ModeBrowse the spec is resolved per request through Browse.
	Store   Backend
	SpecID  int64
	SpecRef string
	// Browse backs the browse app and its API (ModeBrowse only).
	Browse Browse
	// Context is the context the browse app opens on (ModeBrowse only).
	Context   string
	Addr      string        // default 127.0.0.1:0
	Idle      time.Duration // default 30m
	IdleNever bool          // no idle timeout (`agtrack serve --idle 0`)
	Out       io.Writer     // where the URL line goes
	Open      bool          // try to open a browser
	RepoRoot  string        // for pin write-back
	Token     string        // tests only; default: fresh random
	// Viewer is the actor browser actions are attributed to (`spec serve
	// --as`); the page uses it to tell the reviewer's notes from agents'.
	Viewer string
	// Ready, if set, receives the base URL once listening (tests).
	Ready func(url string)
	// OnListen, if set, runs once listening, before the URL is printed, with
	// the bound port and the session token (`agtrack serve` records them so a
	// later `serve` or `spec serve` reuses this server).
	OnListen func(port int, token string) error
	// Build identifies the running binary; GET /api/ping reports it so a
	// reuser can tell when the server predates a rebuild.
	Build string
}

// Server is one session.
type Server struct {
	o        Options
	mu       sync.Mutex // serialises store access: one *sql.Conn per process
	token    string
	hosts    map[string]bool
	last     time.Time
	lastMu   sync.Mutex
	clients  int
	assets   fs.FS
	stopOnce sync.Once
	stop     chan struct{}
}

// ChallengeHeader carries a client's nonce to GET /api/ping; the server
// answers with Proof(token, nonce).
const ChallengeHeader = "X-Agtrack-Challenge"

// Proof is HMAC-SHA256(token, nonce), base64url: it shows the server holds
// the token without revealing it.
func Proof(token, nonce string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(nonce))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// NewToken mints a capability token: 32 bytes from crypto/rand, base64url.
func NewToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Serve listens on loopback, prints the URL and blocks until the idle
// timeout, ctx cancellation, or a fatal listener error.
func Serve(ctx context.Context, o Options) error {
	if o.Addr == "" {
		o.Addr = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(o.Addr)
	if err != nil {
		return errs.New("invalid listen address: %s", o.Addr)
	}
	if host != "127.0.0.1" {
		// Never 0.0.0.0: on a café network that difference is the whole exposure.
		return errs.New("the viewer binds 127.0.0.1 only (got %s)", host)
	}
	if o.Mode == "" {
		o.Mode = ModeSpec
	}
	if o.Mode == ModeBrowse && o.Browse == nil {
		return errs.New("browse mode needs a browse backend")
	}
	if o.Idle <= 0 {
		o.Idle = 30 * time.Minute
	}
	tok := o.Token
	if tok == "" {
		if tok, err = NewToken(); err != nil {
			return err
		}
	}
	sub, err := fs.Sub(Assets, "assets")
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", o.Addr)
	if err != nil {
		return errs.New("cannot listen on %s: %v", o.Addr, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	s := &Server{o: o, token: tok, assets: sub, stop: make(chan struct{}),
		hosts: map[string]bool{fmt.Sprintf("127.0.0.1:%d", port): true, fmt.Sprintf("localhost:%d", port): true},
		last:  time.Now()}
	if o.OnListen != nil {
		if err := o.OnListen(port, tok); err != nil {
			ln.Close()
			return err
		}
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	var link string
	if o.Mode == ModeBrowse {
		link = fmt.Sprintf("%s/?t=%s", base, tok)
		if o.Out != nil {
			fmt.Fprintf(o.Out, "serving agtrack at %s\n", link)
			idle := "idle timeout " + o.Idle.String()
			if o.IdleNever {
				idle = "no idle timeout"
			}
			fmt.Fprintf(o.Out, "%s; browser edits are events by %s (agents see them with `agtrack watch --actor-not self`); spec comments reach `agtrack spec watch|await`\n", idle, o.Viewer)
		}
	} else {
		link = fmt.Sprintf("%s/s/%s?t=%s", base, url.PathEscape(o.SpecRef), tok)
		if o.Out != nil {
			fmt.Fprintf(o.Out, "serving %s at %s\n", o.SpecRef, link)
			fmt.Fprintf(o.Out, "idle timeout %s; comments reach agents via `agtrack spec watch|await %s`\n", o.Idle, o.SpecRef)
		}
	}
	if o.Open {
		openBrowser(link)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	if o.Ready != nil {
		o.Ready(base)
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-errc:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-ctx.Done():
			s.shutdown(srv)
			return nil
		case <-s.stop:
			// POST /api/shutdown (the only closer before shutdown itself).
			if o.Out != nil {
				fmt.Fprintln(o.Out, "shutdown requested; viewer stopped")
			}
			s.shutdown(srv)
			return nil
		case <-tick.C:
			if s.idle() {
				if o.Out != nil {
					fmt.Fprintf(o.Out, "idle for %s; viewer stopped\n", o.Idle)
				}
				s.shutdown(srv)
				return nil
			}
		}
	}
}

func (s *Server) shutdown(srv *http.Server) {
	s.stopOnce.Do(func() { close(s.stop) })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func (s *Server) touch() {
	s.lastMu.Lock()
	s.last = time.Now()
	s.lastMu.Unlock()
}

// isRefresh: a read the page made on its own, not on the human's behalf.
// Only GETs qualify; a write is always activity.
func isRefresh(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get("X-Agtrack-Refresh") == "1"
}

func (s *Server) idle() bool {
	s.lastMu.Lock()
	defer s.lastMu.Unlock()
	// An open tab's event stream does not count as activity: a forgotten
	// browser tab must not keep a mutating server alive forever.
	return !s.o.IdleNever && time.Since(s.last) > s.o.Idle
}

// OpenBrowser opens link in the desktop browser, best effort.
func OpenBrowser(link string) { openBrowser(link) }

func openBrowser(link string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	default:
		cmd = exec.Command("xdg-open", link)
	}
	_ = cmd.Start()
}

// --- request plumbing --------------------------------------------------------------

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", CSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	// DNS rebinding: a public name resolving to 127.0.0.1 carries its own Host.
	if !s.hosts[r.Host] {
		writeErr(w, http.StatusForbidden, "forbidden", "unexpected Host header")
		return
	}
	// Only what the human does counts as activity: the page marks the reads
	// of a live refresh (an event arrived) with X-Agtrack-Refresh, so an open
	// tab left alone still lets the server time out.
	if !isRefresh(r) {
		s.touch()
	}
	path := r.URL.EscapedPath()
	switch {
	case strings.HasPrefix(path, "/assets/"):
		s.serveAsset(w, r, strings.TrimPrefix(r.URL.Path, "/assets/"))
	case strings.HasPrefix(path, "/s/"):
		s.servePage(w, r, "index.html")
	case path == "/" && s.o.Mode == ModeBrowse:
		s.servePage(w, r, "browse.html")
	case path == "/api/ping" && r.Header.Get(ChallengeHeader) != "":
		// Identity without the token: the answer proves this server holds it,
		// so a client checks who listens on the port before sending it (a
		// stopped viewer's port may have been taken by another service).
		nonce := r.Header.Get(ChallengeHeader)
		if len(nonce) < 16 || len(nonce) > 128 {
			writeErr(w, http.StatusBadRequest, "invalid_argument", "challenge must be 16-128 characters")
			return
		}
		writeJSON(w, http.StatusOK, row.Of("proof", Proof(s.token, nonce), "pid", int64(os.Getpid())))
	case path == "/api/ping":
		// Liveness for `agtrack serve` reuse: token in the header only.
		if !s.authHeader(r) {
			writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong token")
			return
		}
		writeJSON(w, http.StatusOK, row.Of("pid", int64(os.Getpid()), "mode", s.o.Mode, "viewer", s.o.Viewer, "build", s.o.Build))
	case path == "/api/shutdown":
		// `agtrack serve --restart`: stop this server without signalling a
		// pid. Token in the header only, and a JSON POST like every write.
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
			return
		}
		if !s.authHeader(r) {
			writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong token")
			return
		}
		if !requireJSON(w, r) {
			return
		}
		writeJSON(w, http.StatusAccepted, row.Of("stopping", true, "pid", int64(os.Getpid())))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		s.stopOnce.Do(func() { close(s.stop) })
	case path == "/api/events":
		if !s.authQuery(r) && !s.authHeader(r) {
			writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong token")
			return
		}
		s.events(w, r)
	case strings.HasPrefix(path, "/api/spec/"):
		// The token in a header only. Cross-site requests cannot set it,
		// and POSTs must also be application/json (no simple form CSRF).
		if !s.authHeader(r) {
			writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong token")
			return
		}
		s.api(w, r, strings.TrimPrefix(path, "/api/spec/"))
	case strings.HasPrefix(path, "/api/browse/") && s.o.Mode == ModeBrowse:
		// Same posture as the spec API: the token in a header, and POSTs
		// must be application/json.
		if !s.authHeader(r) {
			writeErr(w, http.StatusForbidden, "forbidden", "missing or wrong token")
			return
		}
		s.browseAPI(w, r, strings.TrimPrefix(path, "/api/browse/"))
	default:
		writeErr(w, http.StatusNotFound, "not_found", "no such page")
	}
}

// servePage serves an HTML page, GET only. The token stays in the address
// (?t=) for as long as the page is open: a reload, a bookmark or the
// browser's history keep working, and nothing is stored in a cookie, which
// browsers would also send to every other service on 127.0.0.1.
func (s *Server) servePage(w http.ResponseWriter, r *http.Request, name string) {
	if !s.authQuery(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		if s.o.Mode == ModeBrowse {
			io.WriteString(w, needLinkPage)
		} else {
			io.WriteString(w, needSpecLinkPage)
		}
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
		return
	}
	s.serveAsset(w, r, name)
}

// needLinkPage and needSpecLinkPage answer a page request without the
// token, such as the bare address typed by hand, in each mode.
const needLinkPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>agtrack: open the full link</title></head>
<body>
<h1>This agtrack viewer needs its full link</h1>
<p>The address carries a token (<code>?t=…</code>) that this one is missing.</p>
<ul>
<li>Pick the full address from your browser history or bookmarks: start typing this address and the browser offers it.</li>
<li>Or run <code>agtrack serve</code> again: it prints the link of the running viewer.</li>
</ul>
</body></html>
`

const needSpecLinkPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>agtrack: open the full link</title></head>
<body>
<h1>This agtrack viewer needs its full link</h1>
<p>The address carries a token (<code>?t=…</code>) that this one is missing.</p>
<ul>
<li>Pick the full address from your browser history: start typing this address and the browser offers it.</li>
<li>Or use the link <code>agtrack spec serve</code> printed when it started this viewer.</li>
</ul>
</body></html>
`

func (s *Server) tokenOK(got string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

func (s *Server) authQuery(r *http.Request) bool { return s.tokenOK(r.URL.Query().Get("t")) }

func (s *Server) authHeader(r *http.Request) bool { return s.tokenOK(r.Header.Get("X-Agtrack-Token")) }

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" || strings.Contains(name, "..") || strings.HasPrefix(name, "dev/") {
		writeErr(w, http.StatusNotFound, "not_found", "no such asset")
		return
	}
	data, err := fs.ReadFile(s.assets, name)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "no such asset")
		return
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if path.Ext(name) == ".woff2" {
		ct = "font/woff2" // not in Go's built-in table; system tables vary
	}
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.Write(data)
}

func writeErr(w http.ResponseWriter, status int, token, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(render.JSONCompact(row.Of("error", token, "message", msg)))
}

func writeJSON(w http.ResponseWriter, status int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(render.JSONCompact(obj))
}

// storeErr maps a store failure onto an HTTP status with the CLI's token.
func storeErr(w http.ResponseWriter, err error) {
	e, ok := errs.As(err)
	if !ok {
		writeErr(w, http.StatusInternalServerError, errs.TokDatabase, err.Error())
		return
	}
	status := http.StatusBadRequest
	switch e.Code {
	case errs.ExitNotFound:
		status = http.StatusNotFound
	case errs.ExitConflict:
		status = http.StatusConflict
	}
	writeErr(w, status, e.Token, e.Message)
}

// --- API -------------------------------------------------------------------------------

// resolveSpec maps a spec ref from a URL to its id. In ModeSpec the server
// is bound to one spec and anything else is 404; in ModeBrowse the ref is
// resolved through the CLI's resolver. project is the spec's project
// (context-qualified) in ModeBrowse, for the page's link back to the app.
func (s *Server) resolveSpec(w http.ResponseWriter, ref string) (id int64, project string, ok bool) {
	if s.o.Mode != ModeBrowse {
		if ref != s.o.SpecRef {
			writeErr(w, http.StatusNotFound, "not_found", "this viewer serves "+s.o.SpecRef)
			return 0, "", false
		}
		return s.o.SpecID, "", true
	}
	var err error
	s.withLock(func() { id, project, err = s.o.Browse.ResolveSpec(ref) })
	if err != nil {
		storeErr(w, err)
		return 0, "", false
	}
	return id, project, true
}

// requireJSON enforces the CSRF posture on POSTs: a cross-site form cannot
// send application/json without a preflight, and there is no CORS.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		return true
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "POST bodies must be application/json")
		return false
	}
	return true
}

// api routes /api/spec/{spec}[/tasks|/diff|/markdown|/note|/note/{id}/resolve|/note/{id}/reopen|/release|/approve].
// Under spec serve the server is bound to one spec and {spec} must name it.
func (s *Server) api(w http.ResponseWriter, r *http.Request, rest string) {
	specPart, tail, _ := strings.Cut(rest, "/")
	ref, err := url.PathUnescape(specPart)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "no such spec")
		return
	}
	id, project, ok := s.resolveSpec(w, ref)
	if !ok || !requireJSON(w, r) {
		return
	}
	switch {
	case tail == "" && r.Method == http.MethodGet:
		s.locked(w, func() (any, error) {
			m, err := s.o.Store.SpecModel(id)
			if err != nil {
				return nil, err
			}
			m.Set("viewer", row.Of("actor", s.o.Viewer))
			if s.o.Mode == ModeBrowse {
				// The page shows its "← agtrack" link only when this is present.
				m.Set("serve", row.Of("project", project))
			}
			return m, nil
		})
	case tail == "tasks" && r.Method == http.MethodGet:
		s.locked(w, func() (any, error) { return s.o.Store.SpecTasks(id) })
	case tail == "diff" && r.Method == http.MethodGet:
		q := r.URL.Query()
		from, to := 0, 0
		for _, p := range []struct {
			name string
			dst  *int
		}{{"from", &from}, {"to", &to}} {
			if v := q.Get(p.name); v != "" {
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 {
					writeErr(w, http.StatusBadRequest, errs.TokInvalidArgument, p.name+" must be a revision number ≥ 1")
					return
				}
				*p.dst = n
			}
		}
		s.locked(w, func() (any, error) { return s.diff(id, from, to) })
	case tail == "markdown" && r.Method == http.MethodGet:
		s.markdown(w, r, id)
	case tail == "note" && r.Method == http.MethodPost:
		var in struct {
			Section, Quote, Prefix, Suffix, Kind, Body string
			Scope, Span                                string
			ParentID                                   *int64 `json:"parent_id"`
		}
		if !decode(w, r, &in) {
			return
		}
		kind := in.Kind
		if kind == "" {
			kind = "note"
		}
		switch kind {
		case "note", "question", "decision", "blocker", "build-note":
		default:
			writeErr(w, http.StatusBadRequest, errs.TokInvalidArgument, "kind must be note, question, decision, blocker or build-note")
			return
		}
		if strings.TrimSpace(in.Body) == "" {
			writeErr(w, http.StatusBadRequest, errs.TokInvalidArgument, "a note needs a body")
			return
		}
		var parent int64
		if in.ParentID != nil {
			parent = *in.ParentID
		}
		var note *row.Row
		var pinned string
		var modified bool
		var err error
		s.withLock(func() {
			note, pinned, modified, err = s.o.Store.SpecAddNote(id, store.SpecNoteInput{Section: in.Section, Quote: in.Quote,
				Scope: in.Scope, Span: in.Span, Prefix: in.Prefix, Suffix: in.Suffix, Kind: kind, Body: in.Body, ParentID: parent, RepoRoot: s.o.RepoRoot})
		})
		if err != nil {
			storeErr(w, err)
			return
		}
		var p any
		if pinned != "" {
			p = pinned
		}
		writeJSON(w, http.StatusCreated, row.Of("note", note, "pinned", p, "file_modified", modified))
	case strings.HasPrefix(tail, "note/") && r.Method == http.MethodPost &&
		(strings.HasSuffix(tail, "/resolve") || strings.HasSuffix(tail, "/reopen")):
		// resolve, or reopen (the viewer's undo): both answer with the note.
		idPart, action, _ := strings.Cut(strings.TrimPrefix(tail, "note/"), "/")
		nid, err := strconv.ParseInt(idPart, 10, 64)
		if err != nil || nid <= 0 || (action != "resolve" && action != "reopen") {
			writeErr(w, http.StatusNotFound, "not_found", "no such note")
			return
		}
		var in struct{ Note string }
		if !decode(w, r, &in) {
			return
		}
		s.locked(w, func() (any, error) {
			ok, err := s.o.Store.SpecNoteBelongs(id, nid)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, errs.NotFound("note", fmt.Sprint(nid), "no such note on this spec: %d", nid)
			}
			if action == "reopen" {
				_, _, err = s.o.Store.ReopenNoteThread(nid)
			} else {
				_, _, err = s.o.Store.ResolveNote(nid, in.Note, false)
			}
			if err != nil {
				return nil, err
			}
			model, err := s.o.Store.SpecModel(id)
			if err != nil {
				return nil, err
			}
			for _, n := range asRows(model.Get("notes")) {
				if n.Int("id") == nid {
					return row.Of("note", n), nil
				}
			}
			return row.Of("note", row.Of("id", nid)), nil
		})
	case tail == "release" && r.Method == http.MethodPost:
		var in struct{}
		if !decode(w, r, &in) {
			return
		}
		s.locked(w, func() (any, error) {
			n, cursor, err := s.o.Store.SpecRelease(id)
			if err != nil {
				return nil, err
			}
			return row.Of("released", int64(n), "cursor", cursor), nil
		})
	case tail == "approve" && r.Method == http.MethodPost:
		var in struct {
			Note       string
			BuildNotes []string `json:"build_notes"`
			Revision   int64    // the revision the reviewer saw; 0 = the head
		}
		if !decode(w, r, &in) {
			return
		}
		s.locked(w, func() (any, error) {
			a, bn, err := s.o.Store.SpecApproveRevision(id, in.Revision, in.Note, in.BuildNotes)
			if err != nil {
				return nil, err
			}
			if bn == nil {
				bn = []*row.Row{}
			}
			return row.Of("approval", a, "build_notes", bn), nil
		})
	default:
		writeErr(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

// markdown is GET /api/spec/{spec}/markdown?rev=N&pins=0|1: one revision's
// text as a download. The file name is built from the slug (already
// [a-z0-9-], filtered again here) and the revision number only, never from
// the title, so nothing user-written reaches the header.
func (s *Server) markdown(w http.ResponseWriter, r *http.Request, id int64) {
	q := r.URL.Query()
	rev := 0
	if v := q.Get("rev"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, errs.TokInvalidArgument, "rev must be a revision number ≥ 1")
			return
		}
		rev = n
	}
	pins := true
	switch q.Get("pins") {
	case "", "1":
	case "0":
		pins = false
	default:
		writeErr(w, http.StatusBadRequest, errs.TokInvalidArgument, "pins must be 0 or 1")
		return
	}
	var slug string
	var n int64
	var body []byte
	var err error
	s.withLock(func() { slug, n, body, err = s.o.Store.SpecExport(id, rev, pins) })
	if err != nil {
		storeErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/markdown; charset=utf-8")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-r%d.md"`, safeSlug(slug), n))
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	w.Write(body)
}

// safeSlug keeps [a-z0-9-] and replaces anything else with '-'.
func safeSlug(slug string) string {
	b := []byte(slug)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			b[i] = '-'
		}
	}
	if len(b) == 0 {
		return "spec"
	}
	return string(b)
}

// diff compares two revisions for the page. to defaults to the head; from to
// the approved revision when it is older than to, else to-1 — stepping further
// back past revisions that change no section (a lazy pin adds a revision that
// only writes an id comment), so the default shows the last real edit. A spec
// with a single revision has nothing to compare and returns no changes.
func (s *Server) diff(id int64, from, to int) (any, error) {
	model, err := s.o.Store.SpecModel(id)
	if err != nil {
		return nil, err
	}
	versions, err := s.o.Store.SpecVersions(id)
	if err != nil {
		return nil, err
	}
	sp, _ := model.Get("spec").(*row.Row)
	head := 0
	approved := 0
	if sp != nil {
		head = int(sp.Int("revision"))
		if a, ok := sp.Get("approval").(*row.Row); ok && a != nil {
			approved = int(a.Int("revision"))
		}
	}
	if to == 0 {
		to = head
	}
	stepBack := false
	if from == 0 {
		from = to - 1
		if approved > 0 && approved < to {
			from = approved
		} else {
			stepBack = true
		}
	}
	vs := make([]*row.Row, 0, len(versions))
	for _, v := range versions {
		vs = append(vs, row.Of("n", v.Int("n"), "imported_at", v.Get("imported_at"), "actor", v.Get("actor"),
			"git_branch", v.Get("git_branch"), "uncommitted", v.Get("uncommitted") == true))
	}
	out := row.Of("from", int64(from), "to", int64(to), "head", int64(head), "approved_revision", nilIfZero(approved),
		"versions", vs, "changes", []*row.Row{})
	if from < 1 || from == to {
		return out.Set("from", int64(max(from, 0))), nil
	}
	changes, err := s.o.Store.SpecDiff(id, from, to)
	if err != nil {
		return nil, err
	}
	for stepBack && len(changes) == 0 && from > 1 {
		if changes, err = s.o.Store.SpecDiff(id, from-1, to); err != nil {
			return nil, err
		}
		from--
	}
	out.Set("from", int64(from))
	if changes == nil {
		changes = []*row.Row{}
	}
	return out.Set("changes", changes), nil
}

func nilIfZero(n int) any {
	if n == 0 {
		return nil
	}
	return int64(n)
}

func asRows(v any) []*row.Row {
	rows, _ := v.([]*row.Row)
	return rows
}

// withLock runs fn holding the store mutex, releasing it even on panic.
func (s *Server) withLock(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func (s *Server) locked(w http.ResponseWriter, fn func() (any, error)) {
	var obj any
	var err error
	s.withLock(func() { obj, err = fn() })
	if err != nil {
		storeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, obj)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(body)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, errs.TokInvalidArgument, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// events is the SSE stream. The signal itself is a database row; this is a
// latency optimisation for the page (go spec §9.1.6).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "error", "streaming unsupported")
		return
	}
	// One spec's events, or (browse mode, no spec=) every event.
	specID, all := s.o.SpecID, false
	if ref := r.URL.Query().Get("spec"); ref != "" {
		id, _, ok := s.resolveSpec(w, ref)
		if !ok {
			return
		}
		specID = id
	} else if s.o.Mode == ModeBrowse {
		all = true
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			after = n
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	s.lastMu.Lock()
	s.clients++
	s.lastMu.Unlock()
	defer func() {
		s.lastMu.Lock()
		s.clients--
		s.last = time.Now()
		s.lastMu.Unlock()
	}()
	poll := time.NewTicker(500 * time.Millisecond)
	ping := time.NewTicker(15 * time.Second)
	defer poll.Stop()
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stop:
			return
		case <-ping.C:
			fmt.Fprint(w, "event: ping\ndata: {}\n\n")
			fl.Flush()
		case <-poll.C:
			var evs []*row.Row
			var err error
			s.withLock(func() {
				if all {
					evs, err = s.o.Browse.EventsAfter(after, 200)
				} else {
					evs, err = s.o.Store.SpecEventsAfter(specID, after, 200)
				}
			})
			if err != nil {
				fmt.Fprintf(w, "event: error\ndata: %s\n\n", render.JSONCompact(row.Of("message", err.Error())))
				fl.Flush()
				return
			}
			for _, e := range evs {
				after = e.Int("id")
				data := row.Of("id", e.Int("id"), "action", e.Str("action"), "actor", e.Get("actor"),
					"target", e.Get("target"), "detail", e.Get("detail"))
				if all {
					data.Set("task_id", e.Get("task_id"))
					data.Set("project_id", e.Get("project_id"))
				}
				fmt.Fprintf(w, "id: %d\nevent: agtrack\ndata: %s\n\n", after, render.JSONCompact(data))
			}
			if len(evs) > 0 {
				fl.Flush()
			}
		}
	}
}
