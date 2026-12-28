# Image proxying reference

> [!NOTE]
> Available since app v2.1.0 and chart 2.1.0. New here? Start with the [user guide](image-proxying.md). The design is in
> [design/image-proxying-plan.md](design/image-proxying-plan.md).

The proxy can rewrite the container image references inside a chart, so that a cluster installing the chart
pulls its images through a pull-through cache, such as a Harbor proxy cache project, instead of from the upstream
registries.

Contents:

1. [Concepts and how it works](#1-concepts-and-how-it-works)
2. [Quick start with a static mirror](#2-quick-start-with-a-static-mirror)
3. [Harbor proxy cache integration](#3-harbor-proxy-cache-integration)
4. [Inspecting what was rewritten](#4-inspecting-what-was-rewritten)
5. [Bitnami charts and the images annotation guard](#5-bitnami-charts-and-the-images-annotation-guard)
6. [Registry inside repository and tags from appVersion](#6-registry-inside-repository-and-tags-from-appversion)
7. [Implicit docker.io images](#7-implicit-dockerio-images)
8. [Pre-warming the cache](#8-pre-warming-the-cache)
9. [Auto-provisioning proxy cache projects](#9-auto-provisioning-proxy-cache-projects)
10. [Deploying with the Helm chart](#10-deploying-with-the-helm-chart)
11. [Limitations and troubleshooting](#11-limitations-and-troubleshooting)
12. [Configuration reference](#12-configuration-reference)

Placeholders used throughout: `chartproxy.example.com` is the proxy, `harbor.example.com` is the Harbor instance
(or any registry mirror), `charts.example.com` is a classic chart repository you control.

## 1. Concepts and how it works

### The problem

A chart pulled through the proxy is fetched from the proxy, but the images it deploys are not. `values.yaml`
names them with their upstream registry:

```yaml
image:
  repository: quay.io/jetstack/cert-manager-controller
```

The kubelet then pulls from `quay.io`. A cluster without internet access fails with `ImagePullBackOff`; a
regulated cluster pulls software that bypassed the registry where it is scanned, signed off and retained. Fixing
this by hand means overriding every image value of every chart on every upgrade.

### The mechanism

When `REWRITE_IMAGES=true`, every chart version the proxy prepares goes through four steps:

1. **Discover.** The proxy walks `values.yaml` of the chart and of every subchart directory under `charts/`, and
   collects image references from the keys `registry`, `repository`, `image`, `tag` and `digest`, including
   single-string forms such as `image: "ghcr.io/x/y:1"`, and from the other layouts listed in
   [Supported layouts](#supported-layouts). YAML anchors, aliases and `<<` merge keys are followed; merge keys
   resolve as Helm resolves them, in document order, so a later key or `<<` overrides an earlier one and of a
   `<<` list the earlier entries win.
   It also reads the `images`, `artifacthub.io/images` and `helm.sh/images` annotations of `Chart.yaml`.
2. **Map.** Each reference's registry host is looked up in the mapping, a table of
   `upstream registry host -> target`. A target is `host[:port][/path]`, for example
   `harbor.example.com/quay-proxy`. Its host is a name or an IPv4 address; a bracketed IPv6 address such as
   `[fd00::1]:5000` is refused, because spliced into `values.yaml` it would start a YAML flow sequence. The mapping comes from `IMAGE_MIRRORS` (static), from Harbor discovery, or
   both. Docker Hub is always keyed as `docker.io`; `index.docker.io`, `registry-1.docker.io` and `hub.docker.com` fold
   into it. Hosts are compared lowercased and without trailing dots, so `QUAY.IO./x` uses the `quay.io` entry.
3. **Rewrite.** For every mapped reference the proxy replaces only the registry part of the original text, in
   place. The repository path, tag and digest stay unchanged, and comments, blank lines and formatting of
   `values.yaml` stay as they were. An `images` annotation in `Chart.yaml` and an `Images.lock` are rewritten with
   the same mapping. The served OCI manifest gets two annotations that list what was rewritten and what was not.
4. **Pre-warm (optional).** After the chart is served, the proxy requests the rewritten image manifests (and
   optionally blobs) through the targets, so the cache is filled before the first install.

Example, with `quay.io` mapped to `harbor.example.com/quay-proxy`:

| | Value in `values.yaml` | Rendered image |
|---|---|---|
| Before | `repository: quay.io/jetstack/cert-manager-controller` | `quay.io/jetstack/cert-manager-controller:v1.17.1` |
| After | `repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller` | `harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1` |

### Supported layouts

Discovery is static: the proxy reads `values.yaml` and never renders the chart. These layouts are recognized. In
the examples, `quay.io` and `ghcr.io` are mapped.

| Layout | Example (chart) | What is rewritten |
|---|---|---|
| `repository` or `image` string, optional `registry`, `tag`, `digest` | `image: {registry: docker.io, repository: bitnami/valkey}` | the registry part, in `registry` or at the start of the string |
| `name` instead of `repository`, when the map is an image: a sibling `registry`, `repository`, `tag`, `digest` or `hub` key, or the map's own key is `image` or ends in `Image` | linkerd `proxy.image.name: cr.l5d.io/linkerd/proxy`; dapr-dashboard `registry: docker.io/daprio` + `name: dashboard` | as for `repository`. A `name` without a host is never treated as Docker Hub: the templates prepend a registry from another key |
| `hub` string next to `image` (istio) | ztunnel `hub: docker.io/istio`, `image: ztunnel` | the host in `hub` |
| `defaultRegistry` next to an empty or null `registry` (kyverno) | `registry: ~`, `defaultRegistry: ghcr.io`, `repository: kyverno/readiness-checker` | the host in `defaultRegistry` |
| Registry-only keys, exact paths: top-level `imageRegistry` and `defaultRegistry`; `global.imageRegistry`, `global.registry`, `global.image.registry`; `global.hub` at any depth | cert-manager 1.21 `imageRegistry: quay.io`; linkerd-viz `defaultRegistry: cr.l5d.io/linkerd`; dapr `global.registry: ghcr.io/dapr`; ingress-nginx `global.image.registry`; istiod `_internal_defaults_do_not_set.global.hub` | the host of the value; a path such as `/dapr` stays |
| Static registry with a templated `tag` or `digest` | grafana `registry: docker.io`, `tag: "{{ .Chart.AppVersion }}-distroless"` | the registry; the reference is reported without the templated part |
| Camel-case key ending in `Image` holding a reference | linkerd `controllerImage: cr.l5d.io/linkerd/controller`, `pauseImage: "registry.k8s.io/pause:3.2"`; headlamp `baseImage: node:lts-alpine` | the registry part of the string |
| Reference strings as children of an `image` or `images` map that is no image itself, optional shared `tag` | cubefs `image.csi_driver: ghcr.io/cubefs/cfs-csi-driver:3.2.0.150.0`; keda-add-ons-http `images.operator: ghcr.io/kedacore/http-add-on-operator` | the registry part of the string |
| `registry` without a host, a Docker Hub namespace | linkerd-viz `prometheus.image.registry: prom` | unless `REWRITE_IMPLICIT_REGISTRY=false`: the target is inserted, `prom` becomes `<target>/prom` |
| `repository` and `image` strings in one map, rendered `repository/image:version` (gpu-operator); `version` is the tag when there is no `tag` key | gpu-operator `toolkit: {repository: nvcr.io/nvidia/k8s, image: container-toolkit, version: v1.20.3}` | the host in `repository`; a `repository` without a host is a Docker Hub namespace as for `registry`, an empty one a registry left to the user (`implicit-registry-disabled`). With a `registry` key as well, or an `image` with a host, the map is reported as `ambiguous-image-keys` |

For the two key-shape layouts a string counts as a reference only when it has a registry host, or a tag or digest:
`defaultImage: default` is not one. Without a host it follows the implicit docker.io rule
([chapter 7](#7-implicit-dockerio-images)), which treats a `registry`, `hub` or `defaultRegistry` key of the map the
string sits in as a sibling: `images: {registry: quay.io, operator: org/operator:v1.2}` may render as
`{{ .registry }}/{{ .operator }}`.

These look similar and are deliberately **not** rewritten:

| Value | Why |
|---|---|
| kyverno `config.defaultRegistry: docker.io` | the registry kyverno's policies mutate image references to, not an image of the chart |
| external-dns `registry: txt` | the DNS ownership registry type |
| traefik `hub:` map | Traefik Hub settings, not a registry |
| `imageRegistry`, `defaultRegistry` or `registry` anywhere else, such as `component.imageRegistry` or a top-level `image.registry` without a repository | registry-only keys are matched by exact path, never by name suffix |
| A registry-only key holding Docker Hub without a namespace, such as `defaultRegistry: docker.io` | an official image needs `library/` inside a repository the key does not show; reported with reason `docker-hub-registry-only` when `docker.io` is mapped, `no-mapping` otherwise |
| Images written in `templates/`, container arguments, ConfigMap or CRD fields | discovery reads `values.yaml` only |

### Rules that hold for every chart

- Rewriting is process-wide. Prepared charts are cached and shared by all clients, so there is no per-request
  switch, the same as `REWRITE_DEPENDENCIES`.
- Registries without a mapping are left untouched and reported.
- The repository path is never flattened or shortened. `quay.io/jetstack/x` becomes `<target>/jetstack/x`.
- A Docker Hub repository with a single path segment gets `library/` inserted: `docker.io/nginx` becomes
  `harbor.example.com/dockerhub-proxy/library/nginx`.
- A value shared through a YAML anchor is rewritten only when every image map that reads it needs the same
  rewrite of it. `a: {registry: docker.io, repository: &r nginx}` needs `library/` in `r`, which
  `b: {registry: quay.io, repository: *r}` must not get; both, and every map that shares another value with one of
  them, are left unchanged and reported with reason `shared-value`.
- Registries or repositories containing `{{` (templates), block scalars, and values with escape sequences in the
  registry part are skipped and reported. A templated `tag` or `digest` does not stop the rewrite of a static
  registry. Values containing `://` are URLs, not image references, and are ignored.
- Images that appear only inside `templates/`, not in `values.yaml`, are not discovered and not rewritten.
- A chart in which nothing was rewritten is served byte for byte as upstream: its chart layer has the same digest
  as with rewriting disabled. The manifest digest still differs when the manifest lists unmapped references.
- A chart in which image rewriting fails is served with its images unchanged, with a warning in the log; with
  `REWRITE_DEPENDENCIES=true` its dependencies are still rewritten. A chart is never refused because of image
  rewriting. Rewriting fails when `values.yaml` does not parse with the proxy's YAML parser although Helm's parses
  it, or when one mapping repeats one of the keys `registry`, `repository`, `image`, `tag` or `digest`: which value Helm uses then depends
  on its YAML parser, so the proxy does not guess. It also fails when a key path in `values.yaml` is deeper than 128
  keys, or when discovery in one file exceeds its work budget (4 Mi steps: nodes visited, keys copied by merges and
  bytes of key paths), which only crafted charts reach. As a safety net, every file the rewrite changed is parsed again
  with Helm's YAML parser; a file that no longer parses fails the image rewrite of the chart the same way.
- A chart whose `values.yaml` Helm cannot parse is invalid with or without image rewriting. It is answered with
  `502` as with `REWRITE_IMAGES=false`, after a single download, and does not count as an image rewrite failure.
- A rewritten chart has a different digest than the upstream chart.

## 2. Quick start with a static mirror

**Goal:** pull cert-manager through the proxy with its `quay.io` images pointed at a mirror, without Harbor.

**Prerequisites:** Docker, Helm 3.8 or later, `jq`, outbound HTTPS to `charts.jetstack.io`. The mirror host does
not have to exist to follow this chapter; nothing pulls an image.

### Steps

1. Pull the chart without rewriting, for reference:

   ```bash
   docker run --rm -d --name chartproxy -p 9000:9000 \
     8gears.container-registry.com/library/helm-charts-oci-proxy:latest
   helm template cm oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http \
     | grep -E 'image: |solver-image'
   helm pull oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http
   docker rm -f chartproxy
   ```

2. Start the proxy with rewriting and one static mapping:

   ```bash
   docker run --rm -d --name chartproxy -p 9000:9000 \
     -e REWRITE_IMAGES=true \
     -e IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy \
     8gears.container-registry.com/library/helm-charts-oci-proxy:latest
   ```

3. Render the chart again:

   ```bash
   helm template cm oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http \
     | grep -E 'image: |solver-image'
   ```

### Expected result

Step 1 prints:

```
          image: "quay.io/jetstack/cert-manager-cainjector:v1.17.1"
          image: "quay.io/jetstack/cert-manager-controller:v1.17.1"
          - --acme-http01-solver-image=quay.io/jetstack/cert-manager-acmesolver:v1.17.1
          image: "quay.io/jetstack/cert-manager-webhook:v1.17.1"
          image: "quay.io/jetstack/cert-manager-startupapicheck:v1.17.1"
```

Step 3 prints:

```
          image: "harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector:v1.17.1"
          image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
          - --acme-http01-solver-image=harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver:v1.17.1
          image: "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
          image: "harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck:v1.17.1"
```

### Verify

- No rendered image in step 3 starts with `quay.io/`.
- `helm pull ... --version 1.17.1 --plain-http` against the rewriting proxy reports a different `Digest:` than
  in step 1.
- The unpacked `cert-manager/values.yaml` differs from the upstream file only on the five `repository:` lines:

  ```bash
  mkdir up rw
  tar xzf cert-manager-1.17.1.tgz -C up   # from step 1
  helm pull oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http --untar -d rw
  diff up/cert-manager/values.yaml rw/cert-manager/values.yaml | grep -c '^>'   # 5
  ```

### Repository prefixes

A key of `IMAGE_MIRRORS` can carry a repository path after the host. The rule then applies to the repositories below
that path, and its target replaces host and path together. The target `-` excludes a host or prefix from rewriting:

```bash
IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,docker.io/bitnami=harbor.example.com/dockerhub-proxy/bitnamilegacy,quay.io/internal=-
```

| Reference | Becomes |
|---|---|
| `docker.io/grafana/grafana:11` | `harbor.example.com/dockerhub-proxy/grafana/grafana:11` |
| `docker.io/bitnami/redis:7` | `harbor.example.com/dockerhub-proxy/bitnamilegacy/redis:7` |
| `docker.io/bitnamiold/redis:7` | `harbor.example.com/dockerhub-proxy/bitnamiold/redis:7` |
| `quay.io/internal/tool:1` | unchanged, listed in `unmapped` with reason `excluded` |
| `quay.io/other/tool:1` | unchanged with reason `no-mapping`, or as Harbor discovery maps `quay.io` |

- The longest matching prefix wins, whatever the order of the entries and also over a host that Harbor discovery
  maps. Only whole path segments match: `docker.io/bitnami` does not apply to `docker.io/bitnamiold`.
- A prefix can name one repository: `docker.io/bitnami/redis=harbor.example.com/dockerhub-proxy/valkey/valkey`. The
  target then needs a path. Tags and digests are kept, so the target has to hold the same ones.
- An official Docker Hub image is matched as `docker.io/library/<name>`. `docker.io/nginx` is the namespace `nginx`,
  not the image `nginx`.
- The `images` annotations and `Images.lock` follow the same rules.

Charts often write registry and repository in two keys. When a prefix reaches into the repository, both change: the
repository key gets as many trailing segments of the target as the prefix covers there, the registry key the rest.
With the rules above, `registry: docker.io` and `repository: bitnami/redis` become
`registry: harbor.example.com/dockerhub-proxy` and `repository: bitnamilegacy/redis`. Overriding only one of the two
keys at install time (`--set image.registry=...`) then combines it with the rewritten other one.

A rule is not applied where the proxy cannot tell which images it hits, or where another value would be combined with
half of it. The reference then stays as published and is listed in `unmapped`:

| Case | Reason |
|---|---|
| a registry-only key such as `global.imageRegistry: docker.io` while longer `docker.io/...` rules exist | `prefix-rule` |
| the chart, or a parent's `global`, has a chart-wide registry, and the rule changes the repository key | `prefix-rule` |
| a parent chart overrides only the registry or only the repository of a subchart's image, and rules exist below the registry | `prefix-rule` |
| the prefix is a whole repository and the target has no path | `prefix-rule` |
| two images share a key through a YAML anchor and need different values in it | `shared-value` |

Without prefixes and exclusions in `IMAGE_MIRRORS` nothing of this section applies.

### Misconfiguration is rejected at start

`REWRITE_IMAGES=true` needs at least one mapping source (`IMAGE_MIRRORS` or `HARBOR_URL`). Without one the proxy
does not start:

```bash
docker run --rm -e REWRITE_IMAGES=true 8gears.container-registry.com/library/helm-charts-oci-proxy:latest
echo $?   # non-zero; the log names REWRITE_IMAGES
```

The same holds for an `IMAGE_MIRRORS` key that is not a host with an optional repository prefix (`https://quay.io=...`,
`quay.io/Jetstack=...`) or a target that is neither `-` nor `host[:port][/path]` with a host name or IPv4 address (a bracketed IPv6 host is refused).
A key host and a target host must have a dot or a port, or be `localhost`: a reference that starts with a single-label
host such as `mirror/cache/app` is a Docker Hub repository, so such a target pulls from Docker Hub and such a key never
matches. `HARBOR_URL` follows the target rule: a bracketed IPv6 host is refused, and so is a single-label host without
a port other than `localhost`, such as `http://harbor`.
Every invalid value is reported, not only the first.

## 3. Harbor proxy cache integration

**Goal:** let the proxy read its mapping from Harbor, so that every proxy cache project in Harbor is used
without listing it in `IMAGE_MIRRORS`.

**Prerequisites:** a Harbor instance at `https://harbor.example.com`, a Harbor administrator account for the
setup steps, `curl` and `jq`.

### How the mapping is derived

The proxy lists all Harbor projects, keeps the proxy cache projects (projects with a registry endpoint), and
maps the host of each project's endpoint URL to `<HARBOR_URL host>/<project name>`. A project `quay-proxy` whose
endpoint is `https://quay.io` yields `quay.io -> harbor.example.com/quay-proxy`. The list is cached for
`IMAGE_MAPPING_TTL` seconds (default `300`). If `IMAGE_MIRRORS` names the same upstream host, the static entry
wins; its longer prefixes apply on top of the discovered host, and `quay.io=-` turns a discovered host off. When
Harbor has several proxy cache projects for one upstream, the oldest is used; name another one in `IMAGE_MIRRORS`.

### Steps

1. Create a registry endpoint and a proxy cache project for each upstream. In the UI: *Administration >
   Registries > New Endpoint*, then *Projects > New Project* with *Proxy Cache* enabled and the endpoint
   selected. With the API:

   ```bash
   H=https://harbor.example.com; A="admin:<admin password>"
   curl -fsu "$A" -X POST "$H/api/v2.0/registries" -H 'Content-Type: application/json' \
     -d '{"name":"quay","type":"docker-registry","url":"https://quay.io","insecure":false}'
   QUAY_ID=$(curl -fsu "$A" "$H/api/v2.0/registries?q=name%3Dquay" | jq '.[0].id')
   curl -fsu "$A" -X POST "$H/api/v2.0/projects" -H 'Content-Type: application/json' \
     -d "{\"project_name\":\"quay-proxy\",\"registry_id\":$QUAY_ID,\"metadata\":{\"public\":\"true\"}}"
   ```

   Use type `docker-registry` for quay.io: Harbor has a `quay` adapter, but it is not in
   `PERMITTED_REGISTRY_TYPES_FOR_PROXY_CACHE`, so creating the project fails with
   `unsupported registry type quay`.

   Repeat for other upstreams, for example `docker-hub` / `https://hub.docker.com` as `dockerhub-proxy`, or
   `docker-registry` / `https://registry.k8s.io` as `k8s-proxy`. The `hub.docker.com` endpoint URL folds into
   `docker.io`, so `dockerhub-proxy` serves every `docker.io` image. Public projects avoid image pull secrets in
   the cluster, see [chapter 11](#private-proxy-cache-projects-need-image-pull-secrets).

2. Create a system robot with exactly two permissions, `project:list` and `registry:list`. Without
   `project:list` Harbor returns only public projects and projects the robot is a member of; without
   `registry:list` the proxy cannot resolve endpoint URLs.

   ```bash
   curl -fsu "$A" -X POST "$H/api/v2.0/robots" -H 'Content-Type: application/json' -d '{
     "name": "chartproxy-images", "level": "system", "duration": -1,
     "permissions": [{"kind": "system", "namespace": "/", "access": [
       {"resource": "project",  "action": "list"},
       {"resource": "registry", "action": "list"}]}]}' | tee robot.json
   ```

   `robot.json` holds `name` (for example `robot$chartproxy-images`) and `secret`.

3. Start the proxy with Harbor discovery:

   ```bash
   docker run --rm -d --name chartproxy -p 9000:9000 \
     -e REWRITE_IMAGES=true \
     -e HARBOR_URL=https://harbor.example.com \
     -e HARBOR_USERNAME="$(jq -r .name robot.json)" \
     -e HARBOR_PASSWORD="$(jq -r .secret robot.json)" \
     8gears.container-registry.com/library/helm-charts-oci-proxy:latest
   ```

4. Render cert-manager as in chapter 2:

   ```bash
   helm template cm oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http \
     | grep -E 'image: |solver-image'
   ```

### Expected result

- Step 2 works for the robot: `curl -fsu "<robot name>:<secret>" "$H/api/v2.0/projects?page_size=100"` lists
  `quay-proxy` with a `registry_id` greater than 0, and `curl -fsu "<robot name>:<secret>" "$H/api/v2.0/registries"`
  lists the endpoint with `"url": "https://quay.io"`.
- Step 4 prints the same five lines as step 3 of chapter 2, with `IMAGE_MIRRORS` unset.

### Verify

- Delete the `quay-proxy` project in Harbor. After at most `IMAGE_MAPPING_TTL` plus `MANIFEST_CACHE_TTL`
  seconds (mapping cache plus prepared chart cache, defaults 300 + 60), the same `helm template` prints
  `quay.io/...` again and `quay.io` is listed as unmapped (see [chapter 4](#4-inspecting-what-was-rewritten)).
- Make Harbor unreachable. Charts are still served: with the last mapping that was read successfully, or, if
  there was none, with `IMAGE_MIRRORS` only. The counter `harbor_mapping_errors` increases (see
  [chapter 4](#counters)).

## 4. Inspecting what was rewritten

**Goal:** see, for a given chart version, which images were rewritten and which were not, without unpacking it.

**Prerequisites:** a proxy with `REWRITE_IMAGES=true` (chapter 2 or 3), `curl`, `jq`. `oras` or `crane` are
optional.

### Annotation format

The OCI manifest the proxy serves carries two annotations. Each value is a JSON string.

| Annotation | Content |
|---|---|
| `io.container-registry.chartproxy.images.rewritten` | list of `{"from": "<original reference>", "to": "<rewritten reference>"}`, one entry per distinct pair; a reference found in both `values.yaml` and the `images` annotation appears once. A registry-only key appears as its value, `{"from": "quay.io", "to": "harbor.example.com/quay-proxy"}` or `{"from": "ghcr.io/dapr", "to": "harbor.example.com/ghcr-proxy/dapr"}`, and a reference with a templated tag or digest without them |
| `io.container-registry.chartproxy.images.unmapped` | list of `{"from": "<reference or path>", "reason": "<reason>"}` |

An entry of either list has `"tagAssumed": true` when no value states the tag and the proxy filled in the chart's
`appVersion`. That is a guess: the proxy does not render the chart and asks no registry while it serves one. Most
charts render `appVersion` as it is, but metrics-server 3.14.0 renders `v0.9.0` for `appVersion: 0.9.0`, and the
untagged `kubectl` image of kube-prometheus-stack follows the Kubernetes version. The registry, repository and
rewrite of such an entry are certain; only its tag is not. Without the field the tag, or its absence, is what the
chart states. When another place of the chart states the same reference with that same tag, the entry is not marked; a
reference stated with another tag is an entry of its own.

`paths` lists where in `values.yaml` the reference was found, as the key path of the string that names the image:
`webhook.image.repository`, `controllerImage`, `global.imageRegistry`, `sidecars[0].image`. A path in a subchart's
`values.yaml` starts with the subchart's directory, as in `charts/grafana:image.repository`; to override it from the
parent chart, replace that prefix with the name or alias of the dependency: `--set grafana.image.repository=...`. A
reference that occurs in several places is still one entry and lists them all, one per YAML alias that uses it. An
entry has no `paths` when the reference is only in an annotation of `Chart.yaml` or in `Images.lock`. An entry lists at most 8 paths, a path of more
than 256 bytes is left out, and all paths of a chart together take at most 64 KiB; beyond that paths are dropped,
never entries.

Reasons in `unmapped`:

| Reason | Meaning |
|---|---|
| `no-mapping` | the registry has no entry in the mapping |
| `template` | the value contains `{{` |
| `block-scalar` | the value is a YAML block scalar |
| `escaped` | the registry part contains an escape sequence |
| `implicit-registry-disabled` | the reference has no registry and `REWRITE_IMPLICIT_REGISTRY=false`, or its registry comes from another key: a sibling `registry` key (also of the map a reference found by its key sits in), an empty `repository` next to `image`, a registry-only key, or the same image map in a parent chart or subchart (chapter 7) |
| `nested-archive` | `from` is a `charts/*.tgz` archive inside the chart; it is passed through unchanged |
| `images-annotation` | the chart's `images` annotation could not be rewritten to match its rewritten `values.yaml` (chapter 5), so none of the chart's images was rewritten |
| `docker-hub-registry-only` | `from` is the value of a registry-only key that names Docker Hub without a namespace, and `docker.io` is mapped; see [Supported layouts](#supported-layouts) |
| `excluded` | an `IMAGE_MIRRORS` entry with the target `-` covers it ([Repository prefixes](#repository-prefixes)) |
| `prefix-rule` | a repository prefix of `IMAGE_MIRRORS` may apply, but the rewrite could send images elsewhere ([Repository prefixes](#repository-prefixes)) |
| `shared-value` | the registry or repository is a YAML anchor that another image map reads and needs rewritten differently or not at all ([Rules](#rules-that-hold-for-every-chart)) |
| `ambiguous-image-keys` | the map has `registry`, `repository` and `image` strings, or `repository` and an `image` with a host; `from` joins them without tag |

A registry-only key without a mapping is listed with its value, for example
`{"from": "cr.l5d.io/linkerd", "reason": "no-mapping"}`; auto-provisioning (chapter 9) sees its host. Images whose
`name` lacks a host, such as cert-manager's `name: cert-manager-controller`, are listed as
`implicit-registry-disabled`: the rendered image takes its registry from a registry-only key, which has its own
entry.

An annotation is omitted when its list is empty. With `REWRITE_IMAGES=false` neither is present. Only the proxy
sets annotations starting with `io.container-registry.chartproxy.`: the chart's own `Chart.yaml` annotations with
that prefix are not copied to the manifest.

### Steps

```bash
P=localhost:9000
M=$(curl -fs -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
  "http://$P/v2/charts.jetstack.io/cert-manager/manifests/1.17.1")
echo "$M" | jq -r '.annotations["io.container-registry.chartproxy.images.rewritten"] | fromjson'
echo "$M" | jq -r '.annotations["io.container-registry.chartproxy.images.unmapped"] // "[]" | fromjson'
```

With oras or crane:

```bash
oras manifest fetch --plain-http localhost:9000/charts.jetstack.io/cert-manager:1.17.1 | jq .annotations
crane manifest --insecure localhost:9000/charts.jetstack.io/cert-manager:1.17.1 | jq .annotations
```

### Expected result

With the setup of chapter 2, the `rewritten` list contains:

```json
[
  {"from": "quay.io/jetstack/cert-manager-controller:v1.17.1",
   "to": "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1", "tagAssumed": true,
   "paths": ["image.repository"]},
  {"from": "quay.io/jetstack/cert-manager-webhook:v1.17.1",
   "to": "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1", "tagAssumed": true,
   "paths": ["webhook.image.repository"]},
  {"from": "quay.io/jetstack/cert-manager-cainjector:v1.17.1",
   "to": "harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector:v1.17.1", "tagAssumed": true,
   "paths": ["cainjector.image.repository"]},
  {"from": "quay.io/jetstack/cert-manager-acmesolver:v1.17.1",
   "to": "harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver:v1.17.1", "tagAssumed": true,
   "paths": ["acmesolver.image.repository"]},
  {"from": "quay.io/jetstack/cert-manager-startupapicheck:v1.17.1",
   "to": "harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck:v1.17.1", "tagAssumed": true,
   "paths": ["startupapicheck.image.repository"]}
]
```

and the `unmapped` list is empty.

Restart the proxy with `IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy` only. Now `rewritten` is
empty and `unmapped` has five entries with reason `no-mapping`, one per `quay.io/jetstack/...` reference. The
chart layer digest equals the one with `REWRITE_IMAGES=false`; the manifest digest differs, because the manifest
carries the `unmapped` annotation.

### Verify

- Every `to` value equals its `from` value with the mapped registry host, or the prefix of a prefix rule, replaced by the target; the remainder
  of the string is identical.
- Every image `helm template` renders from a `rewritten` entry without `tagAssumed` equals that entry's `to`, unless
  its template composes the tag (adds a suffix such as `-distroless`). With `tagAssumed` compare the repository; the
  rendered tag can differ.

### Counters

With `DIAG_ADDR` set, `/debug/vars` exposes counters of image references: `images_rewritten`, `images_unmapped`,
and for pre-warming `prewarm_requests`, `prewarm_failures`, `prewarm_dropped` (chapter 8). `image_rewrite_failures`
counts charts served with their images unchanged because their image rewrite failed, and `harbor_mapping_errors` failed reads of the Harbor mapping:

```bash
docker run --rm -d --name chartproxy -p 9000:9000 -p 127.0.0.1:9001:9001 -e DIAG_ADDR=0.0.0.0:9001 \
  -e REWRITE_IMAGES=true -e IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy \
  8gears.container-registry.com/library/helm-charts-oci-proxy:latest
helm pull oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http
curl -s 127.0.0.1:9001/debug/vars | jq '{images_rewritten, images_unmapped, image_rewrite_failures}'
```

After pulling cert-manager 1.17.1 once into a fresh proxy, `images_rewritten` is `5` and `images_unmapped` is
`0`. The log has one line for
the chart with its counts, not one line per image.

## 5. Bitnami charts and the images annotation guard

**Goal:** install a Bitnami chart with rewritten images without disabling its image verification.

**Prerequisites:** Helm, `yq`, a proxy with `docker.io` mapped, for example
`IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy`. A classic chart repository that serves the chart
as a `.tgz` over HTTPS; this chapter uses `https://charts.example.com/bitnami` serving Bitnami `valkey` 2.2.3.

> [!IMPORTANT]
> `https://charts.bitnami.com/bitnami/index.yaml` lists recent Bitnami chart versions only as
> `oci://registry-1.docker.io/bitnamicharts/...` URLs. The proxy answers those versions with 404, as it does
> today, because there is no tarball to convert. Valkey 2.0.2 is the newest valkey `.tgz` listed there, and it does
> not contain the guard. Charts with the guard reach the proxy through a repository you host. If that repository
> resolves to a private address, set `ALLOW_PRIVATE_NETWORKS=true`.

### Why Bitnami charts need special handling

Recent Bitnami charts call `common.errors.insecureImages` from `NOTES.txt`. It compares each rendered image with
the chart's own `images` annotation in `Chart.yaml`. Overriding only `image.registry` makes the install fail:

```bash
helm template v oci://chartproxy.example.com/charts.example.com/bitnami/valkey --version 2.2.3 \
  --set image.registry=harbor.example.com/dockerhub-proxy   # against a proxy with REWRITE_IMAGES=false
```

```
Error: execution error at (valkey/templates/NOTES.txt:214:4):

⚠ ERROR: Original containers have been substituted for unrecognized ones. ...
```

The proxy rewrites the `images` annotation with the same mapping as `values.yaml`, so rendered images and the
annotation match again. Charts without an `images` annotation are not given one.

A chart can also ship an `Images.lock`, which Distribution Tooling for Helm (`dt`) and charts-syncer write: the images
of the chart with a digest per platform. The proxy rewrites the `image` of each entry with the same mapping, in the
chart and in its subcharts under `charts/`, and changes nothing else in the file; the digests stay valid because the
mirror serves the same content. Its images are listed in `rewritten` and `unmapped` and are pre-warmed like the others.
Helm does not read the file. One that cannot be rewritten is served as published and logged, and the rest of the chart
is still rewritten. A chart without the file is not given one.

When the annotation cannot be rewritten in place (a folded block, a double-quoted string with escapes, text that is
not a YAML list), an image that the annotation lists and `values.yaml` rewrites would no longer match. The same holds
the other way round, for an annotation entry that is rewritten while `values.yaml` spells the image with an escape.
The proxy then serves the whole chart with its images unchanged, as upstream, and lists each reference it would have
rewritten in `unmapped` with reason `images-annotation`; `image_rewrite_failures` counts the chart. The check uses
the guard's own rule: the annotation text must contain the rendered `registry/repository`.

### Steps

```bash
helm pull oci://chartproxy.example.com/charts.example.com/bitnami/valkey --version 2.2.3 --untar
yq '.annotations.images' valkey/Chart.yaml
grep -n 'registry:' valkey/values.yaml
helm template v ./valkey | grep 'image:' | sort -u
helm install v ./valkey --dry-run=client 2>&1 | grep -c 'Original containers have been substituted'
```

### Expected result

The `images` annotation, before and after:

```yaml
# upstream
- name: valkey
  image: docker.io/bitnami/valkey:8.0.2-debian-12-r0
# served by the proxy
- name: valkey
  image: harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0
```

All five entries (`kubectl`, `os-shell`, `redis-exporter`, `valkey`, `valkey-sentinel`) start with
`harbor.example.com/dockerhub-proxy/bitnami/`. Every `registry: docker.io` line in `valkey/values.yaml` reads
`registry: harbor.example.com/dockerhub-proxy`. `helm template` prints:

```
          image: harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0
```

The install dry run completes and the grep count is `0`: no error and no warning, with
`global.security.allowInsecureImages` unset.

### Verify

- The OCI manifest annotation `images` (copied from `Chart.yaml`, as for every chart) contains the rewritten
  references:

  ```bash
  curl -fs -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
    https://chartproxy.example.com/v2/charts.example.com/bitnami/valkey/manifests/2.2.3 | jq -r '.annotations.images'
  ```

- `artifacthub.io/images` and `helm.sh/images` (HIP-0015, a draft with the same `{name, image}` entries), where a
  chart has them, are rewritten the same way. Neither is part of the check above: Bitnami's guard reads only
  `images`.

## 6. Registry inside repository and tags from appVersion

**Goal:** understand how charts without a `registry` key, such as cert-manager, are handled.

**Prerequisites:** the setup of chapter 2.

### Behaviour

cert-manager 1.17.1 has no `registry` key (it is commented out) and no `tag`:

```yaml
image:
  # registry: quay.io
  repository: quay.io/jetstack/cert-manager-controller
  # tag: vX.Y.Z
```

- The registry is the first path segment of `repository` when it contains a `.` or `:` or is `localhost`.
  `quay.io` qualifies; the proxy replaces that prefix of `repository`.
- A commented-out key is not a value. It stays a comment, byte for byte.
- An empty or missing `tag` is reported with the chart's `appVersion` (`v1.17.1`) and marked `"tagAssumed": true`.
  cert-manager's templates render exactly that; other charts add a `v` or use another default, which the proxy cannot
  see ([chapter 4](#annotation-format)). The proxy does not write a tag into `values.yaml`, so a wrong assumption
  never changes what the chart deploys.
- A `digest` is kept unchanged. `repo:tag@sha256:...` keeps both tag and digest.
- A tag is reported, and pre-warmed, as Helm renders it: `tag: 1.10` is reported as `1.1`, `tag: 1000000` as
  `1e+06`, because Helm reads an unquoted number as a floating-point value. That is a bug in the chart; the proxy
  does not fix it and leaves `values.yaml` as written.
- The same applies to `image: "ghcr.io/x/y:1"` strings: only the `ghcr.io` prefix is replaced.

### Steps

```bash
helm pull oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http --untar
sed -n 141,147p cert-manager/values.yaml
grep -n 'repository: ' cert-manager/values.yaml
```

### Expected result

```
  # The container registry to pull the manager image from.
  # +docs:property
  # registry: quay.io

  # The container image for the cert-manager controller.
  # +docs:property
  repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller
```

```
147:  repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller
880:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-webhook
1189:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector
1248:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver
1381:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck
```

Line numbers match upstream; the comment `# registry: quay.io` is unchanged. The `rewritten` annotation lists
each reference with tag `v1.17.1` and `tagAssumed` (chapter 4).

## 7. Implicit docker.io images

**Goal:** rewrite images that name no registry at all.

**Prerequisites:** a proxy with `docker.io` mapped. A chart repository at `https://charts.example.com/demo` that
serves the chart created by `helm create demo` (version `0.1.0`, `appVersion: "1.16.0"`).

### Behaviour

`helm create` generates:

```yaml
image:
  repository: nginx
  tag: ""
```

which renders `nginx:1.16.0`, a Docker Hub image. Rewriting such a reference is the riskiest case: some
templates prepend their own registry from another key, and a rewritten repository then yields a doubled
registry. For example ingress-nginx 4.12.1 keeps `registry: registry.k8s.io` under `global.image`, while
`controller.image` has only `image: ingress-nginx/controller` and a commented-out `registry`.

Therefore:

- With `REWRITE_IMPLICIT_REGISTRY=true` (default), references without a registry are treated as `docker.io` and
  rewritten, but only when no sibling `registry`, `hub` or `defaultRegistry` key exists in the same map, and only
  when the `values.yaml` has no registry-only key with a value ([Supported layouts](#supported-layouts)). With either, the templates compose
  the registry themselves; the reference stays unchanged and is listed with reason `implicit-registry-disabled`.
  ingress-nginx is such a chart: its `global.image.registry` is rewritten instead.
- With `REWRITE_IMPLICIT_REGISTRY=false`, references without a registry are not rewritten and are reported as
  `unmapped` with reason `implicit-registry-disabled`.
- The same holds across charts. Helm merges a parent's `<subchart>:` values into the subchart's, so a parent that
  overrides only `postgresql.image.repository: bitnamilegacy/postgresql` renders with the `image.registry` of the
  postgresql subchart (apache-airflow 1.22.0, artifact-hub 1.26.0, gitea 12.7.0). Such a reference stays unchanged
  and is listed with reason `implicit-registry-disabled`; the subchart's registry is rewritten, so the rendered
  image still points at the target. The rule also applies when the parent sets the `registry` of a subchart map
  without one, when the subchart has a registry-only key or a parent a `global` one, and when the subchart is a
  `charts/*.tgz` archive, whose values are not read. A chart with such a map is downloaded a second time while it
  is prepared, because its `values.yaml` precedes its subcharts in the archive.
- A `name` key without a host is never treated as `docker.io`.
- A `registry` value without a host, such as `registry: prom`, is a Docker Hub namespace. By default the target is
  inserted in front of it; with `REWRITE_IMPLICIT_REGISTRY=false` the reference is listed with reason
  `implicit-registry-disabled`.

The default is `true` because a bulk check over 185 rendered charts of the Artifact Hub popular and graduated sets
found no doubled registry and no wrong reference with it, and rewrote 90.2% of the images of mirrored registries,
against 68.8% with `false`. No chart was worse with it on.

### Steps

```bash
for implicit in false true; do
  docker rm -f chartproxy 2>/dev/null
  docker run --rm -d --name chartproxy -p 9000:9000 \
    -e REWRITE_IMAGES=true -e IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy \
    -e REWRITE_IMPLICIT_REGISTRY=$implicit \
    8gears.container-registry.com/library/helm-charts-oci-proxy:latest
  sleep 2
  helm template d oci://localhost:9000/charts.example.com/demo/demo --version 0.1.0 --plain-http | grep 'image:'
done
```

### Expected result

With `false`:

```
          image: "nginx:1.16.0"
      image: busybox
```

With `true`, the default:

```
          image: "harbor.example.com/dockerhub-proxy/library/nginx:1.16.0"
      image: busybox
```

`library/` is inserted because `nginx` is a single-segment Docker Hub repository. `busybox` is unchanged in both
runs: it is written directly in `templates/tests/test-connection.yaml`, not in `values.yaml`, so it is never
discovered and does not appear in either annotation.

### Verify

- With `false`, `unmapped` contains `{"from": "nginx:1.16.0", "reason": "implicit-registry-disabled", "tagAssumed": true}`.
- With `true` (default), `rewritten` contains
  `{"from": "nginx:1.16.0", "to": "harbor.example.com/dockerhub-proxy/library/nginx:1.16.0", "tagAssumed": true}`.
- No rendered image contains the target host twice.

## 8. Pre-warming the cache

**Goal:** have the images of a chart in the cache before the first install, so that an install does not wait
for upstream pulls and works even if the upstream is unreachable later.

**Prerequisites:** the setup of chapter 3. The proxy cache projects are public, or `HARBOR_USERNAME` has pull
access to them; the chapter 3 robot (`project:list`, `registry:list`) cannot pull at all, not even from public projects: a robot gets only the permissions it was given. Add `repository:pull` on all projects to the robot when `PREWARM_IMAGES=true`. Without it every pre-warm request fails with `UNAUTHORIZED`.

### Behaviour

- `PREWARM_IMAGES=true`: after a chart is rewritten and served, the proxy requests the manifest of every
  rewritten image through its target, by tag, or by digest for a reference that has only a digest. Entries that
  name no pullable image are skipped: the value of a registry-only key, and a reference whose tag or digest is a
  template. A chart that names its registry only in such a key, such as cert-manager 1.22, is therefore rewritten but
  not pre-warmed. For a
  multi-platform image it also requests each platform manifest. Harbor stores each requested artifact with its
  layers in the proxy cache project.
- `PREWARM_REFERENCE` decides how a reference with both a tag and a digest, such as
  `repo:1.2@sha256:...`, is requested: `digest` (default) requests the digest, which is what a container
  runtime pulls; `tag` requests the tag; `both` requests the tag and then the digest. After the tag moved
  upstream, `tag` warms an image the runtime never pulls. References with only a tag or only a digest are
  requested by that one in every mode; a reference with neither, from a chart without tag and `appVersion`, is
  requested as `:latest`, which is what the runtime pulls.
- A tag assumed from `appVersion` ([chapter 4](#annotation-format)) is requested as reported. When the target answers
  404 for it, the same version is requested once more with a leading `v` added or removed: `0.9.0`, then `v0.9.0`. Any
  other answer, such as 401 or 500, says nothing about the tag and is not followed by the second form. When both are
  missing, as for an untagged `kubectl` image, the failure is logged as an assumed tag and counted in
  `prewarm_failures`. A tag the chart states is never changed.
- Requests to targets on the `HARBOR_URL` host authenticate with `HARBOR_USERNAME` / `HARBOR_PASSWORD`. Requests
  to other targets are anonymous, except those to a [private mirror](#a-private-mirror-that-is-not-harbor).
- `PREWARM_BLOBS` decides how soon Harbor has the image, not whether it stores the layers. After a manifest
  request Harbor checks every 20 s, up to 10 times, whether the config and layers are in its storage. With the
  default `false` nobody requests them, so after about 200 s Harbor fetches the missing ones from the upstream
  itself and only then stores the manifest; until then the project shows no artifact. With `true` the proxy requests
  config and layers as well: the content passes through the proxy, is discarded there, and Harbor stores the artifact at its next check. An
  index is stored once its platform manifests are, at the latest after 400 s. Either way every requested platform
  takes its full size in Harbor's storage and is downloaded from the upstream once. A mirror other than Harbor may
  cache only what is requested; it then needs `true` to hold the layers. (Read from `src/controller/proxy` of
  goharbor/harbor at `d6fb13fa7a`, 2026-12-24.)
- `PREWARM_PLATFORMS`, for example `linux/amd64,linux/arm64`, limits which platforms of a multi-platform image are
  requested; empty (default) requests all, attestations included. An entry without a variant matches every variant
  (`linux/arm` matches `linux/arm/v7`), attestations are then skipped, and an image without an index is always requested. An image with none of
  the platforms counts as failed. Read [what Harbor stores then](#platforms-harbor-does-not-have) first.
- `PREWARM_SKIP_DISABLED=true` leaves out images that `values.yaml` has only under maps with `enabled: false`, at any
  level above the image. The default `false` requests them, so that enabling a component later finds its image in the
  cache. It changes nothing about rewriting or the annotations. Only the literal `false` in the same file counts:
  `"false"`, `no` or another key such as `create` do not, and neither does a parent chart that switches a subchart off
  with `<name>.enabled: false`. An image that another place uses without such a map is requested, and so is one that
  only `Chart.yaml` or `Images.lock` name.
- At most `PREWARM_CONCURRENCY` (default `4`) requests run at once. Repeated references are requested once. The
  queue is bounded; references that do not fit are dropped and counted in `prewarm_dropped`.
- Pre-warming runs in the background. It never delays or fails a chart pull.
- Every preparation of a chart, including the one after `MANIFEST_CACHE_TTL` expired, hands its rewritten
  references over. A reference that failed is requested again the next time; one that was warmed is not requested
  again for 10 minutes. A platform that fails does not stop the other platforms of an index.
- A request answered 429 or 503 is sent up to 3 times, after the time in `Retry-After` and at least 1 s and 3 s. When
  the registry asks for more than 60 s, the image fails at once, the rest of it is not requested from that host, and
  it is tried again with the next preparation of the chart. A waiting image occupies one of the
  `PREWARM_CONCURRENCY` workers, for at most 10 minutes.

### A private mirror that is not Harbor

`PREWARM_REGISTRY`, `PREWARM_USERNAME` and `PREWARM_PASSWORD` are the host and login of one private registry among the
`IMAGE_MIRRORS` targets. Set all three. The Harbor of `HARBOR_URL` keeps using its own credentials, so naming its host
here stops the start, as does a host that no target uses. In Kubernetes the password comes from a Secret:

```yaml
app:
  env_vars:
    REWRITE_IMAGES: true
    IMAGE_MIRRORS: quay.io=mirror.example.com/quay
    PREWARM_IMAGES: true
    PREWARM_REGISTRY: mirror.example.com
extraEnv:
  - name: PREWARM_USERNAME
    valueFrom:
      secretKeyRef: {name: chartproxy-mirror, key: username}
  - name: PREWARM_PASSWORD
    valueFrom:
      secretKeyRef: {name: chartproxy-mirror, key: password}
```

The login is only used for pre-warming; clusters still need their own `imagePullSecrets`. It is sent over HTTPS to
exactly this host and port. A redirect, for example to blob storage, is followed without it. A registry whose token
service is on another host, as with Docker Hub, therefore cannot be used: pre-warming fails with
`the credentials of <registry> are not sent to <token service>`. The log never shows the password.

### Platforms Harbor does not have

With `PREWARM_PLATFORMS` Harbor gets the index of an image but not all platform manifests it lists. Harbor waits up to
400 s for the missing ones and then stores a trimmed index that lists only the platforms it has. The trimmed index has
another digest than the one upstream. (Measured on Harbor 2.17 with `linux/amd64` and three images: stored after 400 s,
and a pull by tag still got the original index. The behaviour without the upstream is read from `src/controller/proxy`
of goharbor/harbor at `d6fb13fa7a`, not measured.)

- While Harbor reaches the upstream, nothing changes for clients: they get the original index, and a platform that was
  not pre-warmed is fetched on its first pull, as without pre-warming.
- Harbor also keeps the original index in Redis for 7 days.
- When the upstream is unreachable and that copy is gone, a pull by tag can only get the trimmed index, which fails on
  the other platforms, and a pull by the digest of the original index finds nothing, on every platform.

Set it when all nodes have the listed platforms and the storage matters. Leave it empty when Harbor has to replace the
upstream, or when charts pin images by index digest.

### Steps

```bash
docker run --rm -d --name chartproxy -p 9000:9000 \
  -e REWRITE_IMAGES=true -e PREWARM_IMAGES=true \
  -e HARBOR_URL=https://harbor.example.com \
  -e HARBOR_USERNAME="$(jq -r .name robot.json)" -e HARBOR_PASSWORD="$(jq -r .secret robot.json)" \
  8gears.container-registry.com/library/helm-charts-oci-proxy:latest
helm pull oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http
sleep 300   # Harbor stores an artifact about 200 s after the request, or within a minute with PREWARM_BLOBS=true
curl -fs "https://harbor.example.com/api/v2.0/projects/quay-proxy/repositories?page_size=100" | jq -r '.[].name' | sort
```

### Expected result

The `helm pull` returns as fast as without pre-warming. The repository list contains:

```
quay-proxy/jetstack/cert-manager-acmesolver
quay-proxy/jetstack/cert-manager-cainjector
quay-proxy/jetstack/cert-manager-controller
quay-proxy/jetstack/cert-manager-startupapicheck
quay-proxy/jetstack/cert-manager-webhook
```

and each repository has an artifact tagged `v1.17.1`:

```bash
curl -fs "https://harbor.example.com/api/v2.0/projects/quay-proxy/repositories/jetstack%252Fcert-manager-controller/artifacts?with_tag=true" \
  | jq -r '.[].tags[]?.name'
```

### Verify

- With `PREWARM_IMAGES=false` (default) and a fresh proxy cache project, the same pull leaves the project
  without repositories.
- `prewarm_requests` on `/debug/vars` increases by at least `5` for the pull above; `prewarm_failures` stays
  unchanged.
- With a static mirror that logs requests, requests carry no `Authorization` header, and pre-warming shows up as `GET /v2/<path>/manifests/<tag>` requests,
  plus `GET /v2/<path>/blobs/<digest>` requests when `PREWARM_BLOBS=true`.
- For a reference with a tag and a digest, the static mirror receives `GET /v2/<path>/manifests/<digest>` and no
  request for the tag with the default `PREWARM_REFERENCE=digest`, `GET /v2/<path>/manifests/<tag>` and none for
  the digest with `tag`, and both with `both`.

## 9. Auto-provisioning proxy cache projects

**Goal:** have the proxy create a Harbor registry endpoint and proxy cache project for an upstream registry
that has none yet.

**Prerequisites:** Harbor discovery as in chapter 3, but with Harbor administrator credentials in
`HARBOR_USERNAME` / `HARBOR_PASSWORD`. The least-privilege robot of chapter 3 is not enough.

> [!WARNING]
> Opt-in. With `AUTO_PROVISION_PROXY_CACHE=true`, pulling a chart can create projects in Harbor. Anyone who can
> pull through the proxy can cause this for any registry that matches `AUTO_PROVISION_HOSTS` and is named in any
> chart, so a broad pattern such as `*` extends it to every registry.

### Behaviour

`AUTO_PROVISION_PROXY_CACHE=true` requires `HARBOR_URL`, credentials and `AUTO_PROVISION_HOSTS`; without them
the proxy does not start. `AUTO_PROVISION_HOSTS` lists the upstream hosts Harbor may be pointed at, as
comma-separated patterns such as `quay.io,*.gcr.io` (`*` matches any characters, including dots; `*` alone allows
every host). IP addresses and single-label hosts (`10.0.0.1:2375`, `169.254.169.254`, `localhost:5000`, `registry`),
names whose last label is not an ICANN top-level domain (`kubernetes.default`, `harbor-core.harbor`, the IPv4
shorthand `127.1`), and names under `.local`, `.internal`, `.svc`, `.lan`, `.localdomain`, `.localhost` and
`.home.arpa` are refused unless `ALLOW_PRIVATE_NETWORKS=true`, because any chart can name them and
Harbor would then connect to internal services. The host of `HARBOR_URL` and the hosts of `IMAGE_MIRRORS`
targets are refused on any port: a proxy cache of them would send every reference to them through a private
project that the cluster pulls without credentials. A host that is not plain ASCII letters, digits, hyphens and
dots is always refused: Harbor connects to its IDNA ASCII form, so `１０.０.０.１:2375` or `127.0.0。1` would reach
`10.0.0.1:2375` and `127.0.0.1`. A trailing dot does not get around these checks: `localhost.` and
`metadata.google.internal.` are refused like the names without it, and a host and its pattern match with or
without one. The proxy does not resolve host names: Harbor does, later, so a
public name that resolves to a private address is only kept out by `AUTO_PROVISION_HOSTS`. A refused host stays
unmapped; each chart preparation logs its refused hosts with the reason in one line, naming at most ten.

For an allowed upstream host without a mapping, the proxy creates:

- a registry endpoint named `auto-<host>`, of type `docker-hub` for `docker.io`, `github-ghcr` for `ghcr.io`,
  and `docker-registry` for every other host, `gcr.io` included (Harbor's `google-gcr` type needs a service
  account key and is refused as unhealthy without one);
- a private proxy cache project named `proxy-<host>` on that endpoint, with `max_upstream_conn` set to `-1`
  (unlimited).

The host is lowercased and loses trailing dots first, so `QUAY.IO.` gets the endpoint and names of `quay.io`. In
both names `.` and `:` in the host are replaced by `-`: `quay.io` gives `auto-quay-io` and `proxy-quay-io`,
`registry.example.com:5000` gives `auto-registry-example-com-5000` and `proxy-registry-example-com-5000`. When that
would break Harbor's name rules (a project name is lowercase letters and digits separated by single `.`, `_` or
`-`; an endpoint name has at most 64 characters), as for an `xn--` label, a doubled hyphen or a host longer than
59 characters, the name is the host's letters and digits joined by `-`, shortened, and the first 8 hex digits of
the host's SHA-256: `xn--bcher-kva.ch` gives `auto-xn-bcher-kva-ch-96765cb7` and `proxy-xn-bcher-kva-ch-96765cb7`.

A conflict (the endpoint or project already exists, HTTP 409) is success when the existing endpoint has the same
upstream URL and the existing project is on that endpoint; otherwise it is logged as a failure, since
`a.b.example.com` and `a-b.example.com` share the name `auto-a-b-example-com`. Hosts matching
`*.dkr.ecr.*.amazonaws.com` (Amazon ECR) or `*.azurecr.io` (Azure Container Registry) are skipped with a log
line giving the reason; their images stay unmapped.

Nothing is created until the proxy has read the mapping from Harbor once: while that read fails, every host
Harbor already proxies looks unmapped. Before creating anything the proxy also reads Harbor's proxy cache
projects again, and when one exists for the host, under any name, it is used instead.

The new project is used from the next preparation of a chart. The chart pull that triggered the creation is
served with that registry unmapped. Because the project is private, clusters need an `imagePullSecret` for it
(see [chapter 11](#private-proxy-cache-projects-need-image-pull-secrets)).

### Steps

```bash
docker run --rm -d --name chartproxy -p 9000:9000 \
  -e REWRITE_IMAGES=true -e AUTO_PROVISION_PROXY_CACHE=true -e AUTO_PROVISION_HOSTS=quay.io \
  -e HARBOR_URL=https://harbor.example.com -e HARBOR_USERNAME=admin -e HARBOR_PASSWORD='<admin password>' \
  8gears.container-registry.com/library/helm-charts-oci-proxy:latest
helm pull oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.17.1 --plain-http
curl -fsu "admin:<admin password>" "https://harbor.example.com/api/v2.0/projects?name=proxy-quay-io" \
  | jq '.[] | {name, registry_id, public: .metadata.public}'
```

### Expected result

Starting from a Harbor without a `quay.io` proxy cache project:

- a project `proxy-quay-io` exists with a `registry_id` greater than 0 and `metadata.public` `"false"`;
- its endpoint `auto-quay-io` has type `docker-registry` and URL `https://quay.io`;
- the manifest of the triggering pull lists the five `quay.io/jetstack/...` references in `unmapped` with
  reason `no-mapping`;
- after the prepared chart expires (`MANIFEST_CACHE_TTL`, default 60 seconds), the next pull renders
  `harbor.example.com/proxy-quay-io/jetstack/...` and lists the five references in `rewritten`.

### Verify

- Restarting the proxy and pulling the chart again creates no second project and logs no error.
- A chart referencing `123456789012.dkr.ecr.eu-central-1.amazonaws.com/app:1` or `example.azurecr.io/app:1`
  creates nothing in Harbor, even with `AUTO_PROVISION_HOSTS=*`; the reference is listed in `unmapped` with reason
  `no-mapping`, and the log states why the host was skipped.
- A chart referencing `10.0.0.1:2375/x:1` or a host that `AUTO_PROVISION_HOSTS` does not match creates nothing in
  Harbor; the log names the host and the reason.

## 10. Deploying with the Helm chart

**Goal:** run the proxy in Kubernetes with Harbor discovery and the robot secret kept out of the values.

**Prerequisites:** the robot of chapter 3, `kubectl` access, `yq`, the proxy chart
`oci://8gears.container-registry.com/library/helm-charts-oci-proxy` in a version with `extraEnv`.

### Steps

1. Store the robot credentials in a Secret:

   ```bash
   kubectl create namespace chartproxy
   kubectl -n chartproxy create secret generic chartproxy-harbor \
     --from-literal=username="$(jq -r .name robot.json)" \
     --from-literal=password="$(jq -r .secret robot.json)"
   ```

2. Write `values-images.yaml`. Plain settings go in `app.env_vars`, which the chart renders as literal values;
   the credentials go in `extraEnv`, which the chart renders verbatim and therefore allows `valueFrom`:

   ```yaml
   replicaCount: 1
   deploymentStrategy:
     type: Recreate

   app:
     env_vars:
       REWRITE_IMAGES: true
       HARBOR_URL: https://harbor.example.com
       IMAGE_MAPPING_TTL: 300
       # Optional static entries; they win over Harbor for the same host.
       IMAGE_MIRRORS: ""
       PREWARM_IMAGES: false

   extraEnv:
     - name: HARBOR_USERNAME
       valueFrom:
         secretKeyRef: {name: chartproxy-harbor, key: username}
     - name: HARBOR_PASSWORD
       valueFrom:
         secretKeyRef: {name: chartproxy-harbor, key: password}

   ingress:
     enabled: true
     hosts:
       - host: chartproxy.example.com
         paths: [{path: /, pathType: Prefix}]
     tls:
       - secretName: chartproxy-tls
         hosts: [chartproxy.example.com]
   ```

3. Check the rendered Deployment, then install:

   ```bash
   helm template chartproxy oci://8gears.container-registry.com/library/helm-charts-oci-proxy \
     -f values-images.yaml | yq 'select(.kind == "Deployment") | .spec.template.spec.containers[0].env'
   helm upgrade --install chartproxy oci://8gears.container-registry.com/library/helm-charts-oci-proxy \
     -n chartproxy -f values-images.yaml
   ```

### Expected result

The rendered `env` contains `REWRITE_IMAGES` with value `"true"`, `HARBOR_URL` with value
`"https://harbor.example.com"`, and `HARBOR_USERNAME` / `HARBOR_PASSWORD` with `valueFrom.secretKeyRef` and no
literal value. The pod becomes ready.

### Verify

```bash
helm template cm oci://chartproxy.example.com/charts.jetstack.io/cert-manager --version 1.17.1 \
  | grep -E 'image: |solver-image'
```

prints the five `harbor.example.com/quay-proxy/...` lines of chapter 2. A start with an invalid setting (for
example `REWRITE_IMAGES: true` without `HARBOR_URL` and `IMAGE_MIRRORS`) leaves the pod in `CrashLoopBackOff`,
with the error in `kubectl -n chartproxy logs deploy/chartproxy-helm-charts-oci-proxy`.

Keep one replica. Blobs are served from the pod that prepared the manifest, so a second replica answers 404
for charts the other one prepared; this holds with and without image rewriting.

## 11. Limitations and troubleshooting

### `global.imageRegistry` overrides the rewrite

Charts that support `global.imageRegistry` (Bitnami and others) use it instead of each image's `registry` at
render time. Setting it at install replaces the rewritten registry:

```bash
helm template v oci://chartproxy.example.com/charts.example.com/bitnami/valkey --version 2.2.3 \
  --set global.imageRegistry=registry.example.org | grep 'image:' | sort -u
#          image: registry.example.org/bitnami/valkey:8.0.2-debian-12-r0
```

The proxy does not set it. Leave it empty to get the rewritten registries, or point it at the proxy cache
project yourself. A non-empty `global.imageRegistry` in the chart's own `values.yaml` is rewritten like any other
registry-only key.

### Chart digests and `.prov` signatures change

A rewritten chart is a different archive. Its digest differs from the upstream chart, and a `.prov` signature
from upstream no longer verifies. Do not enable image rewriting if you rely on `helm verify`. This is the same
trade-off as `REWRITE_DEPENDENCIES`.

### A mapping change gives a new digest

The mapping is applied when the proxy prepares a chart version. If the mapping changes (Harbor project added or
removed, `IMAGE_MIRRORS` changed), the next preparation of the same version produces a different digest. Tools
that pin chart digests, such as Flux or Argo CD with a digest, see a changed chart. Keep the mapping stable, or
pin by version.

### Nested `charts/*.tgz` are not rewritten

Subcharts stored as directories (`charts/<name>/`, which is what `helm package` writes) are rewritten. A
subchart stored as an archive inside the chart (`charts/<name>-<version>.tgz`) is passed through unchanged and
listed in `unmapped` with reason `nested-archive`. Its images are pulled from upstream unless you override them.

### Images outside `values.yaml`

Images written directly in templates, registries or repositories that contain `{{`, URLs containing `://`, and
keys outside [Supported layouts](#supported-layouts) are not rewritten. A registry hard-coded in a template as a
default for an empty `registry` value (oauth2-proxy, longhorn, traefik) is also not seen. Compare `helm template`
output with the `rewritten` annotation: a rendered image that is in neither list was not discovered.
`hack/cncf-e2e` with `-mirrors` measures this over many charts.

### Private proxy cache projects need image pull secrets

The kubelet pulls rewritten images from the proxy cache project. If that project is private, every namespace
that installs such a chart needs an `imagePullSecret` with pull access to it. Use public proxy cache projects
where policy allows.

### Harbor `proxy_cache_filter_pattern` is ignored

If a proxy cache project restricts which repositories it serves, the proxy still maps every image of that
registry to it. A rejected image shows up as a pull error at install time, not at chart pull time.

### One replica

The proxy keeps prepared charts in memory per pod. Run one replica with the `Recreate` strategy, as
`deploy/prod/helmrelease.yaml` does.

### Troubleshooting

| Symptom | Check |
|---|---|
| Proxy exits at start | The log lists every invalid variable. `REWRITE_IMAGES=true` needs `IMAGE_MIRRORS` or `HARBOR_URL`; `HARBOR_URL` needs `HARBOR_USERNAME` and `HARBOR_PASSWORD`; `AUTO_PROVISION_PROXY_CACHE=true` needs `HARBOR_URL`, credentials and `AUTO_PROVISION_HOSTS`; `PREWARM_REGISTRY`, `PREWARM_USERNAME` and `PREWARM_PASSWORD` go together. |
| Chart unchanged although a mapping exists | `unmapped` annotation: reason and `from`. `image_rewrite_failures` and the log for a failed rewrite. |
| Harbor projects not used | Robot permissions `project:list` and `registry:list`; `harbor_mapping_errors`; wait `IMAGE_MAPPING_TTL` + `MANIFEST_CACHE_TTL`. |
| Bitnami install fails with "Original containers have been substituted" | The `images` annotation of the served chart (chapter 5). The chart must come from the proxy with rewriting enabled, not from upstream with `--set image.registry`. |
| `ImagePullBackOff` on a rewritten image | Proxy cache project exists and is public, or `imagePullSecrets` is set; `proxy_cache_filter_pattern`. |
| Image with a doubled registry | Implicit docker.io rewriting (`REWRITE_IMPLICIT_REGISTRY=true`, the default) on a chart that prepends a registry from a key discovery does not know, such as one hard-coded in a template (chapter 7). Set `REWRITE_IMPLICIT_REGISTRY=false`. |

## 12. Configuration reference

All settings are process-wide environment variables. A variable that is set but empty is treated as unset; an
invalid value stops the start. There are no `_FILE` variants; use `extraEnv` with `secretKeyRef` in Kubernetes.

| Variable | Default | Meaning |
|---|---|---|
| `REWRITE_IMAGES` | `false` | Enable discovery and rewriting. Requires `IMAGE_MIRRORS` or `HARBOR_URL`. The settings below are validated at start but take effect only with `REWRITE_IMAGES=true`, so it switches image rewriting, pre-warming and auto-provisioning off together. |
| `IMAGE_MIRRORS` | empty | Static mapping, comma-separated `<registry host>[/<repository prefix>]=<target>`, with the target `-` for "do not rewrite", for example `docker.io=harbor.example.com/dockerhub-proxy,quay.io=harbor.example.com/quay-proxy`. Keys are hosts, optionally with a repository prefix, and the longest match wins ([chapter 2](#repository-prefixes)); targets are `host[:port][/path]`. Wins over Harbor for the same host. |
| `HARBOR_URL` | empty | Enables Harbor discovery: `https://host[:port]` (or `http://`, which sends the credentials unencrypted), no path. The target host is the host of this URL. Pre-warm requests to targets on this host use the Harbor credentials. Requires `HARBOR_USERNAME` and `HARBOR_PASSWORD`. |
| `HARBOR_USERNAME` / `HARBOR_PASSWORD` | empty | System robot with `project:list` and `registry:list`; a Harbor administrator for auto-provisioning. |
| `REWRITE_IMPLICIT_REGISTRY` | `true` | Rewrite references without a registry as `docker.io` (chapter 7). `false` lists them as `unmapped` with reason `implicit-registry-disabled` instead. |
| `IMAGE_MAPPING_TTL` | `300` | Seconds the Harbor mapping is cached. |
| `PREWARM_IMAGES` | `false` | Request rewritten image manifests through the target after a chart is served. |
| `PREWARM_BLOBS` | `false` | Also request config and layer blobs, so Harbor stores an image at its next check, within about 20 s, instead of after about 200 s ([chapter 8](#8-pre-warming-the-cache)). |
| `PREWARM_CONCURRENCY` | `4` | Concurrent pre-warm requests, 1 to 256. |
| `PREWARM_PLATFORMS` | empty | Platforms of a multi-platform image to request, comma-separated `<os>/<architecture>[/<variant>]`; empty requests all. Harbor then stores a trimmed index ([chapter 8](#platforms-harbor-does-not-have)). |
| `PREWARM_SKIP_DISABLED` | `false` | Do not request images that `values.yaml` has only under maps with `enabled: false`. |
| `PREWARM_REGISTRY` | empty | `host[:port]` of a private registry among the `IMAGE_MIRRORS` targets that is not Harbor ([chapter 8](#a-private-mirror-that-is-not-harbor)). Requires the next two. |
| `PREWARM_USERNAME` / `PREWARM_PASSWORD` | empty | Login for `PREWARM_REGISTRY`, sent to that host only. |
| `PREWARM_REFERENCE` | `digest` | What is requested for a reference with both a tag and a digest: `digest`, `tag` or `both`. References with only one of them are requested by it. |
| `AUTO_PROVISION_PROXY_CACHE` | `false` | Create missing proxy cache projects in Harbor. Requires `HARBOR_URL`, administrator credentials and `AUTO_PROVISION_HOSTS`. |
| `AUTO_PROVISION_HOSTS` | empty | Upstream hosts auto-provisioning may create proxy caches for: comma-separated `host[:port]` patterns, `*` matching any characters, for example `quay.io,*.gcr.io`. IP addresses, single-label hosts and names outside an ICANN top-level domain additionally need `ALLOW_PRIVATE_NETWORKS=true`; non-ASCII hosts are always refused. |
