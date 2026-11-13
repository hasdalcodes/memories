// Package e2e drives the real memories binary in headless Chromium.
//
// Run with: cd e2e && go test ./...   (go test -short skips it)
//
// The tests build ../cmd/memories, start it on a free port with a generated
// sample library, a tiny place list and a fake map source (all offline),
// then click through the app. Chromium is found on PATH (chrome, chromium,
// chromium-browser, google-chrome) or via MEMORIES_CHROME; without it the
// tests are skipped. On failure the work folder (server log, screenshot,
// browser console) is kept and its path printed; on success it is removed.
package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func findChrome() string {
	if p := os.Getenv("MEMORIES_CHROME"); p != "" {
		if _, err := os.Stat(p); err != nil {
			return ""
		}
		return p
	}
	for _, n := range []string{"chrome", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// buildServer compiles ../cmd/memories into dir (quick after the first
// time: Go caches the build).
func buildServer(dir string) (string, error) {
	bin := filepath.Join(dir, "memories")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/memories")
	cmd.Dir = ".."
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build: %v\n%s", err, out)
	}
	// The duplicate-finder plugin, built the same way (as scripts/build.sh does).
	plug := exec.Command("go", "build", "-buildmode=plugin", "-o", filepath.Join(dir, "plugins", "dupes.so"), "./plugins/dupes")
	plug.Dir = ".."
	if out, err := plug.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build plugin: %v\n%s", err, out)
	}
	return bin, nil
}

// env is one running server plus one browser tab.
type env struct {
	t     *testing.T
	dir   string // work folder, kept on failure
	base  string // http://127.0.0.1:port/
	lib   string // sample library folder
	ctx   context.Context
	mu    sync.Mutex
	logs  []string // browser console errors, exceptions, HTTP >= 400
	shots int

	bin, cfgPath string
	srv          *exec.Cmd
	logf         *os.File
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// start sets up everything; the returned env lives until the test ends.
func start(t *testing.T, setupLib func(dir string) error) *env {
	if testing.Short() {
		t.Skip("browser tests skipped in -short mode")
	}
	chrome := findChrome()
	if chrome == "" {
		t.Skip("Chromium not found (set MEMORIES_CHROME to its path)")
	}
	dir, err := os.MkdirTemp("", "memories-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, dir: dir}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept the work folder for debugging: %s (server.log, failure-*.png, console.log)", dir)
			return
		}
		os.RemoveAll(dir)
	})

	bin, err := buildServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	e.lib = filepath.Join(dir, "library")
	if err := setupLib(e.lib); err != nil {
		t.Fatal(err)
	}
	writePlaces(t, filepath.Join(dir, "data", "places.txt"))
	src := fakeBuildServer(t)
	port := freePort(t)
	cfg := fmt.Sprintf(`listen: 127.0.0.1:%d
data_dir: %[2]s/data
cache_dir: %[2]s/cache
geonames_file: %[2]s/data/places.txt
plugins_dir: %[2]s/plugins
allowed_roots: [%[3]q]
tiles:
  dir: %[2]s/tiles
  base_max_zoom: 3
  detail_max_zoom: 8
  builds_url: %[4]s/builds.json
  build_base_url: %[4]s/
`, port, dir, e.lib, src.URL)
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	logf, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	e.bin, e.cfgPath, e.logf = bin, cfgPath, logf
	e.base = fmt.Sprintf("http://127.0.0.1:%d/", port)
	t.Cleanup(func() { e.stopServer(); logf.Close() })
	if err := e.startServer(); err != nil {
		t.Fatal(err)
	}

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(chrome),
		chromedp.UserDataDir(filepath.Join(dir, "chrome-profile")),
		chromedp.WindowSize(1280, 900),
		// WebGL without a GPU, for MapLibre.
		chromedp.Flag("use-angle", "swiftshader"),
		chromedp.Flag("enable-unsafe-swiftshader", true),
		chromedp.Flag("ignore-gpu-blocklist", true),
		chromedp.ModifyCmdFunc(killWithParent),
	)
	if runtime.GOOS == "linux" && os.Getuid() == 0 {
		opts = append(opts, chromedp.NoSandbox)
	}
	actx, cancelA := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelC := chromedp.NewContext(actx, chromedp.WithErrorf(func(format string, args ...any) {
		// chromedp logs CDP events it doesn't model (newer Chromium); not our problem.
		if msg := fmt.Sprintf(format, args...); !strings.Contains(msg, "unhandled") {
			t.Logf("chromedp: %s", msg)
		}
	}))
	t.Cleanup(func() { cancelC(); cancelA() })
	chromedp.ListenTarget(ctx, func(ev any) {
		switch ev := ev.(type) {
		case *cdpruntime.EventExceptionThrown:
			d := ev.ExceptionDetails
			msg := d.Text
			if d.Exception != nil {
				msg += " " + d.Exception.Description
			}
			e.log("exception: " + msg)
		case *cdpruntime.EventConsoleAPICalled:
			if ev.Type == cdpruntime.APITypeError {
				var parts []string
				for _, a := range ev.Args {
					if a.Value != nil {
						parts = append(parts, string(a.Value))
					} else {
						parts = append(parts, a.Description)
					}
				}
				e.log("console.error: " + strings.Join(parts, " "))
			}
		case *network.EventResponseReceived:
			if ev.Response.Status >= 400 {
				e.log(fmt.Sprintf("HTTP %d %s", int(ev.Response.Status), ev.Response.URL))
			}
		}
	})
	if err := chromedp.Run(ctx, network.Enable()); err != nil {
		t.Fatalf("start Chromium (%s): %v", chrome, err)
	}
	e.ctx = ctx
	return e
}

