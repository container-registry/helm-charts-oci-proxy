package prewarm

import (
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/google/go-containerregistry/pkg/authn"
)

const secret = "s3cret-Pa55"

var secretBasic = base64.StdEncoding.EncodeToString([]byte("puller:" + secret))

// withCredentials is the access of a private mirror at host.
func withCredentials(host string) func(string) Access {
	return func(h string) Access {
		if h != host {
			return Access{Auth: authn.Anonymous}
		}
		return Access{Auth: &authn.Basic{Username: "puller", Password: secret}, SameHost: true}
	}
}

// listener is a second server that records what reaches it.
type listener struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (l *listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	l.reqs = append(l.reqs, r)
	l.mu.Unlock()
	_, _ = fmt.Fprint(w, `{"token":"t"}`)
}

func (l *listener) seen() (n int, authorized bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.reqs {
		authorized = authorized || r.Header.Get("Authorization") != ""
	}
	return len(l.reqs), authorized
}

func TestPrewarmCredentials_Basic(t *testing.T) {
	reg, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:1", 1)
	reg.user = "puller"
	reg.reset()
	cfg := Config{Registry: withCredentials(host), Log: log.New(io.Discard, "", 0)}
	if warmWith(t, cfg, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Fatal("pre-warming failed")
	}
	if want := "Basic " + secretBasic; len(reg.auths) == 0 || reg.auths[0] != want {
		t.Errorf("Authorization %q", reg.auths)
	}
}

func tokenChallenge(realm string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			return false
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service="x"`, realm))
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
}

func TestPrewarmCredentials_TokenServiceOnTheSameHost(t *testing.T) {
	var got string
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	reg, seedHost := newTestRegistry(t)
	seedImage(t, seedHost+"/proxy/app:1", 1)
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = fmt.Fprint(w, `{"token":"t"}`)
	})
	challenge := tokenChallenge(srv.URL + "/token")
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !challenge(w, r) {
			reg.ServeHTTP(w, r)
		}
	})
	if warmWith(t, Config{Registry: withCredentials(host), Log: log.New(io.Discard, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Error("pre-warming failed")
	}
	if got != "Basic "+secretBasic {
		t.Errorf("token request with %q", got)
	}
}

func TestPrewarmCredentials_NotSentToAnotherTokenService(t *testing.T) {
	other := &listener{}
	osrv := httptest.NewServer(other)
	defer osrv.Close()
	challenge := tokenChallenge(strings.Replace(osrv.URL, "127.0.0.1", "localhost", 1) + "/token")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { challenge(w, r) }))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	var out strings.Builder
	if !warmWith(t, Config{Registry: withCredentials(host), Log: log.New(&out, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Error("pre-warming succeeded")
	}
	if n, _ := other.seen(); n != 0 {
		t.Errorf("the other host got %d requests", n)
	}
	if !strings.Contains(out.String(), "localhost") || strings.Contains(out.String(), secret) || strings.Contains(out.String(), secretBasic) {
		t.Errorf("log %q", out.String())
	}
}

// http.Client keeps the Authorization header on a redirect to another port of
// the host or to a subdomain.
func TestPrewarmCredentials_NotSentToARedirectTarget(t *testing.T) {
	reg, seedHost := newTestRegistry(t)
	seedImage(t, seedHost+"/proxy/app:1", 1)
	reg.reset()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "puller" || p != secret {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v2/" {
			return
		}
		http.Redirect(w, r, "http://"+seedHost+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	if warmWith(t, Config{Blobs: true, Registry: withCredentials(host), Log: log.New(io.Discard, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Error("pre-warming through a redirect failed")
	}
	if len(reg.auths) < 3 {
		t.Fatalf("redirect target got %v", reg.reqs)
	}
	for i, a := range reg.auths {
		if a != "" {
			t.Errorf("%s carried Authorization %q", reg.reqs[i], a)
		}
	}
}

// A registry that echoes the request in its error message.
func TestPrewarmCredentials_NotLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, p, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, "denied: %s %s", r.Header.Get("Authorization"), p)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	var out strings.Builder
	if !warmWith(t, Config{Registry: withCredentials(host), Log: log.New(&out, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Error("pre-warming succeeded")
	}
	if !strings.Contains(out.String(), "denied") || strings.Contains(out.String(), secret) || strings.Contains(out.String(), secretBasic) {
		t.Errorf("log %q", out.String())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSameHostTransport(t *testing.T) {
	for _, tc := range []struct {
		name, host, method, url string
		redirect, noAuth        bool
		sent, authorized        bool
	}{
		{name: "same host", host: "r.example.com", url: "https://r.example.com/v2/", sent: true, authorized: true},
		{name: "default port", host: "r.example.com:443", url: "https://R.example.com/v2/", sent: true, authorized: true},
		{name: "other port", host: "r.example.com", url: "https://r.example.com:8443/token"},
		{name: "subdomain", host: "r.example.com", url: "https://auth.r.example.com/token"},
		{name: "plain http", host: "r.example.com", url: "http://r.example.com/v2/"},
		{name: "plain http on a private address", host: "10.0.0.1:5000", url: "http://10.0.0.1:5000/v2/"},
		{name: "plain http on loopback", host: "localhost:5000", url: "http://localhost:5000/v2/", sent: true, authorized: true},
		{name: "redirect", host: "r.example.com", url: "https://cdn.example.com/b", redirect: true, sent: true},
		{name: "redirect to plain http", host: "r.example.com", url: "http://r.example.com/b", redirect: true, sent: true},
		{name: "no credentials", host: "r.example.com", url: "https://auth.example.com/token", noAuth: true, sent: true},
		// The body of an OAuth request carries a refresh token.
		{name: "POST elsewhere", host: "r.example.com", method: "POST", url: "https://auth.example.com/token", redirect: true, noAuth: true},
	} {
		sent, authorized := false, false
		tr := sameHostTransport{host: tc.host, next: roundTrip(func(r *http.Request) (*http.Response, error) {
			sent, authorized = true, r.Header.Get("Authorization") != ""
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})}
		req := httptest.NewRequest(tc.method, tc.url, nil)
		if !tc.noAuth {
			req.Header.Set("Authorization", "Basic x")
		}
		if tc.redirect {
			req.Response = &http.Response{}
		}
		_, err := tr.RoundTrip(req)
		if sent != tc.sent || authorized != tc.authorized || (err == nil) != tc.sent {
			t.Errorf("%s: sent %v, authorized %v, %v", tc.name, sent, authorized, err)
		}
		if tc.redirect && !tc.noAuth && req.Header.Get("Authorization") == "" {
			t.Errorf("%s: the caller's request was changed", tc.name)
		}
	}
}
