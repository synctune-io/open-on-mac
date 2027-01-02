package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const login = "ada@example.com"

// fakeMac records what would run, so no test opens an app.
type fakeMac struct {
	mu      sync.Mutex
	calls   []string
	running map[string]bool
	script  func() (string, error)
	openErr error
	stays   bool // the app does not quit when asked
}

func (m *fakeMac) run(_ context.Context, dir, name string, args ...string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	last := args[max(len(args)-1, 0):]
	switch name {
	case "/usr/bin/lsappinfo":
		if m.running[strings.TrimPrefix(last[0], "bundleid=")] {
			return "ASN:0x0-0x1:", nil
		}
		return "", nil
	case "/usr/bin/open":
		m.calls = append(m.calls, "open "+strings.Join(args, " "))
		if m.openErr != nil {
			return "LSCopyApplicationURLsForBundleIdentifier() failed", m.openErr
		}
		m.running[last[0]] = true
		return "", nil
	}
	if name == "/usr/bin/osascript" {
		m.calls = append(m.calls, "quit "+last[0])
		if !m.stays {
			delete(m.running, last[0])
		}
		return "", nil
	}
	m.calls = append(m.calls, filepath.Base(dir)+": "+name)
	return m.script()
}

func (m *fakeMac) seen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.calls...)
}

func setup(t *testing.T, apps ...App) (*fakeMac, *Opener, http.Handler) {
	t.Helper()
	mac := &fakeMac{running: map[string]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	opener := newOpener(ctx, apps, mac.run)
	opener.poll = time.Millisecond
	t.Cleanup(func() { cancel(); opener.jobs.Wait() })
	return mac, opener, newHandler(Config{AllowedLogins: []string{login}, Apps: apps}, opener)
}

var notes = App{ID: "notes", Name: "Notes", BundleID: "com.example.notes"}

func request(method, path string, change func(*http.Request)) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "mac.example.ts.net:8445"
	r.Header.Set(loginHeader, login)
	r.Header.Set(actionHeader, "1")
	if change != nil {
		change(r)
	}
	return r
}

