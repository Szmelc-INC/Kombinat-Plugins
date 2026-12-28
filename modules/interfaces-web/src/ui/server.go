package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"kombinat/interfaces-web/src/auth"
)

//go:embed static
var staticFS embed.FS

// maxBody caps a request body, like the core does.
const maxBody = 1 << 20

// uiConfig is the part of the module config the browser and the server use.
type uiConfig struct {
	Server struct {
		Port         int `json:"port"`
		LoginSeconds int `json:"login_seconds"`
		SessionHours int `json:"session_hours"`
	} `json:"server"`
	UI struct {
		Locale       string `json:"locale"`
		Theme        string `json:"theme"`
		PulseSeconds int    `json:"pulse_seconds"`
		LogLimit     int    `json:"log_limit"`
		Control      string `json:"control_module"`
	} `json:"ui"`
}

type server struct {
	core     *core
	cfg      uiConfig
	modules  string // absolute modules directory
	logins   auth.Store
	sessions auth.Store
	static   fs.FS
}

// proxied is the closed list of core routes the interface uses.
var proxied = []struct {
	method string
	path   *regexp.Regexp
}{
	{http.MethodGet, regexp.MustCompile(`^/api/(modules|events|config)$`)},
	{http.MethodGet, regexp.MustCompile(`^/api/modules/[a-z0-9-]+$`)},
	{http.MethodPost, regexp.MustCompile(`^/api/modules/[a-z0-9-]+/(enable|disable|start|stop|run)$`)},
}

// moduleFile matches what a running module may ship to the browser.
var moduleFile = regexp.MustCompile(`^/m/([a-z][a-z0-9-]*)/(page\.js|page\.css|locales/[a-z]{2}(?:-[A-Z]{2})?\.json)$`)

func (s *server) handler(port int) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /static/{file}", s.asset)
	mux.HandleFunc("GET /m/", s.moduleAsset)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.authed(s.logout))
	mux.HandleFunc("GET /boot", s.authed(s.boot))
	mux.HandleFunc("GET /doc/{name}", s.authed(s.doc))
	mux.HandleFunc("/api/", s.authed(s.proxy))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, http.StatusNotFound, "no such page") })
	return guard(port, mux)
}

// guard applies the loopback-only browser rules to every request.
func guard(port int, next http.Handler) http.Handler {
	p := ":" + strconv.Itoa(port)
	hosts := map[string]bool{"127.0.0.1" + p: true, "localhost" + p: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if !hosts[r.Host] {
			fail(w, http.StatusForbidden, "foreign Host header")
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			fail(w, http.StatusForbidden, "foreign Origin header")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				fail(w, http.StatusUnsupportedMediaType, "requests that change state need Content-Type: application/json")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		next.ServeHTTP(w, r)
	})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	answer(w, status, map[string]any{"ok": false, "error": msg})
}

// down answers why the core cannot be used; 502 offline, 503 not running.
func down(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, errDisabled) {
		status = http.StatusServiceUnavailable
	}
	fail(w, status, err.Error())
}

func bearer(r *http.Request) string {
	got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return got
}

// authed requires a browser session and a running module. The session travels
// in a header the page sets itself: no cookie, so no other site or port can
// make the browser send it.
func (s *server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.sessions.Valid(bearer(r)) {
			fail(w, http.StatusUnauthorized, "no session: run kombinat module run interfaces-web -- link")
			return
		}
		if err := s.core.running(r.Context()); err != nil {
			down(w, err)
			return
		}
		next(w, r)
	}
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	s.file(w, "index.html")
}

func (s *server) asset(w http.ResponseWriter, r *http.Request) {
	s.file(w, r.PathValue("file"))
}

var assetTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
}

