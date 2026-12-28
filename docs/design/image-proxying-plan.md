# Plan: chart and referenced image proxying

Status: implemented on `feat/image-proxy` (milestones 1 to 8), not released; see "Implementation notes". Source ADR: Notion TAS-485 "Chart and Referenced Image Proxying"
(helmper `be1c592`, charts-syncer `v2@9bdcd96`, verified 2026-09-11). This plan applies the ADR
to the code on `main` @ `78cab51` and corrects the parts of the ADR the code has since outrun.
Code references below are to that commit.

## Goal

A chart pulled through the proxy installs without reaching the upstream image registries: the
proxy discovers the images a chart references, rewrites the chart so those images are pulled
through a pull-through cache (a Harbor proxy cache project, or any registry mirror the operator
names), keeps the chart's `images` annotation consistent, and optionally warms the cache.

Non-goals for v1: copying image blobs itself (Harbor does that), air-gap bundles (charts-syncer
wrap/unwrap), signing, scanning, `helm template` render-based discovery, `Images.lock` (superseded by
decision 24: an existing one is rewritten), adding an `images` annotation to charts that have none.

## What we take from prior art

| Idea | From | Taken as |
|---|---|---|
| values.yaml structural walk (`registry`, `repository`, `image`, `tag`, `digest`), single `image: "host/repo:tag"` string | helmper `pkg/helm/parser.go`, dt walker | own implementation, same key set |
| skip values containing `://` or `{{`, validate with `name.ParseReference` | dt (Apache-2.0 up to v0.4.12) | same rule, plus the template guard |
| rewrite the `images` annotation together with values | charts-syncer / dt relocator | yes; see "Bitnami guard" below |
| subchart recursion | both | `charts/<x>/` dirs in v1; nested `charts/*.tgz` deferred (see below) |
| comment-preserving YAML edits | dt (yaml-jsonpath) | byte splices at `yaml.v3` node positions, no re-encode |
| exact-host registry remap table (`mirrors`) | helmper `mirrors` | static `IMAGE_MIRRORS` mapping source |
| per-chart error collection, never abort | charts-syncer | rewrite failure serves the chart unmodified with a warning |
| `enabled`-aware walk | helmper | **rejected**: enabling a component later would pull an un-rewritten image |
| path flattening / TLD stripping | charts-syncer v2.4+, helmper | **rejected**: namespace collisions; repository path is preserved |
| use as a dependency | both | **rejected**: charts-syncer and dt ≥ v0.5.0 are Broadcom-licensed; helmper drags Trivy/BuildKit/Cosign |

## Corrections to the ADR against current `main`

1. **No per-request toggle.** The ADR proposes `?rewrite_images=`. PR #110 made dependency rewriting
   process-wide because prepared charts are shared by all clients and keyed by version only
   (`internal/manifest/config.go:23-29`). Image rewriting follows the same rule.
2. **There is no `replaceChartYAML`.** The chart is converted in one streamed pass
   (`prepareStreamed` stream_prepare.go:53 → `rewriteStream` rewrite.go:58 → `rewriteChart`
   rewrite.go:78), and the layer is **re-streamed from upstream and re-rewritten on every blob
   GET** (`openBlob` blobs.go:98-99), checked against the stored digest at EOF (`verifiedLayer`
   blobs.go:129-141; the last byte is held back, blobs.go:143). Records live in memory only and
   expire after `MANIFEST_CACHE_TTL` (default 60 s, cmd/serve.go:183; store.go:53). Consequence:
   the bytes produced at blob GET must equal the bytes produced at prepare. See "Determinism".
3. **Mapping sources are pluggable.** The ADR assumes Harbor. The public instance
   (chartproxy.container-registry.com) has no Harbor admin access, and tests need a mapping
   without Harbor. Two sources, merged with static winning: `IMAGE_MIRRORS` and Harbor discovery.

## Architecture

```
prepareStreamed
  └─ rewriteStream(src, plan)                    plan = {proxyHost, images *images.Snapshot}
       └─ rewriteChart: tar entry loop (entry order unchanged)
            ├─ <dir>/Chart.yaml    deps rewrite (existing) + `images` annotation rewrite (new)
            ├─ <dir>/values.yaml   image rewrite (new), byte splices
            │    <dir> = <top> or <top>/charts/<x>[/charts/<y>...]
            └─ <top>/charts/<x>.tgz   passed through unchanged in v1, counted
       records replacements: entry index → new bytes
  └─ readChartMetadata (unchanged, reads the rewritten stream)
  └─ storeChart(..., layer.replace)           replacements frozen in the blob
openBlob → replaceEntries(body, blob.replace) same bytes by construction → digest verifies
after storeChart: prewarm.Enqueue(report.Rewritten)   async, never blocks
```

### Packages

- `internal/images/discover.go`: `Discover(values []byte) []Ref` over `go.yaml.in/yaml/v3`
  nodes (already compiled into the binary via `sigs.k8s.io/yaml` v1.6.0; `gopkg.in/yaml.v3` is not).
  Follows aliases and `<<` merge keys. A `Ref` keeps the scalar node (Line, Column, Style) of
  each component it was composed from. `DiscoverAnnotation(s string)` parses the `images` and
  `artifacthub.io/images` annotation values (YAML list of `{name, image}`); these are the only two
  keys seen in 131 cached charts, `helm.sh/images` does not exist in Helm v3.22.1 or v4.3.2.
- `internal/images/ref.go`: validation with `github.com/google/go-containerregistry/pkg/name`.
  This is a **new dependency** (not in go.mod or go.sum today). Facts from v0.22.1 that shape the
  code: registry detection is "first segment is `localhost` or contains `.` or `:`"
  (repository.go:89); `docker.io` is normalized to `index.docker.io` (registry.go:134-137), so the
  mapping key uses its own canonical form (`docker.io`; `index.docker.io` and
  `registry-1.docker.io` fold into it); `NewDigest` drops the tag of `repo:tag@sha256:...`
  (digest.go:116-119). Therefore a rewrite never re-serializes a parsed reference: it replaces
  only the registry prefix inside the original scalar. An unquoted tag is reported as Helm
  renders it: parsed with `sigs.k8s.io/yaml` (YAML 1.1, numbers become float64) and printed with
  `%v`, so `tag: 1.10` is reported and pre-warmed as `1.1` (verified against the Helm v3 engine and
  `helm template` v4.3.1). The chart's bug is reported, not fixed.
- `internal/images/rewrite.go`: `RewriteValues(values []byte, refs, snap) (out []byte, report)`
  computes splices (line start byte offset + `Column-1` runes, Column counts characters per
  yaml.v3 scannerc.go `skip`; +1 for single or double quoted styles) and applies them back to
  front. Block scalars and values containing escapes in the registry part are skipped and
  reported. Rewrites the registry wherever it lives: `registry` key, prefix of `repository`,
  prefix of `image`. For Docker Hub single-segment repositories (`nginx`) the splice also inserts
  `library/`, because generic mirrors need it and Harbor otherwise answers with a 301
  (harbor `src/server/middleware/repoproxy/proxy.go:119-127`). A missing registry (implicit
  `docker.io`) is the riskiest case (templates may prepend their own registry), so it is applied
  only when no sibling `registry` key exists and is measured by the bulk check before it ships
  enabled. `RewriteAnnotation(s string, snap)` does the same splices inside the annotation string.