func (e *env) log(s string) {
	e.mu.Lock()
	e.logs = append(e.logs, s)
	e.mu.Unlock()
}

// problems returns logged exceptions, console errors and server errors
// (HTTP >= 500). 4xx responses are expected (e.g. "not logged in" probes).
func (e *env) problems(from int) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, l := range e.logs[from:] {
		if strings.HasPrefix(l, "exception:") || strings.HasPrefix(l, "console.error:") || strings.HasPrefix(l, "HTTP 5") {
			out = append(out, l)
		}
	}
	return out
}

// capture saves a screenshot and the console log after a failed step.
func (e *env) capture(name string) {
	e.shots++
	var png []byte
	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.CaptureScreenshot(&png)); err == nil {
		os.WriteFile(filepath.Join(e.dir, fmt.Sprintf("failure-%d-%s.png", e.shots, safeName(name))), png, 0o644)
	}
	e.mu.Lock()
	os.WriteFile(filepath.Join(e.dir, "console.log"), []byte(strings.Join(e.logs, "\n")+"\n"), 0o644)
	e.mu.Unlock()
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

// step runs fn as a subtest; on failure it captures the page and reports
// false so the caller stops (later steps depend on earlier ones).
func (e *env) step(name string, fn func(s *stepT)) bool {
	return e.t.Run(name, func(t *testing.T) {
		e.mu.Lock()
		from := len(e.logs)
		e.mu.Unlock()
		s := &stepT{T: t, e: e}
		defer func() {
			if t.Failed() {
				e.capture(name)
				if p := e.problems(from); len(p) > 0 {
					t.Logf("browser problems during this step:\n  %s", strings.Join(p, "\n  "))
				}
			}
		}()
		fn(s)
		if p := e.problems(from); len(p) > 0 {
			t.Errorf("browser reported problems:\n  %s", strings.Join(p, "\n  "))
		}
	})
}

// stepT wraps testing.T with browser helpers that fail the step.
type stepT struct {
	*testing.T
	e *env
}

func (s *stepT) run(what string, actions ...chromedp.Action) {
	s.Helper()
	ctx, cancel := context.WithTimeout(s.e.ctx, 30*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, actions...); err != nil {
		s.Fatalf("%s: %v", what, err)
	}
}

func (s *stepT) open(hash string) {
	s.Helper()
	s.run("open "+hash, chromedp.Navigate(s.e.base+hash))
}