func send(handler http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestOpensAnApp(t *testing.T) {
	mac, opener, handler := setup(t, notes)
	if w := send(handler, request("POST", "/api/v1/apps/notes/open", nil)); w.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	opener.jobs.Wait()
	if got := mac.seen(); len(got) != 1 || got[0] != "open -b com.example.notes" {
		t.Fatalf("ran %v", got)
	}
	var status Status
	if err := json.Unmarshal(send(handler, request("GET", "/api/v1/apps/notes", nil)).Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.State != Running || status.Error != "" {
		t.Fatalf("got %+v", status)
	}
}

func TestSaysWhyAnAppDidNotOpen(t *testing.T) {
	mac, opener, _ := setup(t, notes)
	mac.openErr = errors.New("exit status 1")
	opener.open(notes)
	opener.jobs.Wait()
	status := opener.status(context.Background(), notes)
	if status.State != Stopped || status.Error != "Notes is not installed on this Mac" {
		t.Fatalf("got %+v", status)
	}
}

func TestClosesAnApp(t *testing.T) {
	mac, opener, handler := setup(t, notes)
	mac.running[notes.BundleID] = true
	if w := send(handler, request("POST", "/api/v1/apps/notes/close", nil)); w.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	opener.jobs.Wait()
	if got := mac.seen(); len(got) != 1 || got[0] != "quit com.example.notes" {
		t.Fatalf("ran %v", got)
	}
	if status := opener.status(context.Background(), notes); status.State != Stopped || status.Error != "" || !status.CanClose {
		t.Fatalf("got %+v", status)
	}
}

func TestSaysWhenAnAppStaysOpen(t *testing.T) {
	mac, opener, _ := setup(t, notes)
	opener.quit = 5 * time.Millisecond
	mac.running[notes.BundleID], mac.stays = true, true
	opener.close(notes)
	opener.jobs.Wait()
	status := opener.status(context.Background(), notes)
	if status.State != Running || !strings.HasPrefix(status.Error, "Notes is still open") {
		t.Fatalf("got %+v", status)
	}
	delete(mac.running, notes.BundleID)
	if status := opener.status(context.Background(), notes); status.Error != "" {
		t.Fatalf("closed later, but still says %q", status.Error)
	}
}

func TestRefusesCallers(t *testing.T) {
	cases := map[string]struct {
		method, path string
		change       func(*http.Request)
		code         int
	}{
		"no login":            {"GET", "/api/v1/apps", func(r *http.Request) { r.Header.Del(loginHeader) }, 403},
		"another login":       {"GET", "/api/v1/apps", func(r *http.Request) { r.Header.Set(loginHeader, "eve@example.com") }, 403},
		"page without login":  {"GET", "/", func(r *http.Request) { r.Header.Del(loginHeader) }, 403},
		"another host name":   {"GET", "/api/v1/apps", func(r *http.Request) { r.Host = "evil.example" }, 403},
		"no action header":    {"POST", "/api/v1/apps/notes/open", func(r *http.Request) { r.Header.Del(actionHeader) }, 403},
		"another website":     {"POST", "/api/v1/apps/notes/open", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		"another port":        {"POST", "/api/v1/apps/notes/open", func(r *http.Request) { r.Header.Set("Origin", "https://mac.example.ts.net:10000") }, 403},
		"app not on the list": {"POST", "/api/v1/apps/com.apple.Terminal/open", nil, 404},
		"closing unasked":     {"POST", "/api/v1/apps/notes/close", func(r *http.Request) { r.Header.Del(actionHeader) }, 403},
		"closing unlisted":    {"POST", "/api/v1/apps/com.apple.Terminal/close", nil, 404},
		"closing with GET":    {"GET", "/api/v1/apps/notes/close", nil, 405},
		"opening with GET":    {"GET", "/api/v1/apps/notes/open", nil, 405},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			mac, opener, handler := setup(t, notes)
			if w := send(handler, request(test.method, test.path, test.change)); w.Code != test.code {
				t.Fatalf("status %d, want %d: %s", w.Code, test.code, w.Body)
			}
			opener.jobs.Wait()
			if got := mac.seen(); len(got) != 0 {
				t.Fatalf("ran %v", got)
			}
		})
	}
}

func TestAcceptsItsOwnPage(t *testing.T) {
	_, _, handler := setup(t, notes)
	w := send(handler, request("POST", "/api/v1/apps/notes/open", func(r *http.Request) { r.Header.Set("Origin", "https://mac.example.ts.net:8445") }))
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d", w.Code)
	}
}