- `internal/images/mapping.go`: `Source` interface, `Snapshot` (immutable
  `map[registryHost]target`), `Static` (from `IMAGE_MIRRORS`), `Merged`.
- `internal/harbor/client.go`: `GET /api/v2.0/projects?page_size=100` paged, keep
  `registry_id > 0` (field in the Project model, harbor `api/v2.0/swagger.yaml` Project
  definition, `src/server/v2.0/handler/model/project.go:79`), plus one `GET /api/v2.0/registries`
  (paged) joined on id for the upstream URL, instead of one `GET /registries/{id}` per project.
  Cached by `IMAGE_MAPPING_TTL` with singleflight. `EnsureProxyCache(host)` in milestone 7.
- `internal/images/prewarm.go`: bounded worker pool with a dedup set and a queue limit; GET
  manifest by tag or digest through the target, if index GET each platform manifest, optionally GET blobs.
  `go-containerregistry/pkg/v1/remote` (same new module) for the token handshake.

### Bitnami guard and why there is no Chart.yaml hold-back

`common.errors.insecureImages` (bitnami common `templates/_errors.tpl`, checked in valkey 2.2.3)
compares each rendered `registry/repository` and `repository:tag` against the chart's own
`Chart.Annotations.images` with substring `contains`. It only `fail`s when the annotation still
contains `docker.io/bitnami/` or `docker.io/bitnamiprem/`; otherwise it prints a warning. Charts
without the annotation never call it with a meaningful list. So:

- An existing annotation is rewritten from the mapping alone (each entry is a full reference), which
  needs nothing from `values.yaml`. Rewritten values and rewritten annotation then match and no
  warning is printed.
- Adding an annotation where none exists is dropped (non-goal). It was the only reason to hold
  `Chart.yaml` back until `values.yaml` streamed past.
- An annotation that cannot be rewritten in place (folded, escaped, flow-quoted, unparsable) would
  break the guard once `values.yaml` is rewritten. After the last entry the rewrite checks, with the
  guard's substring rule, that every `registry/repository` the published annotation contains is
  still contained in the rewritten one as the rewritten values render it. If not, the image rewrite
  fails for the whole archive (it has already streamed, so nothing can be held back), the chart is
  served as upstream, and every reference it would have rewritten is reported unmapped with reason
  `images-annotation`.

Ordering facts, for the record: `helm package` writes `Chart.yaml`, `Chart.lock`, `values.yaml`,
schema, templates, files, then subcharts as **directories** (helm v3.22.1
`pkg/chartutil/save.go:168-236`). Other packagers differ: Bitnami valkey 2.2.3 has
`valkey/values.yaml` as entry 39, after templates and `charts/common/`. Helm's loader is
order-independent (`pkg/chart/loader/load.go:75-95`, explicit comment). With no hold-back the
entry order is never changed.

### Nested `charts/*.tgz`

0 of 131 charts in the local Helm cache contain one, and `helm package` never writes one (see
above). Rewriting one is feasible: buffer the nested archive (bounded by
`loader.MaxDecompressedFileSize`, 5 MiB, archive.go:43, already enforced per entry at
stream.go:75), rewrite it recursively, write it with its new size. Cost: up to 5 MiB per nested
archive per concurrent prepare and blob GET. Deferred until the bulk check shows charts that need
it; v1 passes them through and counts them in `images.unmapped` as `nested-archive`.

### Determinism

Re-running the rewrite at blob GET works only if it is a pure function of (upstream bytes, frozen
inputs). Two ways:

- **A. Frozen snapshot** (ADR draft): store `*images.Snapshot` on the blob next to `rewriteHost`
  (store.go:35) and redo discovery and rewrite on each GET. Costs a yaml.v3 parse of every
  rewritten values.yaml per blob GET, and any non-determinism in the rewrite code (map iteration,
  library upgrade) shows up as a digest mismatch only at serve time.
- **B. Frozen replacements** (recommended): record `entry index → replacement bytes` during
  prepare and store it on the blob; `openBlob` copies the upstream stream and substitutes those
  entries (headers keep their original fields except `Size`, as rewrite.go:106-108 does today).
  Deterministic by construction, no YAML work on GET. As built, the record holds the splices
  (offset, old length, replacement) per entry instead of the rewritten files, so it costs about
  the replaced image references' bytes, released when the record expires (Implementation notes,
  "Retained memory"). The existing dependency rewrite can move to the same mechanism later; not
  required.

Either way: gzip recompression (rewrite.go:85, default level) and tar header copying
(rewrite.go:112) are deterministic within one binary, which is all that is needed because records
never leave the process. `store.insert` dedups layers by digest and rewrite inputs (store.go:77);
compare the digest plus "has replacements". When nothing was rewritten the upstream bytes are
served as today (stream_prepare.go:109-111).

Digest stability: a mapping change (Harbor TTL refresh) gives a tag a new manifest digest on the
next prepare. Clients that pin chart digests see a change; documented. Prod already runs one
replica because a blob GET on a replica that did not prepare the manifest is a 404
(`deploy/prod/helmrelease.yaml:25-29`, blobs.go:55-58); diverging mappings do not make that worse.

### Manifest annotation

The served OCI manifest gets `io.container-registry.chartproxy.images.rewritten` (JSON list of
`{from, to}`) and `...images.unmapped` (registries without a mapping, plus skipped entries with a
reason). Clients ignore unknown annotations; tests and the bulk check read them.

## Configuration (process-wide, strict like #110)

| Env | Default | Meaning |
|---|---|---|
| `REWRITE_IMAGES` | `false` | enable discovery + rewrite |
| `IMAGE_MIRRORS` | `` | `docker.io=harbor.example.com/dockerhub-proxy,quay.io=harbor.example.com/quay-proxy` |
| `HARBOR_URL` | `` | enables Harbor discovery; target host = its host |
| `HARBOR_USERNAME` / `HARBOR_PASSWORD` | `` | system robot, see permissions below |
| `REWRITE_IMPLICIT_REGISTRY` | `true` (`false` until decision 21) | also rewrite images with no registry anywhere (implicit `docker.io`) |
| `IMAGE_MAPPING_TTL` | `300` s | Harbor mapping cache |
| `PREWARM_IMAGES` | `false` | warm manifests after rewrite |
| `PREWARM_BLOBS` | `false` | also GET blobs; Harbor fetches missing layers itself after about 200 s, so this changes when an image is stored, not whether |
| `PREWARM_CONCURRENCY` | `4` | worker pool |
| `PREWARM_REFERENCE` | `digest` | `tag`, `digest` or `both` for a reference with tag and digest (Decision 10) |
| `AUTO_PROVISION_PROXY_CACHE` | `false` | milestone 7, Harbor admin required |
| `AUTO_PROVISION_HOSTS` | `` | upstream host patterns auto-provisioning may use (`path.Match`, such as `quay.io,*.gcr.io`); required with auto-provisioning (Decision 7) |
| `ALLOW_PRIVATE_NETWORKS` | `false` | existing SSRF switch; also permits IP addresses, single-label and cluster-internal hosts (no ICANN TLD) for auto-provisioning |

Read with the existing `envReader` (cmd/serve.go:203-252): empty means unset, every invalid value
is reported at start. Validation: `REWRITE_IMAGES=true` requires at least one mapping source;
`IMAGE_MIRRORS` keys are bare hosts, targets parse as `host[:port][/path]` without a bracketed
IPv6 host, which would open a YAML flow sequence where it is spliced (reuse the `validateRewrite`
checks, cmd/serve.go:256-271); auto-provision requires `HARBOR_URL`, credentials and
`AUTO_PROVISION_HOSTS`. A key host and a target host must have a dot or a port, or be `localhost`:
a reference that starts with a single-label host names a Docker Hub repository, so such a target
pulls from Docker Hub and such a key never matches.