// eval runs a JS expression (promises are awaited) into res (may be nil).
func (s *stepT) eval(expr string, res any) {
	s.Helper()
	if res == nil { // don't serialize whatever the expression returns
		expr = `Promise.resolve(` + expr + `).then(() => true)`
		res = new(bool)
	}
	ctx, cancel := context.WithTimeout(s.e.ctx, 30*time.Second)
	defer cancel()
	err := chromedp.Run(ctx, chromedp.Evaluate(expr, res, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
		return p.WithAwaitPromise(true)
	}))
	if err != nil {
		s.Fatalf("eval %s: %v", expr, err)
	}
}

func (s *stepT) str(expr string) string {
	s.Helper()
	var v string
	s.eval(expr, &v)
	return v
}

func (s *stepT) num(expr string) int {
	s.Helper()
	var v float64
	s.eval(expr, &v)
	return int(v)
}

// wait polls a JS boolean expression until it is true.
func (s *stepT) wait(what, expr string, timeout time.Duration) {
	s.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var ok bool
		ctx, cancel := context.WithTimeout(s.e.ctx, 10*time.Second)
		err := chromedp.Run(ctx, chromedp.Evaluate(`!!(`+expr+`)`, &ok))
		cancel()
		if err == nil && ok {
			return
		}
		if time.Now().After(deadline) {
			s.Fatalf("timed out after %s waiting for %s (%s)", timeout, what, expr)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// click clicks the first element matching sel whose text contains text.
func (s *stepT) click(sel, text string) {
	s.Helper()
	var ok bool
	s.eval(fmt.Sprintf(`(() => { const b = [...document.querySelectorAll(%q)].find(b => b.textContent.includes(%q));
	  if (!b) return false; b.scrollIntoView({block: 'center'}); b.click(); return true })()`, sel, text), &ok)
	if !ok {
		s.Fatalf("no %s containing %q", sel, text)
	}
}

// confirm presses the primary button of the open dialog.
func (s *stepT) confirm() {
	s.Helper()
	s.wait("a dialog", `document.querySelector('dialog[open] button.primary, dialog[open] button.danger')`, 5*time.Second)
	s.eval(`document.querySelector('dialog[open] button.primary, dialog[open] button.danger').click()`, nil)
	s.wait("the dialog to close", `!document.querySelector('dialog[open]')`, 5*time.Second)
}

// toast waits for a toast containing text.
func (s *stepT) toast(text string, timeout time.Duration) {
	s.Helper()
	s.wait("toast "+text, fmt.Sprintf(`document.querySelector('#toast.show')?.textContent.includes(%q)`, text), timeout)
}

// shot saves a screenshot for a person to look at when MEMORIES_E2E_SHOTS
// names a folder (it does nothing otherwise).
func (s *stepT) shot(name string) {
	dir := os.Getenv("MEMORIES_E2E_SHOTS")
	if dir == "" {
		return
	}
	var png []byte
	if err := chromedp.Run(s.e.ctx, chromedp.CaptureScreenshot(&png)); err == nil {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, safeName(name)+".png"), png, 0o644)
	}
}

// startServer runs the server binary and waits until it answers.
func (e *env) startServer() error {
	srv := exec.Command(e.bin, "-config", e.cfgPath)
	srv.Stdout, srv.Stderr = e.logf, e.logf
	killWithParent(srv)
	if err := srv.Start(); err != nil {
		return err
	}
	e.srv = srv
	deadline := time.Now().Add(30 * time.Second)
	for {
		res, err := http.Get(e.base)
		if err == nil {
			res.Body.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("server did not start: %v (see %s/server.log)", err, e.dir)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// stopServer interrupts the server and waits for it to exit.
func (e *env) stopServer() {
	if e.srv == nil {
		return
	}
	e.srv.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() { e.srv.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		e.srv.Process.Kill()
		<-done
	}
	e.srv = nil
}

// restartServer stops and starts the server (same data, same port).
func (s *stepT) restartServer() {
	s.Helper()
	s.e.stopServer()
	if err := s.e.startServer(); err != nil {
		s.Fatal(err)
	}
}
