package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/harbor"
	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/container-registry/helm-charts-oci-proxy/internal/manifest"
	"github.com/container-registry/helm-charts-oci-proxy/internal/prewarm"
	"github.com/google/go-containerregistry/pkg/authn"
)

// maxPrewarmConcurrency keeps a typo from opening thousands of connections.
const maxPrewarmConcurrency = 256

type imageConfig struct {
	rewrite            bool
	mirrors            *images.Mapping
	harborURL          string
	harborUser         string
	harborPassword     string
	implicit           bool
	mappingTTL         time.Duration
	prewarm            bool
	prewarmBlobs       bool
	prewarmConcurrency int
	prewarmReference   prewarm.Reference
	prewarmPlatforms   []prewarm.Platform
	skipDisabled       bool
	autoProvision      bool
	provisionHosts     []string
	// allowPrivate is ALLOW_PRIVATE_NETWORKS.
	allowPrivate bool
}

// readImageConfig reads the image rewriting settings. They are validated even
// with REWRITE_IMAGES=false, so a typo never waits for the day it is enabled.
func readImageConfig(r *envReader) imageConfig {
	c := imageConfig{
		rewrite:            r.bool("REWRITE_IMAGES", false),
		harborURL:          r.str("HARBOR_URL", ""),
		harborUser:         r.str("HARBOR_USERNAME", ""),
		harborPassword:     r.str("HARBOR_PASSWORD", ""),
		implicit:           r.bool("REWRITE_IMPLICIT_REGISTRY", true),
		mappingTTL:         r.seconds("IMAGE_MAPPING_TTL", 300, 1),
		prewarm:            r.bool("PREWARM_IMAGES", false),
		prewarmBlobs:       r.bool("PREWARM_BLOBS", false),
		prewarmConcurrency: r.int("PREWARM_CONCURRENCY", 4, 1, maxPrewarmConcurrency),
		skipDisabled:       r.bool("PREWARM_SKIP_DISABLED", false),
		autoProvision:      r.bool("AUTO_PROVISION_PROXY_CACHE", false),
	}
	ref, rerr := prewarm.ParseReference(r.str("PREWARM_REFERENCE", string(prewarm.ReferenceDigest)))
	if rerr != nil {
		r.add(fmt.Errorf("PREWARM_REFERENCE %w", rerr))
	}
	c.prewarmReference = ref
	platforms, perr := prewarm.ParsePlatforms(r.str("PREWARM_PLATFORMS", ""))
	if perr != nil {
		r.add(fmt.Errorf("PREWARM_PLATFORMS %w", perr))
	}
	c.prewarmPlatforms = platforms
	mirrors, err := images.ParseMirrors(r.str("IMAGE_MIRRORS", ""))
	r.add(err)
	c.mirrors = mirrors
	hosts, herr := harbor.ParseHostPatterns(r.str("AUTO_PROVISION_HOSTS", ""))
	r.add(herr)
	c.provisionHosts = hosts
	if c.harborURL != "" {
		if _, err := harbor.ParseURL(c.harborURL); err != nil {
			r.add(err)
		}
		if c.harborUser == "" || c.harborPassword == "" {
			r.add(errors.New("HARBOR_URL requires HARBOR_USERNAME and HARBOR_PASSWORD"))
		}
	}
	if c.rewrite && c.harborURL == "" && mirrors.Len() == 0 && err == nil {
		r.add(errors.New("REWRITE_IMAGES=true requires a mapping source: IMAGE_MIRRORS or HARBOR_URL"))
	}
	if c.autoProvision && (c.harborURL == "" || c.harborUser == "" || c.harborPassword == "") {
		r.add(errors.New("AUTO_PROVISION_PROXY_CACHE=true requires HARBOR_URL, HARBOR_USERNAME and HARBOR_PASSWORD of a Harbor administrator"))
	}
	// Hosts come from chart values anyone can publish, so the operator names
	// the ones Harbor may be pointed at.
	if c.autoProvision && len(hosts) == 0 && herr == nil {
		r.add(errors.New("AUTO_PROVISION_PROXY_CACHE=true requires AUTO_PROVISION_HOSTS, the upstream hosts it may create proxy caches for, such as quay.io,*.gcr.io"))
	}
	return c
}

// build returns the manifest configuration of image rewriting, nil when it is
// off. Pre-warming and provisioning run until ctx ends.
func (c imageConfig) build(ctx context.Context, log harbor.Logger) (*manifest.ImageConfig, error) {
	if !c.rewrite {
		return nil, nil
	}
	ic := &manifest.ImageConfig{Implicit: c.implicit}
	sources := images.Merged{images.Static{M: c.mirrors}}
	var hc *harbor.Client
	var hs *harbor.Source
	if c.harborURL != "" {
		var err error
		if hc, err = harbor.NewClient(c.harborURL, c.harborUser, c.harborPassword); err != nil {
			return nil, err
		}
		hs = harbor.NewSource(hc, c.mappingTTL, log)
		sources = append(sources, hs)
	}
	ic.Source = sources
	if c.prewarm {
		ic.Prewarm = prewarm.New(ctx, prewarm.Config{
			Concurrency: c.prewarmConcurrency, Blobs: c.prewarmBlobs, Reference: c.prewarmReference, Platforms: c.prewarmPlatforms, SkipDisabled: c.skipDisabled, Log: log,
			Registry: registryAccess(hc),
		})
	}
	if c.autoProvision {
		var targets []string
		for _, r := range c.mirrors.Rules() {
			if host, _, _ := strings.Cut(r.Target, "/"); host != "" {
				targets = append(targets, host)
			}
		}
		ic.Provision = harbor.NewProvisioner(ctx, hc, hs, harbor.ProvisionConfig{Allow: c.provisionHosts, AllowPrivate: c.allowPrivate, Targets: targets}, log)
	}
	return ic, nil
}

// registryAccess gives pre-warm requests to the Harbor host its credentials,
// and every other target anonymous access. A static target may spell the
// Harbor host with another case or with its default port.
func registryAccess(hc *harbor.Client) func(host string) (authn.Authenticator, bool) {
	return func(host string) (authn.Authenticator, bool) {
		if hc != nil && authority(host, hc.Insecure()) == authority(hc.Host(), hc.Insecure()) {
			user, pass := hc.Credentials()
			return &authn.Basic{Username: user, Password: pass}, hc.Insecure()
		}
		return authn.Anonymous, false
	}
}

func authority(host string, insecure bool) string {
	host = strings.ToLower(host)
	def := ":443"
	if insecure {
		def = ":80"
	}
	return strings.TrimSuffix(host, def)
}