No `_FILE` variants: nothing in the codebase supports them. The chart renders every
`app.env_vars` entry as a literal `value:` (chart/templates/deployment.yaml:76-79), so the chart
gets a generic `extraEnv` list (rendered verbatim, allows `valueFrom.secretKeyRef`) and the
password comes from a Kubernetes Secret.

Harbor permissions (verified in harbor `src/`): `GET /projects` returns every project to a robot
only with the system permission `project:list` (or a cover-all project permission); without it a
robot sees public projects and its named projects (`server/v2.0/handler/project.go:474-512,
994-999`). `GET /registries` needs system `registry:list`, `GET /registries/{id}` needs
`registry:read` (`server/v2.0/handler/registry.go:85,97`); both are grantable to system robots
(`common/rbac/const.go:180,195-198`). Least privilege: system robot with `project:list` and
`registry:list`; with `PREWARM_IMAGES=true`, add `repository:pull` on all projects (cover-all project
permission); a robot is denied pulls even from public projects (verified on Harbor 2.17.0).

## Milestones

Each milestone: unit tests first, `task app:test` and `task app:vet` green, review by the
architecture-reviewer agent before the next.

1. **Reference model and discovery** (`internal/images`, pure). Fixtures: bitnami valkey
   (annotation + `{registry,repository,tag}`), cert-manager (registry inside repository, empty
   tag → appVersion), `image: "ghcr.io/x/y:1"`, a `://` value, a `{{ }}` value, digest-only and
   tag+digest refs, `tag: 1.10`, an anchor/alias, a subchart dir.
2. **Rewrite** (pure, byte splices). Golden tests assert the output differs from the input only in
   the spliced ranges; annotation rewritten; unmapped registries untouched; `library/` insertion.
3. **Streaming integration**: `rewritePlan`, replacements on the blob, nested archives passed
   through and counted, re-stream test (prepare, change mapping, GET blob → same digest).
   `helm template` on rewritten bitnami valkey passes with `allowInsecureImages` unset and prints
   no warning.
4. **Static mapping + config + chart values**. `IMAGE_MIRRORS`, validation, `extraEnv`, manifest
   annotations, expvar counters `images_rewritten`, `images_unmapped`, `image_rewrite_failures`
   (visible on `DIAG_ADDR` `/debug/vars`, cmd/diag.go:21, and sampled by `hack/replay`). One log
   line per rewritten chart with counts, not per image.
5. **Harbor mapping source**: client, paging, TTL cache, singleflight, error caching (Harbor down →
   last good snapshot, else static only, never fail the chart). Counter `harbor_mapping_errors`.
6. **Pre-warm**: async pool, dedup, queue bound, logs and counters; never blocks serving.
7. **Auto-provision (opt-in)**: registry type table from the ADR (`docker-hub`, `github-ghcr`,
   else `docker-registry`; amended: `gcr.io` is `docker-registry` too, since Harbor's `google-gcr` endpoint is
   unhealthy without a service account key and cannot be created), skip ECR/ACR with a logged reason, names `auto-<host>` /
   `proxy-<host>`, `max_upstream_conn: -1`, idempotent on 409.
8. **Docs**: user guide (`docs/image-proxying.md`), README section, CHANGELOG via release-please.

Nested `charts/*.tgz` rewriting becomes a milestone only if the bulk check finds charts that need it.

## Verification

- Unit: discovery and rewrite tables, splice-only diff, determinism, nested archive pass-through.
- Integration: Go tests in the style of `internal/manifest/annotations_integration_test.go`
  (httptest upstream), plus a fake Harbor API and `go-containerregistry/pkg/registry` recording
  pre-warm GETs.
- Acceptance: godog executable specs in `test/acceptance/features`, one feature per user guide
  chapter, hermetic by default, `@network` and `@harbor` tags for real upstreams.
- Bulk: extend `hack/cncf-e2e` (already pulls every CNCF chart through a running proxy) with
  `helm template` and a rewritten / unmapped / missed report (rendered image not in the discovery
  set = walk coverage gap; rendered image with a doubled registry = bad implicit-registry rewrite).
  Add the Artifact Hub top 100 as a second input list.
- Real Harbor: devenv Harbor with `dockerhub-proxy` and `quay-proxy`; pre-warmed artifact visible.
- Memory: `hack/replay` under `GOMEMLIMIT=700MiB` (deploy/prod/helmrelease.yaml:85) with
  `REWRITE_IMAGES=true`; compare peak heap with the baseline run.

## Risks and open questions

- Coverage of the walk on non-Bitnami charts: measured by the bulk check. Below ~90% of rendered
  images, revisit the render pass (ADR open question 5).
- `global.imageRegistry` overrides per-image registries at render time; documented, not set by us.
- `.prov` signatures and chart digests change when rewritten (same trade-off as dependency rewrite).
- Pull credentials: rewritten images are pulled by kubelet from the proxy cache project; a private
  project needs an `imagePullSecret` in every namespace. Document; recommend public proxy projects
  where policy allows.
- Harbor `proxy_cache_filter_pattern` (container-registry fork only, harbor `api/v2.0/swagger.yaml`
  ProjectMetadata) can reject repositories a mapping sends to a project. v1 ignores it; a rejected
  pull surfaces at install time. Revisit if used in practice.
- Harbor index caching (verified on 8gcr.container-registry.dev, Harbor 2.17.0, 2026-11-30): with
  `PREWARM_BLOBS=false` Harbor stores a platform manifest only after about 200 s; the index follows once all
  its platform manifests are stored (20 s re-check, up to 400 s, `src/controller/proxy/manifestcache.go`) and
  is pushed by digest, so it is untagged. The Redis entry for an index (`manifestlist:<repo>:<digest>`, 7 days)
  survives deletion of the project; a project re-created under the same name serves the index from Redis and
  never stores it. Harbor bug, not ours; reported separately.
- Retention: a pre-warm GET counts as a pull for Harbor's `nDaysSinceLastPull`. On Harbor 2.17 (2026-12-28) images
  requested only by the pre-warmer got a `pull_time`, some of them shortly after they were stored.

## Decisions (2026-11-30)

1. Determinism: variant B (stored replacements).
2. Acceptance tests: godog (`github.com/cucumber/godog`) in `test/acceptance`, run by `go test`,
   features mirror the user guide chapters. Requested explicitly; unit tests stay plain Go.
3. Implicit-registry rewriting is behind `REWRITE_IMPLICIT_REGISTRY` (default `false`) until the
   bulk check shows no doubled registries. Superseded by decision 21: the default is now `true`.
4. Docker Hub host folding also covers `hub.docker.com`, the URL a Harbor `docker-hub` endpoint
   carries; without it a Harbor Docker Hub project never matches.
5. Manifest annotations are omitted when empty. `rewritten` holds one entry per distinct
   `{from, to}` reference (values and annotation deduplicated). `unmapped` holds `{from, reason}`
   with reason one of `no-mapping`, `nested-archive`, `block-scalar`, `escaped`, `template`,
   `implicit-registry-disabled`, `images-annotation`, `docker-hub-registry-only`.
