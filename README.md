[![Artifact HUB](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/helm-charts-oci-proxy)](https://artifacthub.io/packages/helm/helm-charts-oci-proxy/helm-charts-oci-proxy)

# Helm Chart OCI Proxy

Install public Helm charts in clusters that cannot reach the internet, with both the chart and its images coming from
your own registry.

The proxy serves any public [chart repository](https://helm.sh/docs/topics/chart_repository/) as OCI artifacts, and can
point the images inside each chart at your registry while it does so.

> [!NOTE]
> Helm Chart OCI Proxy is now built into [8gears Container Registry (8gcr)](https://github.com/container-registry/container-registry). Give it a try

<p align="center"><img src="docs/diagram.svg" alt="Animated diagram showing the workflow of the Helm Chart OCI Proxy" width=66%></p>

## Charts for air-gapped clusters

Copying a public chart into your registry is not enough for an air-gapped cluster. Its `values.yaml` still names
`ghcr.io`, `quay.io` or `docker.io`, so the pods end in `ImagePullBackOff`. The usual fix is to override the image
values by hand, for every chart and again when a new version changes them.

With image rewriting the proxy does this while it serves the chart:

```
chart upstream      ghcr.io/stefanprodan/podinfo:7.1.0
chart you install   harbor.example.com/ghcr-proxy/stefanprodan/podinfo:7.1.0
```

* **No overrides:** you run a plain `helm install`. Only the registry part of an image reference
  changes, its tag and digest stay the same.
* **The mapping comes from Harbor:** the proxy reads your proxy cache projects. For any other registry mirror you list
  the mapping yourself.
* **Only the proxy and your registry go online:** the proxy fetches charts, the registry fetches images, and the cluster
  nodes need no internet access. If you also copy the rewritten chart into your registry, for example with a
  [Harbor replication rule](docs/harbor-replication.md), the cluster needs only that registry.

The proxy does not build offline bundles: for a site with no connection at all, you have to carry the content across
yourself. Images that a chart hard-codes in its templates are not rewritten, so
[check a chart](docs/image-proxying.md#4-check-a-chart-before-you-install-it) before you install it.

### Try it

This needs Docker and Helm 3.13 or later. The Harbor address is a placeholder, nothing is pulled from it:

```bash
docker run --rm -d --name chartproxy -p 9000:9000 \
  -e REWRITE_IMAGES=true \
  -e IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy \
  8gears.container-registry.com/library/helm-charts-oci-proxy:latest

helm template podinfo oci://localhost:9000/stefanprodan.github.io/podinfo/podinfo \
  --version 7.1.0 --plain-http | grep image:
```

```
          image: "harbor.example.com/ghcr-proxy/stefanprodan/podinfo:7.1.0"
      image: "harbor.example.com/ghcr-proxy/stefanprodan/podinfo:7.1.0"
```

Stop it with `docker rm -f chartproxy`.

**Next:** [set it up with your Harbor](docs/image-proxying.md), or look up the details in the
[image proxying reference](docs/image-proxying-reference.md).

## What else is it good for?

* Keep all third-party charts in your OCI registry, also those their publishers offer only in a chart repository.
* Use OCI charts everywhere instead of a mix of both formats.
* Keep using Harbor for public charts. Harbor 2.8 removed support for chart repositories.
* Copy charts into any OCI registry with tools such as [Skopeo](https://github.com/containers/skopeo).

## Usage

Use our free hosted version at [chartproxy.container-registry.com](https://chartproxy.container-registry.com) or
[host it yourself](#installation). The hosted version serves charts unchanged; rewriting images needs your own instance.

### Example

The chart address is the proxy host, the chart repository URL without `https://`, and the chart name. This pulls
`cert-manager` from `charts.jetstack.io`:

```bash
helm pull oci://chartproxy.container-registry.com/charts.jetstack.io/cert-manager --version 1.11.2
```

Without a version you get the latest one:

```bash
helm pull oci://chartproxy.container-registry.com/charts.bitnami.com/bitnami/airflow
```

### Use with Harbor

Harbor can replicate charts from the proxy into your projects. Add the proxy as a registry endpoint with the provider
_Docker Registry_ and the **complete path of the chart repository** in the URL, for example
`https://chartproxy.container-registry.com/charts.jetstack.io`, then create a replication rule with it as the source.
The filters and settings are in the [replication guide](docs/harbor-replication.md).

## Installation

Install the proxy with its Helm chart (Kubernetes 1.30 or later):

```bash
helm install chartproxy --create-namespace --namespace chartproxy oci://8gears.container-registry.com/library/helm-charts-oci-proxy
```

Images are available for amd64, arm64 and armv7. The [releases](https://github.com/container-registry/helm-charts-oci-proxy/releases)
also have binaries for Linux and macOS.

* **Chart values:** see the [chart README](chart/README.md).
* **Docker, TLS, image tags:** see the [installation details](docs/installation.md).
* **Flux:** an `OCIRepository` with a version range needs [`semverFilter: '^[0-9]'`](docs/installation.md#flux), because
  images and charts share one repository.
* **Debugging:** the image has no shell, use [`kubectl debug`](docs/installation.md#debugging).

## Configuration

The proxy runs without any configuration. All settings are environment variables, listed in the
[configuration reference](docs/configuration.md). Besides image rewriting, it can also
[rewrite the URLs of chart dependencies](docs/configuration.md#dependency-url-rewriting).

Both kinds of rewriting change the chart, so `helm verify` against the publisher's signature fails for it.

## Development

This needs Go and [Task](https://taskfile.dev).

```shell
task app:build   # build .bin/proxy
task app:run     # run locally with TLS and debug logging
task app:test
task app:vet
```

For a manual check, start the binary without TLS and pull a chart through it:

```shell
PORT=9000 .bin/proxy registry serve
helm pull --plain-http oci://localhost:9000/charts.jetstack.io/cert-manager-istio-csr --version 0.2.1
```

More documentation is in [docs](docs/README.md).
