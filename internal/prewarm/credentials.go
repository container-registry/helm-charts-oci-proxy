package prewarm

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
)

// sameHostTransport sends credentials to host only, and only over TLS or to
// this machine. The registry client by itself sends them to any token service
// the registry names, and falls back to plain HTTP on private addresses.
type sameHostTransport struct {
	host string
	next http.RoundTripper
}

func (t sameHostTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.trusted(r.URL) {
		return t.next.RoundTrip(r)
	}
	// The body of a token request may carry a refresh token.
	readOnly := r.Method == "" || r.Method == http.MethodGet || r.Method == http.MethodHead
	authorized := r.Header.Get("Authorization") != ""
	switch {
	case !readOnly || authorized && r.Response == nil:
		return nil, fmt.Errorf("the credentials of %s are not sent to %s://%s", t.host, r.URL.Scheme, r.URL.Host)
	case authorized:
		r = r.Clone(r.Context())
		r.Header.Del("Authorization")
	}
	return t.next.RoundTrip(r)
}

func (t sameHostTransport) trusted(u *url.URL) bool {
	if u.Scheme != "https" && !loopback(u.Hostname()) {
		return false
	}
	return withoutDefaultPort(u.Host) == withoutDefaultPort(t.host)
}

func withoutDefaultPort(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ":443")
}

func loopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// redact removes the credentials of auth from s, which may quote an answer
// of the registry.
func redact(s string, auth authn.Authenticator) string {
	b, ok := auth.(*authn.Basic)
	if !ok || b.Password == "" {
		return s
	}
	return strings.NewReplacer(
		base64.StdEncoding.EncodeToString([]byte(b.Username+":"+b.Password)), "[redacted]",
		b.Password, "[redacted]",
	).Replace(s)
}