6. Counters count image references: `images_rewritten`, `images_unmapped`,
   `image_rewrite_failures`, `prewarm_requests`, `prewarm_failures`, `prewarm_dropped`.
7. Auto-provision names the Harbor endpoint `auto-<host>` and the project `proxy-<host>` (host
   with `.` and `:` replaced by `-`; amended: the host is lowercased and loses trailing dots first, and a slug
   that breaks Harbor's project name regex or the 64-byte endpoint name limit becomes the host's alphanumeric
   words, shortened, plus 8 hex digits of its SHA-256). Projects are private. ECR (`*.dkr.ecr.*.amazonaws.com`) and
   ACR (`*.azurecr.io`) are skipped. A new project is used from the next chart prepare.
   Amended after the architecture review: hosts come from chart values anyone can publish, so a
   host gets a proxy cache only when it matches `AUTO_PROVISION_HOSTS` (operator allowlist of
   `path.Match` patterns such as `quay.io,*.gcr.io`, required with auto-provisioning), and IP
   addresses and single-label hosts are refused unless `ALLOW_PRIVATE_NETWORKS=true`. An existing
   endpoint or project (409) is success only when it belongs to the same upstream, because names
   are slugs (`a.b`, `a-b`, `a:b` share one). Amended: nothing is provisioned before the first successful
   mapping read, and a host that already has a proxy cache project under any name is left alone, so a Harbor
   that was down when the proxy started does not get `proxy-quay-io` next to the operator's `quay-proxy`. At most 2 workers, 64 queued hosts, 1024 remembered
   (amended: oldest forgotten in constant time; refused hosts are checked first, never remembered, and logged
   in one line per preparation naming at most ten, so a chart with many refused hosts cannot evict allowed
   ones or flood the log).
8. Pre-warm authenticates with the Harbor credentials for targets on the Harbor host and
   anonymously for other targets; a digest-only reference is warmed by digest. Amended: the
   choice is by target host (a static target on the Harbor host also gets the credentials), so
   the mapping carries no source flag.
9. Chart: no `imageRewriting` block. Settings go through `app.env_vars`, the password through a
   new `extraEnv` list (allows `valueFrom.secretKeyRef`).
10. A reference with both a tag and a digest (`repo:tag@sha256:...`) is pre-warmed according to
    `PREWARM_REFERENCE`: `digest` (default), `tag` or `both` (two GETs, no deduplication when both
    name the same manifest). Container runtimes pull such a reference by digest, so warming the tag
    warms the wrong image once the tag moved; the operator decides. References with only a tag or
    only a digest are unaffected.

## Decisions (2026-12-04): more value layouts

Source: a static census of the 204 classic-repository charts of the bulk run and a review of the discovery code of
helmper, distribution-tooling-for-helm, charts-syncer, helm-images, Renovate, Artifact Hub, hauler and Zarf. No code
was taken from dt and charts-syncer (Broadcom license) or Renovate (AGPL); only the ideas.

11. **Registry-only keys come from an exact allowlist**, never from a name suffix: top-level `imageRegistry` and
    `defaultRegistry`, `global.imageRegistry`, `global.registry`, `global.image.registry`, and `global.hub` at any
    depth (istio nests its values under `_internal_defaults_do_not_set`). The census has real look-alikes that a
    suffix rule would rewrite: kyverno `config.defaultRegistry: docker.io` is the registry its policies mutate image
    references to, external-dns `registry: txt` is a DNS ownership registry, traefik `hub` is a map of Traefik Hub
    settings, and eck-operator `config.containerRegistry` is read by the operator at runtime. The value is
    `host[:port][/path]`; its host is rewritten when mapped and the path stays (`ghcr.io/dapr`). The finding is
    the value itself, reported as `{"from": "quay.io", "to": "<target>"}` or as unmapped with its host, and marked
    partial: it is not pre-warmed, because no reference can be composed without reading the templates. Docker Hub
    without a namespace is not rewritten (reason `docker-hub-registry-only`): official images need `library/` in a
    repository the key does not show.
12. **A chart-wide registry disables implicit docker.io** for its values file. A file with a registry-only key holding
    a registry composes registries in its templates; ingress-nginx renders
    `global.image.registry/ingress-nginx/controller`, and an inserted docker.io target doubled the registry with
    `REWRITE_IMPLICIT_REGISTRY=true`. The old bulk classifier counted that as missed, not as doubled.
13. **`name` is a repository alias** only with image evidence: a sibling `registry`, `repository`, `tag`, `digest`
    or `hub`, or the map's own key `image` or a camelCase `...Image`. A `name` without a host never gets implicit
    docker.io: cert-manager 1.21 and linkerd-viz compose it with another key.
