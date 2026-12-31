# --platform=$BUILDPLATFORM: run the compiler natively and cross-compile via
# GOOS/GOARCH; building the arm images under QEMU takes ~10x longer.
FROM --platform=$BUILDPLATFORM cgr.dev/chainguard/go:latest@sha256:79e9738562ed42f59da25f5353e589704aa09c28388a3d24a3e671436d45ce8e AS build
ARG VERSION=dev
ARG TARGETOS TARGETARCH TARGETVARIANT
ENV CGO_ENABLED=0
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} go build -trimpath -ldflags "-s -w -X github.com/container-registry/helm-charts-oci-proxy/internal/version.Version=${VERSION}" -o /proxy .

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS runtime
ARG VERSION=dev
LABEL org.opencontainers.image.title="helm-charts-oci-proxy" \
      org.opencontainers.image.source="https://github.com/container-registry/helm-charts-oci-proxy" \
      org.opencontainers.image.description="Transparently proxies traditional Helm Chart Repositories as OCI artifacts" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="${VERSION}"
ENV PORT=9000
ENV USE_TLS=false
# The base image starts in /home/nonroot, which user 65534 cannot enter; the
# default certificate paths are relative.
WORKDIR /
# Debian's bundle still trusts roots that Mozilla distrusts and lacks newer ones.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /proxy /proxy
USER 65534
EXPOSE 9000
CMD ["/proxy", "registry", "serve"]

FROM gcr.io/distroless/static-debian13:debug-nonroot@sha256:3e7f48d714a3298b4df1a69fbc8809dd6fadd16c306838862fffc2895b168158 AS busybox

# --target debug: the tools in hack/ read cgroup files with `docker exec cat`.
FROM runtime AS debug
COPY --from=busybox /busybox /busybox
ENV PATH=/busybox

FROM runtime
