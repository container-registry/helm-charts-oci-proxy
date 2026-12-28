# Acceptance specs: image proxying

Executable specification of [docs/image-proxying.md](../../docs/image-proxying.md), written with
[godog](https://github.com/cucumber/godog). One feature file per guide chapter with a testable outcome,
in `features/`, named after the chapter; see [Status](#status).

## Running

```bash
task app:acceptance                                   # hermetic scenarios only (default)
go test -tags acceptance ./test/acceptance/...        # same, without Task
go test -tags acceptance ./test/acceptance/ -godog.tags='@network && ~@harbor'
go test -tags acceptance ./test/acceptance/ -godog.format=progress -godog.paths=features/05_bitnami_images_annotation_guard.feature
ACCEPTANCE_TAGS='@harbor' go test -tags acceptance ./test/acceptance/
```

The files carry the `acceptance` build tag, like the existing `integration` tag, so `go test ./...`
(`task app:test`) does not run it. CI runs the hermetic scenarios in `acceptance.yml`. godog runs in strict mode: undefined
or pending steps fail. Tags come from `-godog.tags`, else `ACCEPTANCE_TAGS`, else
`~@network && ~@harbor`. `task app:acceptance` always passes `-godog.tags`, so with Task set `TAGS=...`
instead of `ACCEPTANCE_TAGS`. `ACCEPTANCE_KEEP=1` keeps the scratch directories.

## Tags

| Tag | Meaning |
|---|---|
| none | hermetic; runs everywhere, no network |
| `@network` | real upstreams, for example cert-manager 1.17.1 from `charts.jetstack.io` (exact line numbers of chapter 6) |
| `@harbor` | a real Harbor instead of the fake; needs `ACCEPTANCE_HARBOR_URL`, `ACCEPTANCE_HARBOR_ADMIN_USERNAME`, `ACCEPTANCE_HARBOR_ADMIN_PASSWORD`, `ACCEPTANCE_HARBOR_ROBOT_NAME`, `ACCEPTANCE_HARBOR_ROBOT_SECRET` (system robot with `project:list`, `registry:list`, and `repository:pull` on all projects for the pre-warm scenario; any robot name prefix). Steps that arrange state only a fake allows fail with a clear error there. The instance can be shared: existing proxy caches are hidden from the scenario (`sharedHarbor`), and only the projects and registry endpoints it created are deleted afterwards. A failed cleanup fails the scenario. Two runs at the same time collide on the names `quay-proxy` and `proxy-quay-io`. |

## Harness

- **Proxy under test.** `TestMain` builds `proxybin` once (`go build`) and every scenario starts it as a
  subprocess with its own environment and free port, as the guide's `docker run -e` does. `proxybin` is
  the real cobra command plus the test CA in the trusted roots, because macOS ignores `SSL_CERT_FILE`.
  `DIAG_ADDR` is always set so counters can be read from `/debug/vars`.
- **Guide host names.** Each scenario has a CONNECT proxy passed as `HTTPS_PROXY`
  (`ALLOW_PRIVATE_NETWORKS=true`). It routes `charts.jetstack.io`, `charts.example.com`,
  `harbor.example.com` and `mirror.example.com` to local TLS servers signed by a per-run CA, so features
  use the guide's names and values. Hosts without a route are refused unless the scenario is tagged
  `@network` or `@harbor`.
- **Chart repositories.** Fixture charts in `testdata/charts` are packaged at test time (fixed mtimes,
  `Chart.yaml` first) and served with generated `index.yaml` files: a cert-manager-like chart (registry
  inside `repository`, commented `registry`, tag from `appVersion`), a Bitnami valkey-like chart with the
  `images` annotation and the real `common.errors.insecureImages` logic, `helm create demo` generated
  with Helm's own `chartutil.Create`, edge-case charts (`edge`, `umbrella` with a subchart directory
  and a nested `.tgz`, `broken`, `cloud`, `multi`, `dupes`, `annotated`), and two charts for the supported
  layouts of chapter 1 whose templates compose images the way the real charts do: `registry-keys`
  (cert-manager 1.21, ingress-nginx 4.15, kyverno and external-dns look-alikes) and `image-maps` (istio,
  kyverno, grafana, linkerd, keda-add-ons-http, cubefs, linkerd-viz).
- **Fake Harbor.** Paged `projects` and `registries` (page size capped at 100, `Link`/`X-Total-Count`),
  basic auth with an admin and a robot, `POST` with 409 on conflicts, delete, repositories and artifacts
  derived from what was pulled, a token service and a token-protected `/v2/` registry
  (`go-containerregistry/pkg/registry`) that records every request. It can be switched to 503.
- **Static mirror.** The same recording registry without auth, at `mirror.example.com`.
- **Helm as a library.** `helm pull` and `helm template` / `install --dry-run=client` run through
  `helm.sh/helm/v3/pkg/action`, so no helm binary is needed.

## Status

Run on 2026-12-04 against `feat/image-proxy` with the supported layouts: 109 hermetic scenarios, 109 pass
(703 steps). The two `@network`
scenarios pass against the real cert-manager 1.17.1 from `charts.jetstack.io`. The `@harbor`
ones ran against a real Harbor on 2026-11-30, which led to corrections of the guide and the harness; the Harbor client
and the pre-warming code changed after that run and have not been run against a real Harbor since.

Changes to the specs while implementing, each because the spec contradicted the guide or the design:

- `edge/values.yaml` `escaped` held no escape sequence (`"ghcr.io/x/esc:1"`), so it was an ordinary rewritable
  reference. It is now `"gh\u0063r.io/x/esc:1"`, and chapter 1's expected unchanged line matches it.
- Chapter 1 "nothing was rewritten" and chapter 4 "only docker.io mapped" compared the manifest digest with the one
  of `REWRITE_IMAGES=false`. The manifest carries the `unmapped` annotation (Decision 5), so its digest cannot be
  equal. They now compare the chart layer digest (new steps `I remember the chart layer digest as` and
  `the chart layer digest equals`), and chapter 4 also asserts that the manifest digest differs.
- After the architecture review, chapter 9 sets `AUTO_PROVISION_HOSTS` in every provisioning scenario and gains
  three scenarios: IP addresses and single-label hosts still need the allowlist (fixture `private`), hosts
  outside the allowlist get nothing, and auto-provisioning without the allowlist does not start. Their refusal
  without `ALLOW_PRIVATE_NETWORKS=true` is only unit-tested (`internal/harbor` `TestProvisionerRefusesPrivateHosts`):
  the harness needs that setting for its local upstreams.
- The harness restarts the proxy on new ports when it lost the race for the port `freePort` picked
  (`address already in use`), at most five times.

## Guide statements without an assertion

- Pod readiness and `CrashLoopBackOff` (chapter 10) need a cluster; the invalid-setting case is tested
  by starting the proxy with the literal env the chart renders.
- One replica and `Recreate` are checked in the rendered Deployment only. `.prov` verification, `ImagePullBackOff`, pull secrets for private projects,
  and the install-time error of `proxy_cache_filter_pattern`: deployment or kubelet behaviour.
- `prewarm_dropped` is only checked as published; the queue size is not specified.
- "Harbor stores each requested artifact" is emulated by the fake (repositories are what had a
  successful manifest GET); only `@harbor` checks a real Harbor.
- "Returns as fast as without pre-warming" is approximated: the pull must finish within 2 s while the
  Harbor registry answers after 3 s.
- Log wording is unspecified: the warning check looks for a line with the chart name and `warn`, the
  per-chart line for the chart name and its count, the ECR/ACR reason for the host name.
- `broken` makes rewriting fail with a duplicate `image` key, which Helm's loader accepts; a mapping that
  repeats an image key is one of the implementation's failure modes (guide chapter 1).
- `oras`/`crane` output equals the raw manifest GET the specs use and is not tested separately.