func (s *server) file(w http.ResponseWriter, name string) {
	ct := assetTypes[filepath.Ext(name)]
	b, err := fs.ReadFile(s.static, name)
	if err != nil || ct == "" {
		fail(w, http.StatusNotFound, "no such file")
		return
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(b)
}

// moduleAsset serves the page of a running module: modules/NAME/ui/page.js,
// page.css and its language packs, and nothing else of the module.
func (s *server) moduleAsset(w http.ResponseWriter, r *http.Request) {
	m := moduleFile.FindStringSubmatch(r.URL.Path)
	if m == nil {
		fail(w, http.StatusNotFound, "no such module file")
		return
	}
	if err := s.core.running(r.Context()); err != nil {
		down(w, err)
		return
	}
	var view struct{}
	if err := s.core.get(r.Context(), "/api/modules/"+m[1], &view); err != nil {
		fail(w, http.StatusNotFound, "module not running")
		return
	}
	sub := m[2]
	if !strings.HasPrefix(sub, "locales/") {
		sub = "ui/" + sub
	}
	path, ok := s.inModule(m[1], sub)
	if !ok {
		fail(w, http.StatusNotFound, "no such module file")
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		fail(w, http.StatusNotFound, "no such module file")
		return
	}
	w.Header().Set("Content-Type", assetTypes[filepath.Ext(path)])
	_, _ = w.Write(b)
}

// inModule resolves a file inside one module; a link that leaves it is refused.
func (s *server) inModule(name, sub string) (string, bool) {
	dir, err := filepath.EvalSymlinks(filepath.Join(s.modules, name))
	if err != nil {
		return "", false
	}
	path, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(sub)))
	if err != nil || !strings.HasPrefix(path, dir+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Stat(path)
	return path, err == nil && info.Mode().IsRegular() && info.Size() <= maxBody
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad JSON body")
		return
	}
	if err := s.core.running(r.Context()); err != nil {
		down(w, err)
		return
	}
	if !s.logins.Take(req.Code) {
		fail(w, http.StatusUnauthorized, "the link is used, expired or wrong")
		return
	}
	session, err := s.sessions.New()
	if err != nil {
		fail(w, http.StatusInternalServerError, "the session cannot be stored")
		return
	}
	s.core.event(context.WithoutCancel(r.Context()), "login", "browser session started")
	answer(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"session": session}})
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.sessions.Drop(bearer(r)); err != nil {
		fail(w, http.StatusInternalServerError, "the session cannot be removed")
		return
	}
	s.core.event(context.WithoutCancel(r.Context()), "logout", "browser session ended")
	answer(w, http.StatusOK, map[string]any{"ok": true})
}

// boot answers what the page needs before its first paint: the UI config and
// the names of modules that ship a page.
func (s *server) boot(w http.ResponseWriter, r *http.Request) {
	pages := []string{}
	entries, _ := os.ReadDir(s.modules)
	for _, e := range entries {
		if _, ok := s.inModule(e.Name(), "ui/page.js"); ok {
			pages = append(pages, e.Name())
		}
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"ui": s.cfg.UI, "pages": pages}})
}

var moduleNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// doc answers the documentation of one module, running or not, as text.
func (s *server) doc(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if moduleNameRe.MatchString(name) {
		if path, ok := s.inModule(name, "MODULE.md"); ok {
			if b, err := os.ReadFile(path); err == nil {
				answer(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"text": string(b)}})
				return
			}
		}
	}
	fail(w, http.StatusNotFound, "no documentation for this module")
}

// proxy forwards one listed route to the core with the server's own token.
func (s *server) proxy(w http.ResponseWriter, r *http.Request) {
	allowed := false
	for _, p := range proxied {
		if p.method == r.Method && p.path.MatchString(r.URL.Path) {
			allowed = true
		}
	}
	if !allowed {
		fail(w, http.StatusNotFound, "route not available to the interface")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	path := r.URL.Path
	if path == "/api/events" {
		q := url.Values{}
		// The core's event query (DECISIONS.md 35): paging, filters and a bounded wait.
		for _, k := range []string{"after", "before", "limit", "actor", "action", "subject", "q", "wait"} {
			if v := r.URL.Query().Get(k); v != "" {
				q.Set(k, v)
			}
		}
		path += "?" + q.Encode()
	}
	res, err := s.core.do(r.Context(), r.Method, path, body)
	if err != nil {
		down(w, err)
		return
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	// The core's 401 is about the server's token, never about the browser session.
	if res.StatusCode == http.StatusUnauthorized {
		fail(w, http.StatusBadGateway, "the core refused the interface's token")
		return
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}
