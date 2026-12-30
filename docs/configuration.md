# Configuration

The proxy is configured with environment variables. In the Helm chart they go under `app.env_vars`, and secrets under
`extraEnv`.

## Environment variables

A variable that is set but empty is treated as unset. An invalid value stops the start.

* `PORT` - specifies port, `1` to `65535`, default `9000`
* `DEBUG` - enables debug logging for any truthy value (`true`, `1`), default `false`
* `MANIFEST_CACHE_TTL` - for how long a prepared chart version is served before the next request for it prepares it again, the default value is `60` seconds. Must be at least `1`. If preparing it again fails with anything but 404, 410 or 403, the expired version is still served until the cleanup that runs every minute removes it, and the upstream is tried again after `INDEX_ERROR_CACHE_TTL` (on every request when that is `0`). If the upstream answers 404 or 410, or the proxy itself refuses the fetch (403), the expired version is no longer served and the client gets the error. A manifest digest resolves until that cleanup.
* `INDEX_CACHE_TTL` - for how long we store chart index file content, the default value is `14400` seconds (4h). Must be at least `1`.
* `INDEX_CACHE_SIZE_MIB` - size budget in MiB for cached index files. A parsed index is charged twice its YAML size, and one larger than the budget is charged the whole budget; the largest public index (bitnami, 27.5MB) takes about 55MiB. Indexes still in use by in-flight requests or being parsed are outside the budget, so it is not a hard memory limit. Default `128`, valid from 1 to 1048576.
* `INDEX_ERROR_CACHE_TTL` - for how long we do not try to obtain index files again if it's failed for some reason. Also how long a chart version that does not exist upstream (404 or 410), or that the proxy refuses to fetch (403, e.g. a non-https URL), is answered from memory. Other upstream failures are retried on the next request. `0` disables this caching, so every request retries the upstream. The default value is `30` seconds.
* `PREPARE_CONCURRENCY` - how many chart versions are downloaded and converted at once. Each holds an upstream connection while it runs. Requests for one version share one preparation. Default `4`.
* `USE_TLS` - enabled HTTP over TLS
* `CERT_FILE` - TLS certificate path when `USE_TLS` is set, default `certs/registry.pem`
* `KEY_FILE` - TLS private key path when `USE_TLS` is set, default `certs/registry-key.pem`
* `SHUTDOWN_TIMEOUT` - seconds to let in-flight requests finish after SIGTERM or SIGINT before the server closes them. Requests still running then are cut off and the process exits normally. Keep it below the pod's `terminationGracePeriodSeconds` (Kubernetes default 30). Default `25`.
* `REWRITE_DEPENDENCIES` - rewrites chart dependency repository URLs to point through the proxy. When enabled, dependencies like `https://charts.bitnami.com/bitnami` become `oci://<proxy-host>/charts.bitnami.com/bitnami`. Applies to every request. Requires `PROXY_HOST`; the proxy refuses to start without it. Default is `false`.
* `PROXY_HOST` - the proxy host used in rewritten dependency URLs, as a bare `host[:port]` such as `chartproxy.example.com`, without scheme, path or trailing slash. Required when `REWRITE_DEPENDENCIES` is `true`.
* `ALLOW_PRIVATE_NETWORKS` - allow upstream downloads from private, loopback, and link-local addresses. Off by default as an SSRF guard; enable only when proxying chart repositories on an internal network. Default is `false`.
* `REWRITE_IMAGES` - rewrites the registry of container images in chart `values.yaml` files and `images` annotations, see [Image rewriting](#image-rewriting). Requires `IMAGE_MIRRORS` or `HARBOR_URL`. Default is `false`.
* `IMAGE_MIRRORS` - static image mapping, comma-separated `<registry host>[/<repository prefix>]=<target>`, for example `quay.io=harbor.example.com/quay-proxy`. The longest matching prefix wins, also over a host mapped by Harbor; the target `-` excludes.
* `HARBOR_URL` - `https://host[:port]` (or `http://`) of a Harbor whose proxy cache projects are read as the image mapping. Requires `HARBOR_USERNAME` and `HARBOR_PASSWORD`; the proxy refuses to start without them. With `http://` the credentials are sent unencrypted.
* The other image rewriting settings (`REWRITE_IMPLICIT_REGISTRY`, `IMAGE_MAPPING_TTL`, `PREWARM_*`, `AUTO_PROVISION_*`) are listed in the [image proxying reference](image-proxying-reference.md#12-configuration-reference).
* `DIAG_ADDR` - address (e.g. `127.0.0.1:9001`) for a separate diagnostics listener serving `/debug/pprof/` and `/debug/vars` (expvar: Go memstats, index cache metrics, index parses, charts prepared, layers streamed). Unset by default, which disables the listener. Never expose it through the public ingress.

## Dependency URL rewriting

When a Helm chart has dependencies, those repository URLs are hardcoded in `Chart.yaml`. By default, even if you pull the parent chart through this proxy, Helm will fetch dependencies from their original public URLs.

With `REWRITE_DEPENDENCIES=true`, the proxy rewrites dependency URLs so all charts are also fetched through the proxy:

```yaml
# Original Chart.yaml dependency
dependencies:
  - name: redis
    repository: https://charts.bitnami.com/bitnami

# After rewriting (when PROXY_HOST=chartproxy.container-registry.com)
dependencies:
  - name: redis
    repository: oci://chartproxy.container-registry.com/charts.bitnami.com/bitnami
```

Rewriting is a process-wide setting. Prepared charts are cached and served to every client, so a request
cannot switch rewriting on or off, and the request `Host` header is never used in rewritten URLs.

The following URL types are NOT rewritten:
- `file://` - local file dependencies
- `@alias` or `alias:` - Helm repository aliases
- Empty URLs

> [!WARNING]
> Enabling `REWRITE_DEPENDENCIES` modifies the `Chart.yaml` inside the chart tarball, which will break Helm chart signature verification. If you rely on provenance files (`.prov`) or `helm verify`, do not use this feature.

## Image rewriting

With `REWRITE_IMAGES=true` the proxy rewrites the registry of the container images a chart references in its
`values.yaml` files and `images` annotations, so they are pulled through a Harbor proxy cache or another registry
mirror. The mapping comes from `IMAGE_MIRRORS` (for example `quay.io=harbor.example.com/quay-proxy`), from Harbor's
proxy cache projects (`HARBOR_URL`), or both. Like `REWRITE_DEPENDENCIES` it changes the chart digest. See the
[image proxying guide](image-proxying.md).
