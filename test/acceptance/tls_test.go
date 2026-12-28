//go:build acceptance

package acceptance

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Upstream hosts the hermetic harness serves itself. The proxy reaches them
// through HTTPS_PROXY, so the scenarios use the host names of the user guide.
const (
	hostJetstack = "charts.jetstack.io"
	hostCharts   = "charts.example.com"
	hostHarbor   = "harbor.example.com"
	hostMirror   = "mirror.example.com"
)

type testCA struct {
	pemFile string
	pool    *x509.CertPool
	server  *tls.Config
}

func newTestCA(dir string) (*testCA, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "chartproxy acceptance CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	names := []string{hostJetstack, hostCharts, hostHarbor, hostMirror, "localhost"}
	ips := []net.IP{net.IPv4(127, 0, 0, 1)}
	if u, err := url.Parse(os.Getenv("ACCEPTANCE_HARBOR_URL")); err == nil && u.Hostname() != "" {
		if ip := net.ParseIP(u.Hostname()); ip != nil {
			ips = append(ips, ip)
		} else {
			names = append(names, u.Hostname())
		}
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "chartproxy acceptance upstreams"},
		DNSNames:     names,
		IPAddresses:  ips,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(48 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644); err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return &testCA{
		pemFile: file,
		pool:    pool,
		server: &tls.Config{Certificates: []tls.Certificate{{
			Certificate: [][]byte{leafDER, caDER},
			PrivateKey:  leafKey,
		}}},
	}, nil
}

func startTLSServer(h http.Handler) *httptest.Server {
	s := httptest.NewUnstartedServer(h)
	s.TLS = suite.ca.server.Clone()
	s.StartTLS()
	return s
}

// connectProxy is the HTTPS_PROXY of one scenario. It tunnels CONNECT requests
// for the harness hosts to local test servers and, only in scenarios tagged
// @network or @harbor, everything else to the real host.
type connectProxy struct {
	srv *http.Server
	ln  net.Listener

	mu          sync.Mutex
	routes      map[string]string
	passthrough bool
}

func newConnectProxy() (*connectProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &connectProxy{ln: ln, routes: map[string]string{}}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second}
	go p.srv.Serve(ln)
	return p, nil
}

func (p *connectProxy) URL() string { return "http://" + p.ln.Addr().String() }

func (p *connectProxy) route(host string, s *httptest.Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "443")
	}
	p.routes[host] = s.Listener.Addr().String()
}

func (p *connectProxy) close() { p.srv.Close() }

func (p *connectProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	p.mu.Lock()
	addr, ok := p.routes[r.Host]
	if !ok && p.passthrough {
		addr, ok = r.Host, true
	}
	p.mu.Unlock()
	if !ok {
		http.Error(w, fmt.Sprintf("hermetic scenario: no route to %s (tag the scenario @network)", r.Host), http.StatusBadGateway)
		return
	}
	dst, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	src, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		dst.Close()
		return
	}
	if _, err := src.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		src.Close()
		dst.Close()
		return
	}
	pipe(src, buf, dst)
}

func pipe(src net.Conn, buf *bufio.ReadWriter, dst net.Conn) {
	var once sync.Once
	closeBoth := func() { once.Do(func() { src.Close(); dst.Close() }) }
	go func() {
		io.Copy(dst, buf)
		closeBoth()
	}()
	io.Copy(src, dst)
	closeBoth()
}

// upstreamClient is how the test itself reaches the upstream hosts: through
// the same CONNECT proxy and with the same trust as the proxy under test.
// Keep-alives are off: closing the CONNECT proxy does not close the tunnels
// it hijacked, so idle connections would pile up over the scenarios.
func (w *world) upstreamClient() *http.Client {
	proxyURL, _ := url.Parse(w.connect.URL())
	pool := suite.ca.pool
	if w.network() {
		if sys, err := x509.SystemCertPool(); err == nil {
			sys.AppendCertsFromPEM(mustRead(suite.ca.pemFile))
			pool = sys
		}
	}
	return &http.Client{
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(proxyURL),
			TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DisableKeepAlives: true,
		},
	}
}

func mustRead(file string) []byte {
	b, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	return b
}