14. **Registry aliases in an image map**: a string `hub` (istio), and `defaultRegistry` when `registry` is empty or
    null (kyverno's `_image.tpl`: `default (default .image.defaultRegistry .globalRegistry) .image.registry`).
15. **A templated tag or digest no longer skips the entry**; the static registry is rewritten and the reference is
    reported without the templated part, marked partial (grafana `tag: "{{ .Chart.AppVersion }}-distroless"`).
16. **References found by key shape**: strings under a camelCase key ending in `Image` (Renovate matches `/image$/i`;
    we stay case-sensitive so that `someimage` or `Image` do not match), and strings under an `image` or `images`
    map that is no image itself, with an optional shared `tag`. Such a string must have a registry host, or a tag
    or digest; a bare word is not a reference.
17. **A `registry` value without a host is a Docker Hub namespace** (linkerd-viz `registry: prom`), rewritten only
    with `REWRITE_IMPLICIT_REGISTRY=true`. The census has two charts with it. The earlier doubled-registry cases
    (airflow, artifact-hub, gitea: a parent overriding a subchart's repository) do not involve it.
18. **`helm.sh/images` is read again.** It is HIP-0015, still a draft and not in Helm's source (the review log
    below), but Artifact Hub, hauler and Zarf read it, and its entries are `{name, image}` like
    `artifacthub.io/images`, with an optional `dependency`. It is informational, so the Bitnami consistency check
    keeps reading only `images`.
19. **Bulk metric.** The old walk coverage counted an image listed as unmapped as found, even when its registry was
    mirrored, and left out charts without annotations. `hack/cncf-e2e -mirrors` now reports rewrite coverage
    (rewritten / images of mirrored registries) and discovery coverage, and a cause for each miss.

Bulk check after these decisions (2026-12-04, `hack/cncf-e2e -set popular,graduated`, same Artifact Hub discovery for
all runs, 204 charts checked, 192 rendered, mirrors for docker.io, quay.io, ghcr.io and registry.k8s.io given with
`-mirrors`; "before" is 18435c7). Rewrite coverage counts the rendered images of mirrored registries that were
rewritten to the same reference:

| Setting | Before | After |
|---|---|---|
| `REWRITE_IMPLICIT_REGISTRY=false` | 217 of 382 (56.8%), 0 doubled | 266 of 381 (69.8%), 0 doubled |
| `REWRITE_IMPLICIT_REGISTRY=true` | 279 of 383 (72.8%), 7 doubled, 6 wrong | 340 of 382 (89.0%), 5 doubled, 0 wrong |

Discovery coverage (rendered images listed in either annotation) went from 76.1% to 96.0% with the default. The
93.1% of the first bulk check counted unmapped images of mirrored registries as covered. "Wrong" were istio images:
implicit rewriting turned `image: pilot` into a full reference that the template used as is, losing `istio/` and
the tag, which the old classifier counted as rewritten. The 5 doubled ones left are the airflow, artifact-hub and
gitea cases above (a parent overriding a subchart's repository); ingress-nginx's 2 are fixed by decision 12. No
chart lost a rewritten image. Remaining misses with the default: 97 `implicit-registry-disabled` (the setting), 10 in
helm test hooks, 7 not discovered (opentelemetry-ebpf's registry-only top-level `image.registry: otel`, which is not on
the allowlist; busybox and curl literals in templates; istio gateway's placeholder `auto`). With implicit on, 16 stay
`implicit-registry-disabled` (a `name` without host such as linkerd-jaeger, an empty `registry` with a template default
such as longhorn, jaeger, nats) and 11 are not discovered (template literals and defaults: traefik, consul, airflow,
gatekeeper, opentelemetry-ebpf).

Not done, by decision: rendering in the request path, container arguments, ConfigMap and CRD fields,
`Images.lock` (superseded by decision 24), `version`/`sha` aliases, `enabled` pruning, fuzzy candidates checked with HEAD, and registry
defaults hard-coded in templates (oauth2-proxy, longhorn, traefik).

## Decisions (2026-12-17): registries from another chart

20. **An image map gets no implied docker.io when another chart of the archive supplies its registry.** Helm merges
    a parent's `<subchart>:` values into the subchart's. apache-airflow 1.22.0 sets only
    `postgresql.image.repository: bitnamilegacy/postgresql`; the bitnami postgresql subchart keeps
    `image.registry: docker.io` and renders `{{ registry }}/{{ repository }}`. With `REWRITE_IMPLICIT_REGISTRY=true`
    the parent's repository got the target and the subchart's registry was rewritten too, rendering
    `<target>/<target>/bitnamilegacy/postgresql`. artifact-hub 1.26.0 (`postgresql.image.repository:
    artifacthub/postgres`, subchart `registry: registry-1.docker.io`, also read by the parent's `_helpers.tpl`) and
    gitea 12.7.0 (`postgresql-ha.postgresql.image.repository`, `postgresql-ha.pgpool.image.repository`,
    `valkey-cluster.image.repository`) are the same construct: these were all 5 doubled registries. Such a reference
    now stays unchanged with reason `implicit-registry-disabled`; the subchart's registry is rewritten, so the
    rendered image is `<target>/bitnamilegacy/postgresql`. The check follows the values path through the subchart
    keys (the subchart's Chart.yaml name and the parent's `alias`es, nested subcharts too) in both directions: a
    subchart map with a registry key, or a parent override of a subchart map with one; a chart-wide registry of
    the subchart or a `global` one of a parent; and a `charts/*.tgz` subchart, whose values are not read. Paths
    through sequences are ignored, because Helm replaces sequences instead of merging them.
    `values.yaml` precedes `charts/` in an archive and is already streamed when the subchart is read, so such a
    chart is prepared a second time with the affected maps excluded (one more download, only for these charts;
    each pass only removes rewrites, so it ends after the second).

Bulk check after decision 20 (2026-12-17, `hack/cncf-e2e -set popular,graduated`, one Artifact Hub discovery for all
runs, 241 packages, 197 checked, 185 rendered, helm v3.22.1 built with Kubernetes 1.37, mirrors for docker.io,
quay.io, ghcr.io and registry.k8s.io given with `-mirrors`; "before" is 8ff7a3f). Charts moved on since 2026-12-04:
gitea's latest is now 13.0.0-rc7, which has no subchart, so gitea 12.7.0 was rendered through both builds separately
(3 doubled before, 0 after).

| Setting | Before | After |
|---|---|---|
| `REWRITE_IMPLICIT_REGISTRY=false` | 251 of 365 (68.8%), 0 doubled, 0 wrong | 251 of 365 (68.8%), 0 doubled, 0 wrong |
| `REWRITE_IMPLICIT_REGISTRY=true` | 328 of 366 (89.6%), 2 doubled, 0 wrong | 330 of 366 (90.2%), 0 doubled, 0 wrong |

A per-chart comparison of the image classes found no chart that lost a rewritten image or gained a missed,
doubled, wrong or unmapped-mirrored one with either setting; with the default the results are identical. Discovery
coverage is 96.1% (default) and 95.1% (implicit on); the difference is 4 images that the default lists as
`implicit-registry-disabled` and that implicit rewriting leaves to template defaults (airflow's
`defaultAirflowRepository`, consul, gatekeeper, traefik), rendered unchanged in both runs.

Evidence on the default of `REWRITE_IMPLICIT_REGISTRY` (Decision 3 asked for no doubled registries): with `true`
there are now 0 doubled registries and 0 wrong references over the 185 rendered charts, rewrite coverage is 21.4
points higher, and no chart is worse than with `false`. The default stays `false` until it is changed by decision.
Decision 21 changed it.

## Decisions (2026-12-28): implicit docker.io on by default

21. **`REWRITE_IMPLICIT_REGISTRY` defaults to `true`.** Decision 3 kept implicit rewriting off until the bulk check
    showed no doubled registries. Decision 20 removed the last ones (a parent overriding a subchart's repository),
    and the bulk check of 2026-12-20 (`hack/cncf-e2e -set popular,graduated`, 197 charts checked, 185 rendered, mirrors
    for docker.io, quay.io, ghcr.io and registry.k8s.io) gives, over the images of mirrored registries:

    | Setting | Rewritten | Doubled | Wrong |
    |---|---|---|---|
    | `REWRITE_IMPLICIT_REGISTRY=false` | 251 of 365 (68.8%) | 0 | 0 |
    | `REWRITE_IMPLICIT_REGISTRY=true` | 330 of 366 (90.2%) | 0 | 0 |

    No chart is worse with `true` than with `false`. An operator who meets a chart that hard-codes a registry in a
    template, which discovery cannot see, sets `REWRITE_IMPLICIT_REGISTRY=false`. Decision 3 and the "stays off by
    default" notes below record the earlier state.

## Decisions (2026-12-28): gaps against helmper and charts-syncer

22. **A tag taken from `appVersion` is a heuristic and is reported as one**, with `"tagAssumed": true` on the entry, in
    `rewritten` and `unmapped`. metrics-server 3.14.0 has `appVersion: 0.9.0` and renders `v0.9.0`; the bulk data has
    11 of 330 rewritten images in 10 charts where the tag differs by the `v`, plus untagged `kubectl` images in 4
    charts. The alternative was to leave the tag out of `from` and `to`. An extra field was chosen because
    the guess is right for most charts and an operator wants to see it, because `from` and `to` keep their meaning and
    stay usable by a reader that ignores the field, and because a missing tag already means something else: the tag is
    a template, or the chart has no `appVersion`. A stated tag wins over an assumed one for the same reference. The
    entry is not corrected after pre-warming found the real tag: the manifest is content-addressed and was served
    before any registry was asked, and no registry is asked in the request path.
    Pre-warming requests the assumed tag, and only after a 404 for that manifest the form with the `v` added or removed.
    Any other error, a 404 of the registry's ping and a missing platform of an index do not trigger it, and a stated
    tag is never varied. `kubectl` gets no special case: the cluster version is unknown, both forms answer 404, and the
    log says that the tag was assumed. The rewritten chart does not change.

23. **Entries say where in `values.yaml` a reference was found**, in an additive `paths` field; `from`, `to` and
    `reason` are unchanged. A path points at the string that names the image (`thanosImage.repository`), one rule for
    every layout, so it is never empty for a top-level image and can be used with `--set`. A subchart's path starts with
    its directory (`charts/grafana:image.repository`), which is what the proxy knows for certain: the values key a
    parent uses is the dependency's name or alias, and several aliases can share one directory. Paths are not part of
    an entry's identity: a reference in several places stays one entry with the paths merged in the order found.
    A chart author controls keys and repetitions, so an entry has at most 8 paths, a path at most 256 bytes, and all
    paths of a chart at most 64 KiB of JSON (kube-prometheus-stack needs about 1 KB); registries refuse
    manifests of a few MiB. Paths beyond a bound are dropped, not entries, and computing them never fails a rewrite.

24. **An `Images.lock` a chart ships is rewritten**, which supersedes the non-goal and the "Not done" entry above. Left
    alone it still lists the upstream registries, so `dt` and charts-syncer, run on a chart pulled from the proxy, reach
    past the mirror and find a lock that disagrees with the rewritten `images` annotation. Format, read from dt at
    `12c6d8e` (2026-10-21, `imagelock`): `apiVersion: v0`, `kind: ImagesLock`, `metadata`, `chart`, and `images`, a list
    of `{name, image, chart, digests: [{digest, arch}], aliases}`; dt's own relocation changes only `images[].image`. The
    proxy splices the same field with the mapping of the annotations, in every chart directory, and requires the `kind`.
    Digests are content addresses and stay. The file has its own work budget and Helm's per-file size limit; a larger one
    is copied unread. Helm never loads it, so a lock that does not parse, exceeds a limit or makes the code panic is
    served as published with a log line and does not cost the chart its rewritten values. The proxy never creates one:
    it would have to resolve digests upstream. Bytes on a blob GET come from the stored splices, as for the other files.

25. **Guide corrections.** The guide said that the reported tag is the rendered one (decision 22) and that without
    `PREWARM_BLOBS` Harbor stores only manifests. In `ManifestCache.CacheContent` (`src/controller/proxy/manifestcache.go`,
    the same in goharbor `d6fb13fa7a` and in the container-registry fork) Harbor waits up to 10 x 20 s for the blobs a manifest names, then
    fetches the missing ones with `putBlobToLocal` and pushes the manifest. `PREWARM_BLOBS=false` therefore costs the
    same storage and upstream traffic and only delays the artifact; platforms are what a filter could save. This is read
    from the source; the current client has not been observed against a running Harbor, and whether its GETs count for
    `nDaysSinceLastPull` retention is answered under "Risks".

26. **`IMAGE_MIRRORS` keys may carry a repository prefix, and `-` excludes.** The longest prefix wins on whole segments,
    also over a host from Harbor. `-` was no valid target before and an empty target stays an error, because it is what
    an unset variable leaves behind. Official images match as `library/<name>`; reading `docker.io/nginx` as the image
    would make it ambiguous with the namespace.
    *Split keys.* The prefix is replaced in both keys: as many trailing target segments as the prefix covers in the
    repository key go there, the rest into the registry key. `docker.io/bitnami` to `<hub>/bitnamilegacy` thus leaves the
    registry key at `<hub>`, the value the host rule gives it, so an anchor shared with other images still agrees.
    *What cannot be seen is left alone*, reason `prefix-rule`: a registry-only key whose value has longer rules below it;
    a split rewrite when the file, or a parent's `global`, has a chart-wide registry that may replace the registry key;
    a map with rules below its registry of which a parent overrides one key but not the other. The last is found with
    the index of decision 20 and a second preparation. Falling back to the host rule was rejected: it would send an
    image past the exclusion or replacement the operator asked for. The `images` annotation is mapped per reference and
    compared as before; where values were left and the annotation was not, the chart is served with its images unchanged.
    131 local charts give the same bytes and report as before with host-only rules. With `docker.io/bitnami` and
    `quay.io/prometheus` rules, 133 of 666 rewritten entries follow a prefix, and one chart (2 versions) has partial overrides.

27. **`PREWARM_PLATFORMS` is off by default.** Layers of every requested platform end up in Harbor (decision 25), so the
    filter is what saves storage. It has a price: Harbor's `ManifestListCache.push` waits 20 x 20 s for all children and
    then pushes an index with only the ones it has, under a new digest. The original bytes stay in Redis for 7 days, so
    the difference shows only without the upstream: other platforms fail, and the pinned index digest is unknown. An
    index entry without a platform is requested, since it may be what a node pulls. An index with none of the platforms
    is a failure, because reporting it as warmed would hide a wrong filter.

28. **`PREWARM_SKIP_DISABLED` concerns pre-warming only.** The table above rejects an `enabled`-aware walk for rewriting,
    because a component enabled later would pull from the upstream; that stays. For the cache the cost of a wrong guess
    is a slower first pull, so it is an opt-in. In doubt an image counts as enabled: a second use through an alias, a
    map merged with `<<`, any value but the literal `false`. The `images` annotation and `Images.lock` list the images of
    all components and do not make one count as enabled. A subchart switched off by its parent is not detected: that
    needs the `condition` and `tags` of the dependency and is left out until someone asks for it.

29. **One private mirror gets a login, bound to its host.** `PREWARM_REGISTRY`, `PREWARM_USERNAME` and
    `PREWARM_PASSWORD` are plain variables, filled with `valueFrom` like the Harbor password. go-containerregistry sends
    a login to any token service the registry names, so the transport for this mirror refuses a request with
    credentials to another host or port, removes them on a redirect, and refuses plain HTTP except to loopback. That
    rules out registries with a token service on another host; a setting that names the token host can be added when
    someone needs it. Requests to Harbor are unchanged: its token service follows Harbor's external URL, which may differ
    from `HARBOR_URL`. Several private mirrors would need a list or a Docker config file and are left out.

30. **`Retry-After` is honoured up to 60 s.** go-containerregistry repeats 429 and 503 after 1 s and 3 s whatever the
    header says. Both statuses are now handled in one place, below it, with the same number of requests (3), so the two
    do not multiply. A longer wait would block a worker for an image that the next chart preparation names again
    anyway. The limit is known per image, not per host: another image still sends its first request.

## Memory check (2026-12-20)

`hack/replay` is the load rig of the blob-store OOM analysis (`hack/README.md`): it replays registry requests from an
ingress-nginx access log open loop at their original timing against a proxy in a 1 GiB container, with the chart
repositories replaced by `hack/upstream-mirror`, and samples the cgroup and the `DIAG_ADDR` expvars every 200 ms.
No production log was at hand, so the log was synthesized as a Harbor proxy-cache sweep over the bulk chart set:
197 charts of the popular and graduated sets, `tags/list` (197) and then the manifest of each of the up to 20 most
recent versions per chart (3371, of which 3354 could be prepared), 8 sweepers in parallel over 11.5 minutes, plus a
blob GET 1 s after 10% of the manifests (317), 3885 requests in all. The mirror (63 hosts, 3370 chart archives, 286 MB) serves with 20 ms latency.
The proxy ran as in production (deploy/prod/helmrelease.yaml): `--memory=1g`, `GOMEMLIMIT=700MiB`, 4 CPUs, no
pre-warm. Images on means `REWRITE_IMAGES=true` with `IMAGE_MIRRORS` for docker.io, quay.io, ghcr.io and
registry.k8s.io, `REWRITE_IMPLICIT_REGISTRY` at its default, then `false`.

| Run | cgroup peak (memory.peak) | Go heap in use, highest / median sample | GC cycles | GC pause total | Allocated |
|---|---|---|---|---|---|
| images off | 227 MiB | 151 / 75 MiB | 160 | 1.8 s | 5.8 GB |
| images on, af37492 | 278 MiB | 135 / 80 MiB | 534 | 127 ms | 19.7 GB |
| images on, one copy buffer per archive | 221 MiB | 128 / 79 MiB | 373 | 94 ms | 13.9 GB |

No request was dropped or timed out (200 for 3852 of 3885 with images off and 3867 with them on, the rest 404 and
one 502), none was OOM-killed, and memory did not grow over the run: the peaks of the three thirds of the run are
207, 227 and 226 MiB cgroup (heap 151, 131, 135 MiB) with images off and 209, 212 and 221 MiB (heap 98, 122,
128 MiB) with them on and the fix. A first images-on run was discarded because the host slept during it. Heap figures are expvar samples every 200 ms, so the true peak can be
higher; `memory.peak` is exact. The heap profile `hack/replay` saved last (it saves one whenever the sampled heap
grows by 50 MiB) is dominated by index parsing in every run (`ParseIndex`, 44 of 56 MiB with images on), not by
image code. Rewriting does not retain memory; it allocates:
3354 preparations rewrote 8802 references. 6 GB of the 19.7 GB were `io.Copy` allocating a 32 KiB buffer for every
tar entry of every archive copied on a preparation or blob GET; `copyArchive` now uses one buffer per archive, which
cut allocations by 30% and GC cycles by 30%. The remaining difference to images off is the YAML node trees of the
values files and gzip recompression of every rewritten archive.

Against the limits: both settings stay far below the 1 GiB production limit and below `GOMEMLIMIT=700MiB`, so the
soft limit never drove GC. The chart's default `resources` set no limit (request 128 Mi); its commented example limit
of 256 Mi sits above the peaks of the off run and the fixed on run, but with little headroom. Docker Desktop backs
the heap with transparent huge pages (`anon_thp` 26 to 86 MiB of the cgroup at the end of the runs; production nodes
use `madvise`), so the cgroup numbers overstate production memory; the heap numbers do not.

## Review log

- Corrected "go-containerregistry is already a dependency": it is not in go.mod or go.sum; marked
  as new.
- Replaced yaml.v3 Node re-encoding with byte splices: a round trip through
  `go.yaml.in/yaml/v3` v3.0.5 with indent 2 changed 632 of 2735 lines of kube-prometheus-stack
  32.0.2 values.yaml and 235 of 1465 of cert-manager v1.17.1 (blank lines dropped, comments
  re-indented). Pinned the module to `go.yaml.in/yaml/v3`, already in the build.
- Dropped the Chart.yaml hold-back: the Bitnami guard needs only the existing annotation
  rewritten, which needs no values; adding an annotation is now a non-goal. Recorded Helm packaging
  order and loader order-independence with source references.
- Added determinism variant B (frozen replacement bytes) and the recommendation; added digest
  stability and single-replica facts.
- Deferred nested `charts/*.tgz`: none in 131 cached charts, never written by `helm package`.
- Added go-containerregistry `name` facts (registry detection, `index.docker.io`, tag dropped by
  `NewDigest`) and the resulting "splice, never re-serialize" rule; added `library/` insertion,
  `{{` guard, alias/merge-key handling, float-looking tags.
- Removed `helm.sh/images` annotation key: not in Helm v3.22.1 or v4.3.2 source.
- Harbor: resolved the robot permission question with source references; switched per-id
  `GET /registries/{id}` to one `GET /registries`.
- Config: removed `_FILE` (unsupported anywhere); chart `extraEnv` for secret refs.
- Tests: bulk check extends `hack/cncf-e2e` instead of a new `hack/popular-charts`; godog flagged
  as a new framework; memory check uses `hack/replay`; counters tied to `DIAG_ADDR`.
- Added risks: pull secrets for private proxy projects, fork-only `proxy_cache_filter_pattern`.

## Implementation notes (2026-11-30)

Where the implementation differs from the text above, and why:

- **Package layout.** `internal/images` holds discovery, rewrite, mapping and pre-warm; `internal/harbor` the
  client, the cached `Source` and the `Provisioner`. Discovery and rewrite are one pass (`RewriteValues`,
  `RewriteChartYAML`) because the splice position check decides between rewriting and reason `escaped`.
- **Variant B covers dependencies too.** `rewriteChart` records every changed entry, the dependency rewrite of
  `Chart.yaml` included; `blob.rewriteHost` is gone. Prepare and blob GET write through the same `copyArchive`
  loop, so a replay produces the same bytes. Layers are deduplicated by served digest plus upstream digest.
  Two details make that hold. compress/flate output depends on where Writes end (a Write ending at window offset
  65535 shifts the window early and loses history a later match needs), and the preparation writes an entry it
  read whole while the replay copies unread entries in the chunks the upstream's decompressor returns, so
  `copyArchive` feeds gzip fixed 32 KiB writes through `blockWriter`. A replaced entry is read whole on GET and
  built with `images.Apply`, the function the preparation used. Entries without data (links, directories) are
  never edited, since giving them `Size` 0 only in the preparation would change their header.
  `TestReplayReproducesPreparation` checks prepared bytes equal replayed bytes for random charts.
- **Failure modes.** A values.yaml fails the image rewrite (chart served with images unchanged, counted, warned)
  when yaml.v3 cannot parse it, when one mapping repeats `registry`, `repository`, `image`, `tag` or `digest`
  (Helm's yaml.v2-based loader keeps the last, a node walk sees both), or when the rewritten file would exceed
  `loader.MaxDecompressedFileSize`. `image_rewrite_failures` counts charts, not references.
- **Null tags.** `tag: ~` and boolean tags count as no tag (found by the bulk check: kyverno rendered `:~`).
- **`implicit-registry-disabled`** is also the reason for a reference without registry next to a sibling
  `registry` key while `REWRITE_IMPLICIT_REGISTRY=true`; Decision 5 has no better reason.
- **Chart digest.** A chart with nothing rewritten keeps the upstream layer digest, but its manifest digest differs
  when the `unmapped` annotation is present (Decision 5). Two acceptance scenarios compared manifest digests; they now
  compare layer digests.
- **Manifest expiry.** A prepared version was served until the first cleanup tick (every 60 s) after
  `MANIFEST_CACHE_TTL`, and a "v"-toggled alias kept an expired record alive, so a mapping change did not reach a
  version after `IMAGE_MAPPING_TTL` plus `MANIFEST_CACHE_TTL`. Version references are now prepared again once
  expired; a manifest digest still resolves until cleanup. `Config.CacheTTL` zero means 60 s. Without image
  rewriting that is a change too, so a refresh that fails is not passed on: an upstream 5xx, timeout or refused
  slot serves the expired record until the cleanup removes it, as before, and the next refresh waits
  `INDEX_ERROR_CACHE_TTL` (`record.retry`), so an outage does not cost one upstream request per pull. A 404, 410
  or 403 replaces the record: the upstream withdrew the version, and before this change the same answer followed
  the next cleanup.
- **Config.** `HARBOR_URL` must be `http(s)://host[:port]`, its host a name with a dot or a port, `localhost` or an
  IPv4 address (it starts every Harbor target), and requires `HARBOR_USERNAME` and `HARBOR_PASSWORD`;
  without credentials `GET /registries` always fails. `PREWARM_CONCURRENCY` is capped at 256.
- **Pre-warm.** A reference with both a tag and a digest is warmed as `PREWARM_REFERENCE` says (Decision 10,
  default by digest); one without tag or digest is warmed as `:latest`, what the runtime pulls. Recently warmed references (10 min) are not queued
  again; a failed one is, by the next chart that hands it over. A failing platform of an index does not stop the
  others. The network code lives in `internal/prewarm`, configured with a
  `func(host) (authn.Authenticator, insecure bool)`; one puller per rewritten reference (shared by its tag and
  digest requests), because a long-lived go-containerregistry puller keeps a reader per repository it saw.

Architecture review rework (2026-11-30):

- **Merge keys.** `<<` merges are resolved once per mapping, and discovery has a work budget (4 Mi steps: nodes
  visited plus keys copied by merges) and checks the preparation's context. A 615-byte merge chain took 2.2 s
  at depth 22 before; depth 30 now takes under 1 ms, and 2000 merges of a 3000-key mapping fail the budget in
  0.3 s. kube-prometheus-stack 94.2.2 uses 0.04% of the budget, a 5 MiB file 0.93%.
- **Panics.** A panic in the rewrite goroutine is recovered. One raised in image code fails the image rewrite:
  the chart is served with its images unchanged. Any other fails the rewrite itself: the chart is served as
  published. `image_rewrite_failures` counts a chart only once it was served without its image rewrite, so a
  chart that is invalid anyway (a `values.yaml` Helm cannot parse) is neither counted nor downloaded twice.
- **Retained memory.** Records hold splices (offset, old length, replacement) per entry, not rewritten files; a
  blob GET reads each replaced entry (at most `loader.MaxDecompressedFileSize`, as the preparation did) and
  applies them. For a 2.7 MB values.yaml the record holds under 100 bytes, before 2.78 MB.
- **YAML memory, measured** (Apple M-series, go1.26): kube-prometheus-stack values.yaml (229 KB) 5.6 ms, 2.7 MB
  and 20.8k allocations per rewrite; a 5 MiB file 123 ms, 69 MB and 434k allocations, 21 MiB live while the
  node tree is held. With `PREPARE_CONCURRENCY=4` that is about 105 MiB at worst, so no extra cap.
- **Repeated preparations.** A version prepared again with the same result does not log or count again
  (SHA-256 of the last report per version, 16384 remembered). Every preparation still hands its rewritten
  references to pre-warming, so a failed pre-warm is retried, and its unmapped hosts to provisioning. Neither
  storms: a version is prepared at most once per `MANIFEST_CACHE_TTL`, the Prewarmer skips references pending or
  warmed in the last 10 minutes, and provisioning spaces its own retries.
- **Private hosts.** Besides Decision 7's IP addresses and single-label hosts, auto-provisioning refuses names
  whose last label is not an ICANN TLD (`golang.org/x/net/publicsuffix`; `kubernetes.default` resolves through
  the pod's search list, `127.1` is an IPv4 shorthand) and the suffixes `.local`, `.internal`, `.svc`, `.lan`,
  `.localdomain`, `.localhost`, `.home.arpa` without `ALLOW_PRIVATE_NETWORKS=true`. A host that is not ASCII LDH
  is refused even with it: Harbor's `net/http` dials the IDNA ASCII form, so `１０.０.０.１` is `10.0.0.1`.
  The Harbor host and the hosts of static targets are refused on any port, since a proxy cache of them would
  route their references through a private project. Hosts and allowlist patterns
  are lowercased and lose trailing dots before every check, so `localhost.` is refused too. Names are not resolved:
  Harbor resolves them later, so a check here could not hold, and the allowlist stays the control.
- **Names.** `rewriteChartYAML` is `rewriteDependencies`; `images.Snapshot` is `images.Mapping` (a host to
  target table, `Source.Mapping`); `Prewarmer.Wait` and `Provisioner.Wait` are gone, the workers stop with the
  serve context.

Bulk check (`hack/cncf-e2e`, sets popular and graduated, 240 charts, 192 rendered, static mirror for docker.io,
quay.io, ghcr.io, registry.k8s.io): walk coverage 93.1% with 24 missed images and 0 doubled registries; with
`REWRITE_IMPLICIT_REGISTRY=true` also 93.1% and 24 missed, but 5 doubled registries in 3 charts (airflow,
artifact-hub, gitea). Cause: the parent chart overrides a subchart's `image.repository` without `registry`, and the
subchart directory's own `registry` is rewritten as well. Implicit rewriting therefore stays off by default
(Decision 3, superseded by decision 21 after decision 20 removed these doubled registries). The missed images are `busybox` and similar in `templates/` test pods, and keys outside the walked set
(`hub` in istio, `name` in jupyterhub and datadog).

Code review rework (2026-12-28):

- **Bounded work on crafted charts.** Key paths were cached for every ancestor of an image map, outside the work
  budget: 4000 levels of 100-byte keys (1.6 KB gzipped) took 818 MB. Paths deeper than 128 keys now fail the
  file's image rewrite and every path byte is charged to the budget; 1500 levels allocate 3 MB. Locating a value
  decoded its line from column 1, quadratic on one-line YAML (a 5.2 MB one-line `images` annotation held a
  preparation slot for 10 minutes); lines now get a mark every 256 characters, and 20000 values on one line take
  under 0.2 s. Registry key paths are deduplicated with a set (100k maps: 16.5 s before, under 1 s). The images
  annotation check indexes values findings by chart directory and first key, charges every finding and prefix it
  looks at (32 bytes each) and checks the context: 20000 annotated subcharts with 20000 parent findings took 22 s
  before, 0.04 s now, and the `global` variant fails the budget in 0.3 s.
- **Registries from another chart, bounded.** Decision 20's search looked through every subchart for each implied
  finding: 20000 subcharts with one finding each took 9.8 s, and aliases multiplied the paths at every level of a
  chain (12 levels of 3 aliases: 1.6 s, growing fourfold per level). Subcharts are now indexed by parent and
  dependency name, aliases are resolved to names through each Chart.yaml (keys stored per subchart made 5000
  subcharts sharing a name with 5000 aliases allocate 5.9 GB), registry paths are held in sets, and every search
  step is charged to the same work budget and checks the context: 20000 subcharts take 0.04 s, the shared aliases
  under 10 ms, and a 40-level alias chain fails the budget in 0.15 s, so the chart is served with its images
  unchanged.
- **Merge keys in Helm's order.** sigs.k8s.io/yaml applies the pairs of a mapping in document order: a later key or
  `<<` overrides an earlier one, and of a `<<` list the earlier entries win. Own keys used to win, so
  `{registry: docker.io, repository: nginx, <<: *quay}` was rewritten as Docker Hub.
- **Shared anchors.** Every image map records the scalars it reads and the edits it wants of them; a scalar whose
  readers disagree is left unchanged, its readers are reported `shared-value`, and the drop spreads through the
  other scalars of a dropped reader. 131 cached real charts give the same report with and without this.
- **gpu-operator layout.** `repository` and `image` in one map compose as `repository/image:version`, the repository
  in the place of a registry key. Before, `docker.io/nvidia` got `library/` and `nvcr.io/nvidia` was reported as
  `nvcr.io/nvidia:<appVersion>`.
- **References found by key next to a registry key** (`images: {registry: quay.io, operator: org/op:v1}`) no longer
  get an implied docker.io, which rendered `quay.io/<target>/org/op:v1`.
