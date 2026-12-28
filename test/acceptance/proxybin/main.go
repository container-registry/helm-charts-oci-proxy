//go:build acceptance

// Command proxybin is the proxy's main with one addition: it trusts the
// acceptance test CA. macOS ignores SSL_CERT_FILE (crypto/x509 reads it only on
// other Unix systems), so the hermetic TLS upstreams need the CA added in
// process. Everything else is the unchanged cobra command of the real binary.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/container-registry/helm-charts-oci-proxy/cmd"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func main() {
	if file := os.Getenv("ACCEPTANCE_CA_FILE"); file != "" {
		if err := trust(file, os.Getenv("ACCEPTANCE_SYSTEM_ROOTS") == "true"); err != nil {
			fmt.Fprintln(os.Stderr, "acceptance CA:", err)
			os.Exit(3)
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := cmd.Root.ExecuteContext(ctx); err != nil {
		cancel()
		os.Exit(1)
	}
}

// trust installs the roots on the transports the proxy may clone: the standard
// library default and go-containerregistry's, which is a separate value.
func trust(file string, withSystem bool) error {
	pem, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if withSystem {
		if pool, err = x509.SystemCertPool(); err != nil {
			return err
		}
	}
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("no certificate in %s", file)
	}
	for _, rt := range []http.RoundTripper{http.DefaultTransport, remote.DefaultTransport} {
		if t, ok := rt.(*http.Transport); ok {
			t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		}
	}
	return nil
}
