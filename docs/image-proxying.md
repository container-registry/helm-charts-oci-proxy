# Install public Helm charts with images from your Harbor

**Goal:** you run `helm install` for a public chart, and the cluster pulls the images from your Harbor instead of
from Docker Hub, quay.io or ghcr.io. You override no image values.

## How it works

A chart names its images in `values.yaml`, each with its upstream registry. The proxy replaces that registry with a
Harbor proxy cache project while it serves the chart:

```
chart upstream      ghcr.io/stefanprodan/podinfo:7.1.0
chart you install   harbor.example.com/ghcr-proxy/stefanprodan/podinfo:7.1.0
```

Two parts work together:

- **Harbor** has one proxy cache project per upstream registry. It fetches an image on the first pull and keeps it.
- **The chart proxy** reads these projects from Harbor and rewrites the charts. A registry without a project stays as
  it is.

Repository path, tag, digest and the image content stay the same, with one exception: an official Docker Hub image such
as `nginx` gets its full path, `library/nginx`.

Rewriting applies to everything a proxy serves, so run your own instance next to your Harbor. The public
`chartproxy.container-registry.com` does not rewrite images.

## Set it up

You need Harbor administrator access, a Kubernetes cluster that reaches Harbor, and Helm 3.8 or later. Replace
`harbor.example.com` and `chartproxy.example.com` with your hosts.

### 1. Create the proxy cache projects in Harbor

For each upstream registry, create an endpoint under *Administration > Registries*, then a project with
*Proxy Cache* switched on that uses it:

| Upstream | Provider | Endpoint URL | Project |
|---|---|---|---|
| ghcr.io | Github GHCR | `https://ghcr.io` | `ghcr-proxy` |
| Docker Hub | Docker Hub | `https://hub.docker.com` | `dockerhub-proxy` |
| quay.io | Docker Registry | `https://quay.io` | `quay-proxy` |
| registry.k8s.io | Docker Registry | `https://registry.k8s.io` | `k8s-proxy` |

The example below needs only `ghcr-proxy`. You can choose other project names; the image addresses below then contain
yours. Make the projects public, or give every
namespace that installs charts an image pull secret for them.

### 2. Create a robot account

Under *Administration > Robot Accounts*, create a robot with the system permissions *List* on *Project* and *List* on
*Registry*. The proxy needs nothing else to read the mapping.

### 3. Run the proxy

```bash
kubectl create namespace chartproxy
kubectl -n chartproxy create secret generic chartproxy-harbor \
  --from-literal=username='<robot name>' --from-literal=password='<robot secret>'
```

`values.yaml`:

```yaml
replicaCount: 1            # one replica: charts are kept in the memory of the pod
deploymentStrategy:
  type: Recreate
app:
  env_vars:
    REWRITE_IMAGES: true
    HARBOR_URL: https://harbor.example.com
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
    - secretName: chartproxy-tls   # an existing certificate, or add your cert-manager annotation
      hosts: [chartproxy.example.com]
```

```bash
helm upgrade --install chartproxy oci://8gears.container-registry.com/library/helm-charts-oci-proxy \
  --version '>=2.1.0' -n chartproxy -f values.yaml --wait
```

### 4. Check a chart before you install it

The chart address is the proxy host, the chart repository URL without `https://`, and the chart name:

```bash
helm template podinfo oci://chartproxy.example.com/stefanprodan.github.io/podinfo/podinfo --version 7.1.0 \
  | grep 'image:'
```

```
          image: "harbor.example.com/ghcr-proxy/stefanprodan/podinfo:7.1.0"
      image: "harbor.example.com/ghcr-proxy/stefanprodan/podinfo:7.1.0"
```

Every line starts with your Harbor host: the chart is ready. If one does not, see
[below](#when-an-image-still-points-upstream).

### 5. Install it

```bash
helm install podinfo oci://chartproxy.example.com/stefanprodan.github.io/podinfo/podinfo --version 7.1.0 \
  -n podinfo --create-namespace --wait
kubectl -n podinfo get pods -o jsonpath='{.items[*].status.containerStatuses[*].imageID}'
```

The image ID contains `harbor.example.com/ghcr-proxy/`, and a few minutes later the project `ghcr-proxy` lists the
repository `stefanprodan/podinfo`. Other charts work the same way.

## When an image still points upstream

The proxy reads `values.yaml` and does not render templates. In a check of 185 popular charts it rewrote 330 of 366
images (90%), and none wrongly. For the rest:

| Cause | What to do |
|---|---|
| Harbor has no proxy cache project for that registry | Create one. The proxy picks it up after about 6 minutes. |
| The image is written in a template or in a `.tgz` subchart | Override the value at install, if the chart offers one. |
| You set `global.imageRegistry` at install | Leave it out; it replaces the rewritten registry. |

The proxy logs one line per chart with its counts:

```bash
kubectl -n chartproxy logs deploy/chartproxy-helm-charts-oci-proxy | grep 'images of'
```

The chart manifest lists each image and the reason it was left alone
([format](image-proxying-reference.md#4-inspecting-what-was-rewritten)). Trust `helm template` over that list: some
charts, such as cert-manager 1.22, keep the registry in a separate value. Their image names are listed as unmapped
although they render correctly.

If a pod reports `ImagePullBackOff`, check that the project is public or the namespace has a pull secret, and that
Harbor reaches the upstream.

## Know before you rely on it

- A rewritten chart has another digest than the original, so `helm verify` against the publisher's signature fails.
- With two proxy cache projects for the same upstream, the proxy uses the older one. Set
  `IMAGE_MIRRORS: ghcr.io=harbor.example.com/ghcr-proxy` under `app.env_vars` to choose.
- Images are cached on the first pull. To cache them when the chart is pulled, set `PREWARM_IMAGES: true` there too and give the
  robot *Pull* on *Repository* for all projects ([details](image-proxying-reference.md#8-pre-warming-the-cache)).

## Next

| You want to | Read |
|---|---|
| use a registry mirror other than Harbor, or map or exclude single repositories | [Static mirror](image-proxying-reference.md#2-quick-start-with-a-static-mirror) |
| create the Harbor projects and robot with the API | [Harbor integration](image-proxying-reference.md#3-harbor-proxy-cache-integration) |
| let the proxy create missing Harbor projects | [Auto-provisioning](image-proxying-reference.md#9-auto-provisioning-proxy-cache-projects) |
| install Bitnami charts | [Bitnami charts](image-proxying-reference.md#5-bitnami-charts-and-the-images-annotation-guard) |
| look up a setting | [Configuration](image-proxying-reference.md#12-configuration-reference) |
