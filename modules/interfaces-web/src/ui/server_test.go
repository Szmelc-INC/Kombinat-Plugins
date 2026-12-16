package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"kombinat/interfaces-web/src/auth"
)

const testPort = 2140

type fixture struct {
	t    *testing.T
	s    *server
	h    http.Handler
	root string
	seen []*http.Request
	off  bool // the module is not running
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir()}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.seen = append(f.seen, r)
		if f.off && r.URL.Path == "/api/modules/interfaces-web" || r.URL.Path == "/api/modules/off" {
			http.Error(w, "{}", http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"data":{"path":%q}}`, r.URL.RequestURI())
	}))
	t.Cleanup(upstream.Close)
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.write("var/run/api.json", `{"port":`+u.Port()+`}`)
	f.write("secrets/api_token", "core-token\n")
	f.write("modules/demo/ui/page.js", "export default 1")
	f.write("modules/demo/secret.txt", "no")
	f.write("modules/off/ui/page.js", "off")
	f.s = &server{
		core:     newCore(f.root),
		modules:  filepath.Join(f.root, "modules"),
		logins:   auth.Store{Dir: filepath.Join(f.root, "logins"), TTL: time.Minute},
		sessions: auth.Store{Dir: filepath.Join(f.root, "sessions"), TTL: time.Minute},
		static:   fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
	}
	f.h = f.s.handler(testPort)
	return f
}

func (f *fixture) write(rel, data string) {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) session() string {
	f.t.Helper()
	s, err := f.s.sessions.New()
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// do sends one request with the right Host; headers override.
func (f *fixture) do(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = fmt.Sprintf("127.0.0.1:%d", testPort)
	if method != http.MethodGet {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *fixture) want(code int, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	w := f.do(method, path, body, headers)
	if w.Code != code {
		f.t.Errorf("%s %s: %d, want %d: %s", method, path, w.Code, code, w.Body)
	}
	return w
}

func TestGuard(t *testing.T) {
	f := newFixture(t)
	w := f.want(200, "GET", "/", "", nil)
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
		t.Errorf("CSP: %s", csp)
	}
	f.want(403, "GET", "/", "", map[string]string{"Host": "evil.example"})
	f.want(403, "GET", "/", "", map[string]string{"Host": "127.0.0.1:2139"})
	f.want(403, "GET", "/", "", map[string]string{"Origin": "http://evil.example"})
	f.want(403, "GET", "/", "", map[string]string{"Origin": "http://127.0.0.1:2138"})
	f.want(415, "POST", "/login", "code=x", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	f.want(404, "GET", "/static/nope.css", "", nil)
	f.want(404, "GET", "/static/..%2findex.html", "", nil)
}

func TestSessionIsRequired(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/boot", "/api/modules", "/api/config"} {
		f.want(401, "GET", path, "", nil)
		f.want(401, "GET", path, "", map[string]string{"Authorization": "Bearer core-token"})
		f.want(401, "GET", path, "", map[string]string{"Authorization": "Bearer " + strings.Repeat("a", 64)})
		f.want(401, "GET", path, "", map[string]string{"Cookie": "session=" + f.session()})
	}
	if len(f.seen) != 0 {
		t.Errorf("%d requests reached the core without a session", len(f.seen))
	}
}

func TestLoginOnce(t *testing.T) {
	f := newFixture(t)
	code, err := f.s.logins.New()
	if err != nil {
		t.Fatal(err)
	}
	body := `{"code":"` + code + `"}`
	w := f.want(200, "POST", "/login", body, nil)
	var doc struct{ Data struct{ Session string } }
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || doc.Data.Session == "" {
		t.Fatalf("login answer: %s", w.Body)
	}
	f.want(401, "POST", "/login", body, nil)
	f.want(401, "POST", "/login", `{"code":"../../etc/passwd"}`, nil)
	f.want(401, "POST", "/login", `{"code":""}`, nil)
	hdr := map[string]string{"Authorization": "Bearer " + doc.Data.Session}
	f.want(200, "GET", "/boot", "", hdr)
	f.want(200, "POST", "/logout", "{}", hdr)
	f.want(401, "GET", "/boot", "", hdr)
	// No usable secret stays on disk.
	for _, dir := range []string{"logins", "sessions"} {
		entries, _ := os.ReadDir(filepath.Join(f.root, dir))
		for _, e := range entries {
			if e.Name() == code || e.Name() == doc.Data.Session {
				t.Errorf("%s holds a plain secret", dir)
			}
		}
	}
}

func TestExpiry(t *testing.T) {
	f := newFixture(t)
	s := f.session()
	entries, _ := os.ReadDir(f.s.sessions.Dir)
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(filepath.Join(f.s.sessions.Dir, entries[0].Name()), old, old); err != nil {
		t.Fatal(err)
	}
	f.want(401, "GET", "/boot", "", map[string]string{"Authorization": "Bearer " + s})
}

func TestProxy(t *testing.T) {
	f := newFixture(t)
	s := f.session()
	hdr := map[string]string{"Authorization": "Bearer " + s, "Cookie": "x=y", "X-Other": "z"}
	w := f.want(200, "GET", "/api/events?after=3&limit=5&evil=1", "", hdr)
	if !strings.Contains(w.Body.String(), `/api/events?after=3&limit=5`) && !strings.Contains(w.Body.String(), "/api/events?after=3&limit=5") {
		t.Errorf("proxied: %s", w.Body)
	}
	w = f.want(200, "GET", "/api/events?action=tasks&q=milk&wait=5&before=9&evil=1", "", hdr)
	if !strings.Contains(w.Body.String(), "/api/events?action=tasks\u0026before=9\u0026q=milk\u0026wait=5") && !strings.Contains(w.Body.String(), "/api/events?action=tasks&before=9&q=milk&wait=5") {
		t.Errorf("filters must pass, unknown keys not: %s", w.Body)
	}
	last := f.seen[len(f.seen)-1]
	if got := last.Header.Get("Authorization"); got != "Bearer core-token" {
		t.Errorf("the core saw %q", got)
	}
	if last.Header.Get("Cookie") != "" || last.Header.Get("X-Other") != "" || last.Header.Get("Origin") != "" {
		t.Errorf("browser headers reached the core: %v", last.Header)
	}
	f.want(200, "POST", "/api/modules/demo/run", `{"entrypoint":"cli"}`, hdr)
	for _, bad := range [][2]string{
		{"POST", "/api/events"}, {"POST", "/api/config"}, {"DELETE", "/api/modules/demo"},
		{"POST", "/api/modules/demo/nuke"}, {"GET", "/api/other"}, {"GET", "/api/modules/Demo"},
	} {
		f.want(404, bad[0], bad[1], "{}", hdr)
	}
	f.want(413, "POST", "/api/modules/demo/run", strings.Repeat("x", maxBody+1), hdr)
	f.write("secrets/token-web", "web-token")
	f.want(200, "GET", "/api/modules", "", hdr)
	if got := f.seen[len(f.seen)-1].Header.Get("Authorization"); got != "Bearer web-token" {
		t.Errorf("token-web is not preferred: %q", got)
	}
}

func TestLifecycleAndOffline(t *testing.T) {
	f := newFixture(t)
	hdr := map[string]string{"Authorization": "Bearer " + f.session()}
	f.off = true
	f.want(503, "GET", "/api/modules", "", hdr)
	f.want(503, "GET", "/m/demo/page.js", "", nil)
	f.want(503, "POST", "/login", `{"code":"x"}`, nil)
	f.s.core.checked = time.Time{}
	if err := os.Remove(filepath.Join(f.root, "var/run/api.json")); err != nil {
		t.Fatal(err)
	}
	f.want(502, "GET", "/boot", "", hdr)
	f.want(200, "GET", "/", "", nil)
}

func TestModuleFiles(t *testing.T) {
	f := newFixture(t)
	f.write("modules/demo/locales/pl.json", "{}")
	w := f.want(200, "GET", "/m/demo/page.js", "", nil)
	if b, _ := io.ReadAll(w.Body); string(b) != "export default 1" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("page.js: %s %s", w.Header(), b)
	}
	f.want(200, "GET", "/m/demo/locales/pl.json", "", nil)
	f.want(404, "GET", "/m/off/page.js", "", nil)
	f.want(404, "GET", "/m/demo/secret.txt", "", nil)
	f.want(404, "GET", "/m/demo/page.css", "", nil)
	for _, p := range []string{"/m/demo/..%2fsecret.txt", "/m/..%2fdemo/page.js", "/m/demo/locales/..%2f..%2fsecret.txt"} {
		f.want(404, "GET", p, "", nil)
	}
	f.write("outside.js", "outside")
	if err := os.Symlink(filepath.Join(f.root, "outside.js"), filepath.Join(f.root, "modules/demo/ui/page.css")); err != nil {
		t.Fatal(err)
	}
	f.want(404, "GET", "/m/demo/page.css", "", nil)
	w = f.want(200, "GET", "/boot", "", map[string]string{"Authorization": "Bearer " + f.session()})
	if !strings.Contains(w.Body.String(), `"pages":["demo","off"]`) {
		t.Errorf("boot: %s", w.Body)
	}
}

// TestTexts checks that every text key the page names exists in the English pack.
func TestTexts(t *testing.T) {
	var pack map[string]string
	b, err := os.ReadFile("../../locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &pack); err != nil {
		t.Fatal(err)
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range strings.Split(string(js), "t('")[1:] {
		key, _, _ := strings.Cut(part, "'")
		if strings.HasSuffix(key, ".") || !strings.ContainsAny(key, "abcdefghijklmnopqrstuvwxyz") || strings.ContainsAny(key, " <(") {
			continue
		}
		if _, ok := pack["module.interfaces-web."+key]; !ok && strings.Contains(string(js), " t('"+key+"'") {
			t.Errorf("no text for %q", key)
		}
	}
}
