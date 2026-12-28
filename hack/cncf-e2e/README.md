# CNCF charts end-to-end check

`cncf-e2e` takes Helm packages listed on Artifact Hub, pulls each chart through a running proxy and compares each
answer with what the chart repository serves directly. It hits external networks, so it is not wired into CI.

## Input sets

`-set` selects the packages, repeatable or comma separated (default `cncf`). Packages listed by several sets are
checked once; `results.json` records every set that listed a chart.

| Set | Source |
|---|---|
| `cncf` | `GET https://artifacthub.io/api/v1/packages/search?kind=0&cncf=true`, every page. Only repositories Artifact Hub flags as CNCF, which misses many CNCF projects (cert-manager's `charts.jetstack.io`, KEDA, Falco, Linkerd...). |
| `popular` | `GET /api/v1/packages/search?kind=0&sort=stars&limit=60&offset=N` until `-top` (100) distinct packages. `sort` accepts `relevance`, `stars`, `last_updated`; `limit` is at most 60; the total is in the `Pagination-Total-Count` header. |
| `graduated` | Projects with `maturity: graduated` from the landscape2 API `https://landscape.cncf.io/api/projects/all.json` (built from `cncf/landscape` `landscape.yml`), mapped to every Helm repository from `GET /api/v1/repositories/search?kind=0` (all pages), then each matched repository's packages from `GET /api/v1/packages/search?kind=0&repo=<name>`. |

A graduated project maps to an Artifact Hub repository by one of these rules, recorded per repository:
`github-pages` (repository on `<owner>.github.io` for a GitHub owner of the project's landscape repositories),
`organization` (Artifact Hub organization name equals such an owner; only for verified or official repositories and
not for the `helm` organization, which holds ~120 third-party repositories taken over from Helm Hub),
`homepage-domain` (repository host inside the project homepage's domain, except shared hosts such as github.io),
`oci-owner` (OCI repository on ghcr.io, Docker Hub or quay.io under such an owner). Of repositories listing the same
URL, one is kept. Organization matches that fail the verification are listed as unverified and not checked. Projects
no rule matches are listed as unmatched in `summary.md` and `discovery-graduated.json`, never guessed.

Discovery results are cached per set: `discovery.json` (cncf, or `-discovery`), `discovery-popular.json`,
`discovery-graduated.json`. `-refresh` queries again. Artifact Hub answers bursts with HTTP 429; the tool waits and
retries, so the first graduated discovery (about 115 repository pages) takes several minutes.

Per chart (latest version, or every version in the index with `-all-versions`):

1. Upstream reference: `index.yaml` parsed with helm's loader, tarball downloaded from its URL, sha256 computed,
   archive loaded with helm's chart loader.
2. Manifest by tag: media types, `Docker-Content-Digest`, a single layer whose digest and size equal the upstream
   tarball. Manifest by digest: the body is byte-identical to the manifest by tag.
3. Config blob: digest and size match the manifest, name and version match `Chart.yaml`.
4. Layer blob: streamed bytes hash to the upstream digest.
5. `helm pull` and `helm show chart` through the proxy (helm 3; helm 4 prints OCI pull output differently).
6. With `-images` (default on): `helm template` of the pulled archive with default values. Every `image:` string in
   the rendered documents is recorded with its kinds and whether it sits in `containers`, `initContainers` or
   `ephemeralContainers`. A render failure is recorded and does not change the class.

When the manifest's `io.container-registry.chartproxy.images.rewritten` annotation lists rewritten images, the layer is
compared with the manifest instead of the upstream tarball, since the rewrite changes it by design.

Results are classified as:

| Class | Meaning |
|---|---|
| `ok` | every check passed (a note says when the index digest is stale or the first attempt failed) |
| `proxy-bug` | upstream is fine and unchanged, the proxy check failed twice; evidence is recorded |
| `upstream-problem` | index or tarball unreachable, 4xx/5xx, missing entry or invalid archive |
| `not-applicable` | OCI-only repository or OCI/non-https download URL, which the proxy does not convert |

Rendered images are classified with the manifest annotations `io.container-registry.chartproxy.images.rewritten`
and `.images.unmapped` and the mirrors. `-mirrors` takes the proxy's `IMAGE_MIRRORS` value
(`<registry host>=<target>,...`): its targets count as rewritten, and it tells which registries the proxy maps.
`-mirror-target` adds a target host or prefix without a source (repeatable). Without either, the hosts of the rewritten
annotation's `to` values are the targets.

| Image class | Meaning |
|---|---|
| `rewritten` | starts with a mirror target and is not `doubled-registry` or `wrong-reference` |
| `unmapped` | listed in the unmapped annotation (full reference, repository, or a registry-only entry it starts with), registry not mirrored; an `implicit-registry-disabled` entry also matches the rendered path after its registry, which the templates take from another key |
| `unmapped-mirrored` | listed in the unmapped annotation although `-mirrors` maps its registry: a miss, the reason says why |
| `missed` | not in either annotation: a gap in static discovery. With `-mirrors`, also every image of a chart without annotations |
| `doubled-registry` | a registry host repeats inside the path, e.g. `harbor.example.com/quay-proxy/quay.io/...` or `registry.k8s.io/harbor.example.com/...`. The path of a mirror target given with `-mirrors` or `-mirror-target` is not searched (without them the targets are only the hosts of the rewritten annotation's `to` values), and an image that, with the target replaced by its registry, is an image the upstream chart renders is `rewritten` (a namespace with a dot, as in `gcr.io/google.com/...`) |
| `wrong-reference` | starts with a `-mirrors` target, but with the target replaced by its registry it is no image the upstream chart renders: the rewrite changed more than the registry. When targets overlap, every target that starts it is tried. Checked for charts with rewritten images, by rendering the upstream tarball too; such an image is reclassified from `rewritten` and not counted as rewritten |
| `no-rewrite-info` | the manifest has neither annotation and the run has no `-mirrors`, e.g. a proxy without image rewriting (baseline run) |

An image is mirrored when `-mirrors` maps its registry (implicit references count as `docker.io`) or when a mirror
target starts it or sits inside its path. A known registry inside the path of an unmapped registry, such as
`ghcr.io/org/docker.io/tool`, is `doubled-registry` but not mirrored. Two numbers come out of this:

- **Rewrite coverage** = mirrored images that were rewritten / all mirrored images. It needs `-mirrors`. A mirrored
  `doubled-registry` image counts as not rewritten. This is what a cluster with only the mirrored
  registries reachable experiences.
- **Discovery coverage** = images classified `rewritten`, `unmapped`, `unmapped-mirrored`, `doubled-registry` or
  `wrong-reference` / images of those classes plus `missed`, over charts with rewrite info or, with `-mirrors`, all
  rendered charts. The classes come from the annotations and the mirror targets, so an image that starts with a
  target counts as discovered even when no annotation lists it.

Every mirrored image that was not rewritten gets a cause: `unmapped: <reason>`, `not discovered: helm test hook`
(only in resources annotated `helm.sh/hook: test`), `not discovered`, `doubled-registry`, or
`rewritten to a different reference`. `summary.md` counts them.

A failed proxy check is repeated after `-retry-delay` (default 35s, longer than the proxy's default 30s
`INDEX_ERROR_CACHE_TTL`; raise it for a proxy configured with a longer TTL), then the upstream is checked again; only a
failure that repeats against an unchanged upstream counts as `proxy-bug`.

## Run

```shell
go build -o .bin/cncf-e2e ./hack/cncf-e2e
docker build --target debug -t chartproxy:local .
docker run -d --name chartproxy-e2e --memory=1g --memory-swap=1g \
  -p 127.0.0.1:19100:9000 -p 127.0.0.1:19101:9001 -e DIAG_ADDR=0.0.0.0:9001 chartproxy:local

.bin/cncf-e2e -proxy http://127.0.0.1:19100 -diag http://127.0.0.1:19101 -target docker:chartproxy-e2e \
  -helm /path/to/helm3 -out cncf-e2e-out -label "$(git rev-parse --short HEAD)"
```

`task app:e2e-cncf HELM=/path/to/helm3` runs the tool against a proxy already listening on `PROXY`
(default `http://127.0.0.1:19100`). `task app:e2e-popular HELM=/path/to/helm3` runs the `popular,graduated` sets
(`SETS=` to change) into `popular-e2e-out`; pass `-- -mirrors docker.io=harbor.example.com/dockerhub-proxy,...` with the proxy's `IMAGE_MIRRORS` for the
image classes and rewrite coverage.

Output in `-out`: `discovery.json` (Artifact Hub result, reused on later runs unless `-refresh`), `results.json`
(one row per chart with sets, digests, evidence and rendered images, plus `image_stats` per set and `all`) and
`summary.md` (counts per class, image stats per set with rewrite and discovery coverage, miss causes, missed and
doubled images, a per-chart image table with rendered, discovered and rewritten counts, the graduated mapping, every non-ok row, memory, wall time).

Memory: with `-target docker:<container>` the tool samples the cgroup working set every 500ms and reads
`memory.peak` and `OOMKilled` at the end; with `-diag` it records Go heap and the proxy's expvar counters. Restart
the container before a run so the peak belongs to that run.

Useful flags: `-only <regexp>` on `<repo URL>/<chart>`, `-concurrency` (8), `-per-host` (2), `-deprecated`,
`-timeout` (3m per request or helm command).
