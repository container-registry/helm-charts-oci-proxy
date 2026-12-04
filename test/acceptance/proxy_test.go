//go:build acceptance

package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// proxyProc is the proxy binary running as a subprocess, configured only
// through its environment, as with the guide's docker run.
type proxyProc struct {
	cmd      *exec.Cmd
	addr     string
	diagAddr string
	env      map[string]string
	out      *lockedBuffer
	done     chan struct{}
	exitCode int
	ready    bool
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// harnessEnv is what every proxy start gets before the scenario's settings:
// a free port, diagnostics, the CONNECT proxy and trust for the test CA.
func (w *world) harnessEnv() (map[string]string, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	diag, err := freePort()
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"PATH":                   os.Getenv("PATH"),
		"HOME":                   w.dir,
		"PORT":                   strconv.Itoa(port),
		"DIAG_ADDR":              fmt.Sprintf("127.0.0.1:%d", diag),
		"ALLOW_PRIVATE_NETWORKS": "true",
		"HTTPS_PROXY":            w.connect.URL(),
		"ACCEPTANCE_CA_FILE":     suite.ca.pemFile,
		"SSL_CERT_FILE":          suite.ca.pemFile,
	}
	if w.network() {
		env["ACCEPTANCE_SYSTEM_ROOTS"] = "true"
	}
	return env, nil
}

func (w *world) startProxy(settings map[string]string) error {
	w.stopProxy()
	env, err := w.harnessEnv()
	if err != nil {
		return err
	}
	for k, v := range settings {
		env[k] = w.expand(v)
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	list := make([]string, 0, len(env))
	for _, k := range keys {
		list = append(list, k+"="+env[k])
	}
	p := &proxyProc{
		addr:     "127.0.0.1:" + env["PORT"],
		diagAddr: env["DIAG_ADDR"],
		env:      settings,
		out:      &lockedBuffer{},
		done:     make(chan struct{}),
	}
	p.cmd = exec.Command(suite.proxyBin, "registry", "serve")
	p.cmd.Env = list
	p.cmd.Dir = w.dir
	p.cmd.Stdout = p.out
	p.cmd.Stderr = p.out
	if err := p.cmd.Start(); err != nil {
		return err
	}
	go func() {
		err := p.cmd.Wait()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			p.exitCode = ee.ExitCode()
		}
		close(p.done)
	}()
	w.proxy = p
	return nil
}

func (w *world) stopProxy() {
	p := w.proxy
	if p == nil {
		return
	}
	w.logs = append(w.logs, p.out.String())
	select {
	case <-p.done:
	default:
		p.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(10 * time.Second):
			p.cmd.Process.Kill()
			<-p.done
		}
	}
	w.proxy = nil
}

// maxBindRetries bounds restarts after a lost port race: freePort closes its
// listener before the proxy binds, so another process can take the port.
const maxBindRetries = 5

func lostPortRace(p *proxyProc) bool {
	return strings.Contains(p.out.String(), "address already in use")
}

// proxyReady waits until the proxy answers /v2/, or fails with its log when it
// exited instead. A proxy that lost the race for its port is started again on
// new ports.
func (w *world) proxyReady() error {
	p := w.proxy
	if p == nil {
		return errors.New("the proxy was not started")
	}
	if p.ready {
		return nil
	}
	deadline := time.Now().Add(30 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for retries := 0; time.Now().Before(deadline); {
		select {
		case <-p.done:
			if lostPortRace(p) && retries < maxBindRetries {
				retries++
				if err := w.startProxy(p.env); err != nil {
					return err
				}
				p = w.proxy
				continue
			}
			return fmt.Errorf("the proxy exited with status %d:\n%s", p.exitCode, p.out.String())
		default:
		}
		resp, err := client.Get("http://" + p.addr + "/v2/")
		if err == nil {
			resp.Body.Close()
			p.ready = true
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the proxy did not answer on %s within 30s:\n%s", p.addr, p.out.String())
}

// proxyExits waits for the proxy to stop on its own. A proxy that serves
// instead is the failure the configuration scenarios look for.
func (w *world) proxyExits(timeout time.Duration) error {
	p := w.proxy
	if p == nil {
		return errors.New("the proxy was not started")
	}
	select {
	case <-p.done:
		if lostPortRace(p) {
			return fmt.Errorf("the proxy lost the race for its port, not the failure this scenario expects:\n%s", p.out.String())
		}
		if p.exitCode == 0 {
			return fmt.Errorf("the proxy exited with status 0, want non-zero:\n%s", p.out.String())
		}
		return nil
	case <-time.After(timeout):
	}
	state := "is still running"
	if c, err := net.DialTimeout("tcp", p.addr, time.Second); err == nil {
		c.Close()
		state = "started and is serving on " + p.addr
	}
	return fmt.Errorf("the proxy %s; want an exit with a non-zero status. Log:\n%s", state, p.out.String())
}

func (w *world) proxyLog() string {
	if w.proxy == nil {
		return strings.Join(w.logs, "")
	}
	return w.proxy.out.String()
}

// counters reads /debug/vars from DIAG_ADDR.
func (w *world) counters() (map[string]json.RawMessage, error) {
	if err := w.proxyReady(); err != nil {
		return nil, err
	}
	resp, err := http.Get("http://" + w.proxy.diagAddr + "/debug/vars")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	vars := map[string]json.RawMessage{}
	return vars, json.Unmarshal(b, &vars)
}

func (w *world) counter(name string) (int64, error) {
	vars, err := w.counters()
	if err != nil {
		return 0, err
	}
	raw, ok := vars[name]
	if !ok {
		return 0, fmt.Errorf("counter %q is not published on /debug/vars", name)
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, fmt.Errorf("counter %q is %s, not an integer", name, raw)
	}
	return n, nil
}
