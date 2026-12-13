//go:build devui

package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/l4sh/agtrack/internal/row"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDevServer runs a fake backend against the fixtures in assets/dev, so
// the viewer page (assets/index.html, app.js, app.css) can be exercised in a
// real browser without the real agtrack server, database or CLI. It asserts
// nothing; it blocks serving until interrupted.
//
//	go test -tags devui -run TestDevServer -timeout 0 -v ./internal/web
//
// go test's default -timeout would otherwise kill the listener after 10m,
// hence -timeout 0. Stop it with Ctrl+C.
func TestDevServer(t *testing.T) {
	url := startDevServer(t)
	t.Logf("devui: fixture server ready\n  %s", url)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	<-ctx.Done()
}

// TestDiagramWindowBrowser drives the diagram window (assets/diagram.js) in a
// real headless Chromium through Playwright, against the fixture server. It
// skips unless node, the playwright npm package and a Chromium are available:
//
//	AGTRACK_PW_DIR=<dir with node_modules/playwright> \
//	AGTRACK_CHROME=<chromium or chrome-headless-shell executable, optional> \
//	go test -tags devui -run TestDiagramWindowBrowser -v ./internal/web
func TestDiagramWindowBrowser(t *testing.T) {
	runBrowserScript(t, "diagram-window.js")
}

// TestSplitViewBrowser drives docking (split view) and the narrow-screen drawers
// (testdata/split-view.js) the same way, at 1400, 1100 and 390 px wide.
func TestSplitViewBrowser(t *testing.T) {
	runBrowserScript(t, "split-view.js")
}

// TestKeyboardBrowser drives the keyboard layer (testdata/keyboard.js): a keyboard-only
// walkthrough, the command palette, comment scopes, one-step resolve with undo, and untrusted
// headings in the palette and on cards, at 1280 and 390 px, light and dark.
func TestKeyboardBrowser(t *testing.T) {
	runBrowserScript(t, "keyboard.js")
}

// runBrowserScript runs a Playwright script from testdata against the fixture
// server, with the page URL as its argument.
func runBrowserScript(t *testing.T, script string) {
	t.Helper()
	pwDir := os.Getenv("AGTRACK_PW_DIR")
	if pwDir == "" {
		t.Skip("AGTRACK_PW_DIR not set (directory whose node_modules holds playwright)")
	}
	// AGTRACK_PW_DIR asks for the run (CI sets it): a broken setup fails
	// rather than skipping, so the browser checks cannot go quietly missing.
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("AGTRACK_PW_DIR is set but node was not found")
	}
	if _, err := os.Stat(filepath.Join(pwDir, "node_modules", "playwright")); err != nil {
		t.Fatalf("AGTRACK_PW_DIR is set but playwright is not installed in %s", pwDir)
	}
	url := startDevServer(t)
	cmd := exec.Command(node, filepath.Join("testdata", script), url)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser checks failed: %v", err)
	}
}

// startDevServer serves the fixtures on a loopback port and returns the page
// URL (with the capability token). The listener closes when t finishes.
func startDevServer(t *testing.T) string {
	t.Helper()
	doc := mustReadJSONObject(t, "assets/dev/fixture.json")
	tasks := mustReadJSONObject(t, "assets/dev/fixture-tasks.json")
	diff := mustReadJSONObject(t, "assets/dev/fixture-diff.json")

	srv := newDevServer(doc, tasks)
	srv.diff = diff

	mux := http.NewServeMux()
	mux.HandleFunc("/s/", srv.handleIndex)
	mux.Handle("/assets/", http.FileServer(http.FS(Assets)))
	mux.HandleFunc("/api/spec/", srv.handleAPI)
	mux.HandleFunc("/api/events", srv.handleEvents)
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) {
		// The same challenge answer as the real server: the page checks it
		// before reconnecting after a lost stream.
		writeJSON(w, http.StatusOK, row.Of("proof", Proof(srv.token, r.Header.Get(ChallengeHeader)), "pid", int64(1)))
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	spec, _ := doc["spec"].(map[string]any)
	slug, _ := spec["slug"].(string)
	if slug == "" {
		slug = "auth"
	}
	url := fmt.Sprintf("http://%s/s/%s?t=%s", ln.Addr().String(), slug, srv.token)

	httpSrv := &http.Server{Handler: mux}
	go func() {
		_ = httpSrv.Serve(ln)
	}()
	t.Cleanup(func() { _ = httpSrv.Close() })
	return url
}