func TestIdentityNeedsNoLogin(t *testing.T) {
	_, _, handler := setup(t)
	w := send(handler, request("GET", "/api/v1/identity", func(r *http.Request) { r.Header.Del(loginHeader) }))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"apiVersion":1,"app":"open-on-mac"}` {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}

// stackApp returns a stack whose server answers as the given app once up is called.
func stackApp(t *testing.T, answersAs string) (app App, up func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	started := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-started:
			fmt.Fprintf(w, `{"app":%q,"apiVersion":1}`, answersAs)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), fmt.Appendf(nil, "OTHER=1\nWEB_PORT=\"%d\" # moved\n", port), 0o600); err != nil {
		t.Fatal(err)
	}
	return App{ID: "files", Name: "Files", Stack: &Stack{
		Dir: dir, Command: []string{"./up"}, EnvFile: ".env", IdentityApp: "files",
		IdentityPort: Port{Key: "WEB_PORT", Default: 1}, PagePort: Port{Key: "PAGE_PORT", Default: 8080},
	}}, sync.OnceFunc(func() { close(started) })
}

func TestStartsAStackOnceThenShowsItsPage(t *testing.T) {
	app, up := stackApp(t, "files")
	mac, opener, _ := setup(t, app)
	release := make(chan struct{})
	mac.script = func() (string, error) { <-release; up(); return "", nil }
	opener.open(app)
	opener.open(app)
	opener.mu.Lock()
	starting := opener.busy[app.ID] == Starting
	opener.mu.Unlock()
	if !starting {
		t.Fatal("not starting")
	}
	close(release)
	opener.jobs.Wait()
	opener.open(app)
	opener.jobs.Wait()
	want := filepath.Base(app.Stack.Dir) + ": ./up,open http://localhost:8080,open http://localhost:8080"
	if got := strings.Join(mac.seen(), ","); got != want {
		t.Fatalf("ran %s, want %s", got, want)
	}
}

func TestStopsAStack(t *testing.T) {
	app, up := stackApp(t, "files")
	up()
	mac, opener, handler := setup(t, app)
	w := send(handler, request("POST", "/api/v1/apps/files/close", nil))
	if w.Code != http.StatusConflict || len(mac.seen()) != 0 {
		t.Fatalf("without a stop command: %d, ran %v", w.Code, mac.seen())
	}
	app.Stack.StopCommand = []string{"./down"}
	opener.quit = 5 * time.Millisecond
	mac.script = func() (string, error) { return "", nil }
	opener.close(app)
	opener.jobs.Wait()
	if got := opener.status(context.Background(), app).Error; got != "Files was stopped, but still answers" {
		t.Fatalf("got %q", got)
	}
	mac.script = func() (string, error) { app.Stack.IdentityApp = "gone"; return "", nil }
	opener.close(app)
	opener.jobs.Wait()
	if status := opener.status(context.Background(), app); status.State != Stopped || status.Error != "" {
		t.Fatalf("got %+v", status)
	}
	if got, want := mac.seen()[1], filepath.Base(app.Stack.Dir)+": ./down"; got != want {
		t.Fatalf("ran %s, want %s", got, want)
	}
}

func TestStackReportsTheScriptsError(t *testing.T) {
	app, _ := stackApp(t, "files")
	mac, opener, _ := setup(t, app)
	mac.script = func() (string, error) { return "checking\n.env does not exist\n", errors.New("exit status 1") }
	opener.open(app)
	opener.jobs.Wait()
	if got := opener.status(context.Background(), app).Error; got != "Files did not start: .env does not exist" {
		t.Fatalf("got %q", got)
	}
}

func TestAnotherAppOnTheStacksPortIsNotTheStack(t *testing.T) {
	app, up := stackApp(t, "something-else")
	up()
	_, opener, _ := setup(t, app)
	if state := opener.status(context.Background(), app).State; state != Stopped {
		t.Fatalf("got %s", state)
	}
}

func TestSettings(t *testing.T) {
	if err := defaultConfig(login).validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"unknown field": `{"port":1,"httpsPort":2,"allowedLogins":["a"],"apps":[],"shell":true}`,
		"no logins":     `{"port":1,"httpsPort":2,"allowedLogins":[],"apps":[]}`,
		"both kinds":    `{"port":1,"httpsPort":2,"allowedLogins":["a"],"apps":[{"id":"a","name":"A"}]}`,
		"bundle flag":   `{"port":1,"httpsPort":2,"allowedLogins":["a"],"apps":[{"id":"a","name":"A","bundleId":"-a"}]}`,
		"twice":         `{"port":1,"httpsPort":2,"allowedLogins":["a"],"apps":[{"id":"a","name":"A","bundleId":"a.b"},{"id":"a","name":"A","bundleId":"a.c"}]}`,
	}
	for name, text := range bad {
		file := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(file); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestReadsTailscale(t *testing.T) {
	self, err := readTailnet([]byte(`{"Self":{"DNSName":"mac.example.ts.net.","UserID":7},"User":{"7":{"LoginName":"ada@example.com"}}}`))
	if err != nil || self.name != "mac.example.ts.net" || self.login != login {
		t.Fatalf("got %+v %v", self, err)
	}
	served := []byte(`{"TCP":{"443":{"HTTPS":true},"22":{"TCPForward":"127.0.0.1:22"}},"Web":{"mac.example.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:9"}}}}}`)
	for port, want := range map[int]string{443: "http://127.0.0.1:9", 22: "another service", 8445: ""} {
		if got, err := mountTarget(served, port); err != nil || got != want {
			t.Errorf("port %d: %q %v", port, got, err)
		}
	}
}

func TestPassesPagesOn(t *testing.T) {
	const webView = "Mozilla/5.0 (Linux; Android 16; Phone; wv) AppleWebKit/537.36"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		fmt.Fprintf(w, "other app %s %s %s %s", r.URL.Path, r.Host, r.Header.Get(loginHeader), r.Header.Get("X-Forwarded-For"))
	}))
	defer other.Close()
	opener := newOpener(context.Background(), nil, nil)
	config := Config{AllowedLogins: []string{login}, PassOn: &PassOn{UserAgent: "; wv)", Port: other.Listener.Addr().(*net.TCPAddr).Port}}
	handler := newHandler(config, opener)
	from := func(agent string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("User-Agent", agent)
			r.Header.Set("X-Forwarded-For", "100.64.0.9")
		}
	}

	w := send(handler, request("GET", "/assets/app.js", from(webView)))
	if want := "other app /assets/app.js mac.example.ts.net:8445 " + login + " 100.64.0.9"; w.Body.String() != want {
		t.Fatalf("got %q, want %q", w.Body, want)
	}
	if got := w.Header().Values("Content-Security-Policy"); len(got) != 1 || got[0] != "default-src 'self'" {
		t.Fatalf("the other app's policy became %q", got)
	}
	for name, r := range map[string]*http.Request{
		"browser":      request("GET", "/", from("Mozilla/5.0 (Linux; Android 16) Chrome/150.0")),
		"launcher API": request("GET", "/api/v1/identity", from(webView)),
		"opening":      request("POST", "/api/v1/apps/notes/open", from(webView)),
		"another host": request("GET", "/", func(r *http.Request) { from(webView)(r); r.Host = "evil.example" }),
	} {
		if w := send(handler, r); strings.Contains(w.Body.String(), "other app") {
			t.Errorf("%s was passed on", name)
		}
	}
	other.Close()
	if w := send(handler, request("GET", "/", from(webView))); w.Code != http.StatusBadGateway {
		t.Fatalf("a stopped app answered %d", w.Code)
	}
}

func TestChecksPassOn(t *testing.T) {
	for name, test := range map[string]struct {
		rule *PassOn
		ok   bool
	}{
		"none":       {nil, true},
		"complete":   {&PassOn{UserAgent: "; wv)", Port: 47831}, true},
		"everything": {&PassOn{Port: 47831}, false},
		"no port":    {&PassOn{UserAgent: "; wv)"}, false},
		"itself":     {&PassOn{UserAgent: "; wv)", Port: 21030}, false},
	} {
		config := defaultConfig(login)
		config.PassOn = test.rule
		if err := config.validate(); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestChecksTheLocalPort(t *testing.T) {
	portOf := func(server *httptest.Server) int { return server.Listener.Addr().(*net.TCPAddr).Port }
	_, _, handler := setup(t, notes)
	launcher, other := httptest.NewServer(handler), httptest.NewServer(http.NotFoundHandler())
	defer launcher.Close()
	if err := checkPort(portOf(launcher)); err != nil {
		t.Errorf("refused the running launcher: %v", err)
	}
	if err := checkPort(portOf(other)); err == nil {
		t.Error("accepted another program's port")
	}
	other.Close()
	if err := checkPort(portOf(other)); err != nil {
		t.Errorf("refused a free port: %v", err)
	}
}
