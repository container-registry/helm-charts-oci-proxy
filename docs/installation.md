# Installation details

The short version is in the [README](../README.md#installation). All Helm chart values are listed in the
[chart README](../chart/README.md).

## Outside Kubernetes

The container image runs with any container runtime. It listens on port `9000` and needs no configuration.
`latest` is fine for a first try, for anything that stays running pin a release tag `vX.Y.Z` (see [tags](#image-and-chart-tags)):

```bash
docker run --rm -p 9000:9000 8gears.container-registry.com/library/helm-charts-oci-proxy:latest
```

Helm expects OCI registries to speak HTTPS. Against a plain HTTP instance, pass `--plain-http`:

```bash
helm pull --plain-http oci://localhost:9000/charts.jetstack.io/cert-manager --version 1.11.2
```

To serve TLS directly, mount a certificate and key and set `USE_TLS=true`. The example expects your `tls.crt` and
`tls.key` in the local folder `certs`. `CERT_FILE` and `KEY_FILE`
name the files inside the container. Without them the proxy looks for `certs/registry.pem` and
`certs/registry-key.pem` relative to its working directory, which is `/` in the image, so the defaults resolve to
`/certs/registry.pem` and `/certs/registry-key.pem`.

```bash
docker run --rm -p 9000:9000 \
  -e USE_TLS=true -e CERT_FILE=/certs/tls.crt -e KEY_FILE=/certs/tls.key \
  -v "$PWD/certs:/certs:ro" \
  8gears.container-registry.com/library/helm-charts-oci-proxy:latest
```

Harbor, Helm and other OCI clients then talk to `https://<host>:9000` without extra flags, provided they trust
the certificate. Alternatively run the proxy behind a reverse proxy or ingress that terminates TLS, as the Helm
chart does.

If the certificate or key is missing or invalid, the proxy prints the error and exits with status 1.

### Binaries

Every [release](https://github.com/container-registry/helm-charts-oci-proxy/releases) has tarballs for Linux and macOS
13 or later (amd64 and arm64), since v2.2.0 also for Linux on armv7, with their hashes in `checksums.txt`. Start the unpacked binary with:

```bash
PORT=9000 ./helm-charts-oci-proxy registry serve
```

## Image and chart tags

The image and the Helm chart share the repository `8gears.container-registry.com/library/helm-charts-oci-proxy`
and are told apart by their tags:

| Tag | Artifact |
|-----|----------|
| `vX.Y.Z` | Application image of [release](https://github.com/container-registry/helm-charts-oci-proxy/releases) `vX.Y.Z` |
| `latest` | Image of the latest application release |
| `main`, `main-<7-char sha>` | Unreleased build of `main`. Commits that only change docs or the chart get none, and a commit superseded while queued may be skipped too. List the tags first (`oras repo tags 8gears.container-registry.com/library/helm-charts-oci-proxy`) before pulling a specific SHA |
| `X.Y.Z` | Helm chart `X.Y.Z` (git tag `chart-vX.Y.Z`), whose `appVersion` pins the matching image tag |

Pulling a chart tag with `docker pull` fails with `unsupported media type application/vnd.cncf.helm.config.v1+json`.
Use `helm pull oci://.../helm-charts-oci-proxy --version X.Y.Z` for charts and `docker pull ...:vX.Y.Z` for images.
Every release image is signed with cosign and carries an SBOM attestation. The verification commands are in the release notes.

The image is built for `linux/amd64`, `linux/arm64` and, since v2.2.0, `linux/arm/v7`.

## Flux

Flux reads the image tags `vX.Y.Z` as semantic versions too. An `OCIRepository` that follows the chart with a version
range therefore needs a `semverFilter`, otherwise it can select an application image instead of a chart:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: helm-charts-oci-proxy
  namespace: chartproxy
spec:
  interval: 1h
  url: oci://8gears.container-registry.com/library/helm-charts-oci-proxy
  ref:
    semver: ">=2.1.0 <3.0.0"
    semverFilter: '^[0-9]'
  layerSelector:
    mediaType: application/vnd.cncf.helm.chart.content.v1.tar+gzip
    operation: copy
```

## Debugging

Since v2.2.0 the image has no shell. Attach an ephemeral container to a running pod instead:

```bash
kubectl -n chartproxy debug -it <pod> --image=busybox --target=helm-charts-oci-proxy
```

In a cluster without internet access, use a `busybox` image from your own registry.