// --- fake backend ---------------------------------------------------------

type devServer struct {
	token string

	mu       sync.Mutex
	doc      map[string]any
	tasks    map[string]any
	diff     map[string]any
	viewer   string
	nextNote int64
	cursor   int64

	subMu sync.Mutex
	subs  map[chan sseEvent]struct{}
}

type sseEvent struct {
	id     int64
	action string
	target string
	detail string
}

func newDevServer(doc, tasks map[string]any) *devServer {
	s := &devServer{
		token: mustToken(),
		doc:   doc,
		tasks: tasks,
		subs:  map[chan sseEvent]struct{}{},
	}
	s.nextNote = 1000
	s.viewer = "web:dev"
	if v, ok := doc["viewer"].(map[string]any); ok {
		if a, _ := v["actor"].(string); a != "" {
			s.viewer = a
		}
	}
	if c, ok := doc["cursor"].(float64); ok {
		s.cursor = int64(c)
	}
	return s
}

// actor is the fixture's viewer, so notes posted from the page read as the
// reviewer's own (as `spec serve --as` does for real).
// Read once at start: handlers mutate s.doc under s.mu, the SSE loop does not hold it.
func (s *devServer) actor() string { return s.viewer }

func (s *devServer) checkToken(r *http.Request) bool {
	if t := r.URL.Query().Get("t"); t != "" {
		return t == s.token
	}
	return r.Header.Get("X-Agtrack-Token") == s.token
}

func (s *devServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !s.checkToken(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	f, err := Assets.Open("assets/index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprint(w, "") // ensure header sent before copy below
	buf := make([]byte, 32*1024)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
}

func (s *devServer) handleAPI(w http.ResponseWriter, r *http.Request) {
	if !s.checkToken(r) {
		devErr(w, http.StatusForbidden, "forbidden", "bad token")
		return
	}
	// /api/spec/{spec}[/tasks|/diff|/note|/note/{id}/resolve|/release|/approve]
	rest := strings.TrimPrefix(r.URL.Path, "/api/spec/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		devErr(w, http.StatusNotFound, "not_found", "spec not found")
		return
	}
	sub := ""
	if len(parts) > 1 {
		sub = strings.Join(parts[1:], "/")
	}

	switch {
	case sub == "" && r.Method == http.MethodGet:
		s.mu.Lock()
		defer s.mu.Unlock()
		devJSON(w, http.StatusOK, s.doc)
	case sub == "tasks" && r.Method == http.MethodGet:
		s.mu.Lock()
		defer s.mu.Unlock()
		devJSON(w, http.StatusOK, s.tasks)
	case sub == "diff" && r.Method == http.MethodGet:
		// The fixture holds one comparison; from/to are echoed so the
		// revision picker round-trips, the changes stay the same.
		s.mu.Lock()
		defer s.mu.Unlock()
		out := map[string]any{}
		for k, v := range s.diff {
			out[k] = v
		}
		for _, k := range []string{"from", "to"} {
			if v, err := strconv.Atoi(r.URL.Query().Get(k)); err == nil {
				out[k] = v
			}
		}
		devJSON(w, http.StatusOK, out)
	case sub == "note" && r.Method == http.MethodPost:
		s.createNote(w, r)
	case strings.HasSuffix(sub, "/resolve") && r.Method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(sub, "note/"), "/resolve")
		s.resolveNote(w, r, id)
	case strings.HasSuffix(sub, "/reopen") && r.Method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(sub, "note/"), "/reopen")
		s.reopenNote(w, r, id)
	case sub == "markdown" && r.Method == http.MethodGet:
		s.mu.Lock()
		spec, _ := s.doc["spec"].(map[string]any)
		slug, _ := spec["slug"].(string)
		s.mu.Unlock()
		rev := r.URL.Query().Get("rev")
		if _, err := strconv.Atoi(rev); err != nil {
			devErr(w, http.StatusBadRequest, "invalid_argument", "rev must be a number")
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-r%s.md"`, slug, rev))
		fmt.Fprintf(w, "# %s\n\nrevision %s, pins=%s\n", slug, rev, r.URL.Query().Get("pins"))
	case sub == "release" && r.Method == http.MethodPost:
		s.release(w, r)
	case sub == "approve" && r.Method == http.MethodPost:
		s.approve(w, r)
	default:
		devErr(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

type noteRequest struct {
	Scope    string `json:"scope"`
	Span     string `json:"span"`
	Section  string `json:"section"`
	Quote    string `json:"quote"`
	Prefix   string `json:"prefix"`
	Suffix   string `json:"suffix"`
	Kind     string `json:"kind"`
	Body     string `json:"body"`
	ParentID *int64 `json:"parent_id"`
}

func (s *devServer) createNote(w http.ResponseWriter, r *http.Request) {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		devErr(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "expected application/json")
		return
	}
	var req noteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		devErr(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if req.Body == "" {
		devErr(w, http.StatusBadRequest, "invalid_argument", "body is required")
		return
	}
	if req.Kind == "" {
		req.Kind = "note"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	section := req.Section
	anchor := section
	var pinned any
	sections, _ := s.doc["sections"].([]any)
	for _, raw := range sections {
		sec, _ := raw.(map[string]any)
		if sec["slug"] == section {
			if pin, _ := sec["pin"].(string); pin != "" {
				anchor = pin
			} else {
				anchor = "auto-" + strconv.FormatInt(s.nextNote, 36)
				sec["pin"] = anchor
				pinned = anchor
			}
			break
		}
	}

	if req.ParentID != nil {
		notes, _ := s.doc["notes"].([]any)
		for _, raw := range notes {
			n, _ := raw.(map[string]any)
			if numID(n["id"]) == *req.ParentID {
				section, _ = n["section"].(string)
				anchor, _ = n["anchor"].(string)
				break
			}
		}
	}

	id := s.nextNote
	s.nextNote++
	var parentID any
	scope := req.Scope
	if req.ParentID != nil {
		parentID = *req.ParentID
		scope = ""
	} else if scope == "" {
		// The real server infers the scope the same way (store.SpecNoteInput).
		switch {
		case req.Span != "":
			scope = "range"
		case req.Section == "":
			scope = "spec"
		case req.Quote != "":
			scope = "quote"
		default:
			scope = "section"
		}
	}
	if scope == "spec" {
		section, anchor = "", ""
	}
	note := map[string]any{
		"scope": nullableString(scope), "span": nullableString(req.Span), "orphaned": false,
		"id": id, "section": nullableString(section), "anchor": nullableString(anchor),
		"kind": req.Kind, "body": req.Body, "actor": s.actor(),
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"quote":      nullableString(req.Quote), "quote_ok": true,
		"parent_id": parentID, "resolved_at": nil, "resolved_by": nil,
		"released": false,
	}
	notes, _ := s.doc["notes"].([]any)
	s.doc["notes"] = append(notes, note)

	if spec, ok := s.doc["spec"].(map[string]any); ok {
		pc, _ := spec["pending_comments"].(float64)
		spec["pending_comments"] = pc + 1
	}

	s.publish("spec-note", section, req.Body)
	devJSON(w, http.StatusCreated, map[string]any{"note": note, "pinned": pinned, "file_modified": true})
}

func (s *devServer) resolveNote(w http.ResponseWriter, r *http.Request, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		devErr(w, http.StatusBadRequest, "invalid_argument", "bad note id")
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	s.mu.Lock()
	defer s.mu.Unlock()
	notes, _ := s.doc["notes"].([]any)
	for _, raw := range notes {
		n, _ := raw.(map[string]any)
		if numID(n["id"]) == id {
			if n["resolved_at"] == nil {
				now := time.Now().UTC().Format(time.RFC3339)
				n["resolved_at"] = now
				n["resolved_by"] = s.actor()
				// As the store does: resolving a thread resolves its open replies.
				for _, raw := range notes {
					if c, _ := raw.(map[string]any); numID(c["parent_id"]) == id && c["resolved_at"] == nil {
						c["resolved_at"] = now
						c["resolved_by"] = s.actor()
						c["cascaded"] = true
					}
				}
				s.publish("spec-note-resolved", fmt.Sprint(n["section"]), req.Note)
			}
			devJSON(w, http.StatusOK, map[string]any{"note": n})
			return
		}
	}
	devErr(w, http.StatusNotFound, "not_found", "note not found")
}

func (s *devServer) reopenNote(w http.ResponseWriter, r *http.Request, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		devErr(w, http.StatusBadRequest, "invalid_argument", "bad note id")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	notes, _ := s.doc["notes"].([]any)
	for _, raw := range notes {
		n, _ := raw.(map[string]any)
		if numID(n["id"]) == id {
			if n["resolved_at"] != nil {
				n["resolved_at"] = nil
				n["resolved_by"] = nil
				// The undo restores the replies the resolve cascaded to.
				for _, raw := range notes {
					if c, _ := raw.(map[string]any); numID(c["parent_id"]) == id && c["cascaded"] == true {
						c["resolved_at"] = nil
						c["resolved_by"] = nil
						delete(c, "cascaded")
					}
				}
				s.publish("note-reopened", fmt.Sprint(n["section"]), "")
			}
			devJSON(w, http.StatusOK, map[string]any{"note": n})
			return
		}
	}
	devErr(w, http.StatusNotFound, "not_found", "note not found")
}

func (s *devServer) release(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	notes, _ := s.doc["notes"].([]any)
	released := 0
	for _, raw := range notes {
		n, _ := raw.(map[string]any)
		if rel, _ := n["released"].(bool); !rel {
			n["released"] = true
			released++
		}
	}
	if spec, ok := s.doc["spec"].(map[string]any); ok {
		spec["pending_comments"] = float64(0)
	}
	if released > 0 {
		s.publish("spec-released", "", fmt.Sprintf("%d comment(s)", released))
	}
	devJSON(w, http.StatusOK, map[string]any{"released": released, "cursor": s.cursor})
}

func (s *devServer) approve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Note       string   `json:"note"`
		BuildNotes []string `json:"build_notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		devErr(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	spec, _ := s.doc["spec"].(map[string]any)
	revision, _ := spec["revision"].(float64)
	approval := map[string]any{
		"id": s.nextNote, "by": s.actor(), "at": time.Now().UTC().Format(time.RFC3339),
		"revision": revision, "note": req.Note,
	}
	s.nextNote++
	spec["approval"] = approval
	spec["approval_stale"] = false

	buildNotes, _ := s.doc["build_notes"].([]any)
	var added []map[string]any
	for _, body := range req.BuildNotes {
		bn := map[string]any{
			"id": s.nextNote, "body": body, "actor": s.actor(),
			"created_at": time.Now().UTC().Format(time.RFC3339),
		}
		s.nextNote++
		buildNotes = append(buildNotes, bn)
		added = append(added, bn)
	}
	s.doc["build_notes"] = buildNotes

	s.publish("spec-approved", "", req.Note)
	devJSON(w, http.StatusOK, map[string]any{"approval": approval, "build_notes": added})
}

func (s *devServer) publish(action, target, detail string) {
	s.cursor++
	ev := sseEvent{id: s.cursor, action: action, target: target, detail: detail}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *devServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.checkToken(r) {
		devErr(w, http.StatusForbidden, "forbidden", "bad token")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch := make(chan sseEvent, 8)
	s.subMu.Lock()
	s.subs[ch] = struct{}{}
	s.subMu.Unlock()
	defer func() {
		s.subMu.Lock()
		delete(s.subs, ch)
		s.subMu.Unlock()
	}()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			payload, _ := json.Marshal(map[string]any{
				"id": ev.id, "action": ev.action, "actor": s.actor(),
				"target": ev.target, "detail": ev.detail,
			})
			fmt.Fprintf(w, "id: %d\nevent: agtrack\ndata: %s\n\n", ev.id, payload)
			flusher.Flush()
		case <-ping.C:
			fmt.Fprint(w, "event: ping\ndata: {}\n\n")
			flusher.Flush()
		}
	}
}

// --- helpers ---------------------------------------------------------------

func mustReadJSONObject(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := Assets.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return v
}

func mustToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func devJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func devErr(w http.ResponseWriter, status int, token, message string) {
	devJSON(w, status, map[string]any{"error": token, "message": message})
}

// numID reads a note id whether it came from the fixture (JSON float64) or
// was minted in this session (int64).
func numID(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	}
	return -1
}
