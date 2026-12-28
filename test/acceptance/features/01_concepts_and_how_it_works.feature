Feature: 1. Concepts and how it works
  When REWRITE_IMAGES=true, every chart version the proxy prepares goes through discover, map,
  rewrite and an optional pre-warm. For every mapped reference the proxy replaces only the registry
  part of the original text, in place.

  Background:
    Given the chart repositories of the user guide are served

  Scenario: Example from the guide, quay.io mapped to harbor.example.com/quay-proxy
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the pulled chart's "values.yaml" contains the line "repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller"
    And the pulled chart's "values.yaml" does not contain the line "repository: quay.io/jetstack/cert-manager-controller"
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"

  Scenario: Rewriting is process-wide, there is no per-request switch
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1" with the query "rewrite_images=false"
    Then the manifest has the annotation "io.container-registry.chartproxy.images.rewritten"
    When I download the chart layer of that manifest
    Then the downloaded layer contains "repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller" in "cert-manager/values.yaml"

  Scenario: Registries without a mapping are left untouched and reported
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the pulled chart's "values.yaml" contains the line "registry: registry.k8s.io"
    And the annotation "unmapped" contains an entry from "registry.k8s.io/pause:3.10" with reason "no-mapping"

  Scenario: The repository path is never flattened or shortened
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "rewritten" contains:
      """
      [{"from": "ghcr.io/x/y:1", "to": "harbor.example.com/ghcr-proxy/x/y:1"}]
      """

  Scenario: A Docker Hub repository with a single path segment gets library/ inserted
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the pulled chart's "values.yaml" contains the line "image: harbor.example.com/dockerhub-proxy/library/nginx:1.27"
    And the annotation "rewritten" contains:
      """
      [{"from": "docker.io/nginx:1.27", "to": "harbor.example.com/dockerhub-proxy/library/nginx:1.27"}]
      """

  Scenario Outline: Templates, block scalars and escaped registries are skipped and reported
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "unmapped" contains an entry with reason "<reason>"
    And the pulled chart's "values.yaml" contains the line "<unchanged line>"

    Examples:
      | reason       | unchanged line                       |
      | template     | image: "{{ .Values.single.image }}"  |
      | block-scalar | ghcr.io/x/block:1                    |
      | escaped      | image: "gh\\u0063r.io/x/esc:1"      |

  Scenario: Values containing :// are URLs and are ignored
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "rewritten" is present
    And the pulled chart's "values.yaml" contains the line "image: https://ghcr.io/x/url:1"
    And neither annotation mentions "ghcr.io/x/url"

  Scenario: YAML anchors, aliases and merge keys are followed
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the rendered images include "harbor.example.com/ghcr-proxy/x/anchored:3"
    And the rendered images include "harbor.example.com/ghcr-proxy/x/anchored:4"

  Scenario: Subchart directories under charts/ are walked
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I render "charts.example.com/fixtures/umbrella" version "0.1.0" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/org/top:1"
    And the rendered images include "harbor.example.com/quay-proxy/org/sub:2"

  Scenario: Images that appear only inside templates/ are not discovered and not rewritten
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "rewritten" is present
    And the rendered images include "busybox:1.36"
    And neither annotation mentions "busybox"

  Scenario: A chart in which nothing was rewritten is served byte for byte as upstream
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "unmapped" contains 5 entries with reason "no-mapping"
    And the chart layer is byte for byte the upstream archive
    And I remember the chart layer digest as "nothing rewritten"
    Given the proxy is restarted without image rewriting
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the chart layer digest equals "nothing rewritten"

  Scenario: A chart in which rewriting fails is served unmodified, with a warning in the log
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I fetch the manifest of "charts.example.com/fixtures/broken" version "0.1.0"
    Then the chart layer is byte for byte the upstream archive
    And the counter "image_rewrite_failures" is 1
    And the log has a warning that names "broken"

  Scenario: A rewritten chart has a different digest than the upstream chart
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the chart layer differs from the upstream archive

  Scenario: Supported layouts: registry-only keys are rewritten by exact path, look-alike keys are not
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy,registry.k8s.io=harbor.example.com/k8s-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.example.com/fixtures/registry-keys" version "0.1.0" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.21.3"
      image: "harbor.example.com/k8s-proxy/ingress-nginx/controller:v1.15.1"
      """
    When I pull "charts.example.com/fixtures/registry-keys" version "0.1.0" through the proxy
    Then the pulled chart's "values.yaml" contains the line "imageRegistry: harbor.example.com/quay-proxy"
    And the pulled chart's "values.yaml" contains the line "registry: harbor.example.com/k8s-proxy"
    And the pulled chart's "values.yaml" contains the line "defaultRegistry: docker.io"
    And the pulled chart's "values.yaml" contains the line "registry: txt"
    And the annotation "rewritten" is exactly:
      """
      [{"from": "quay.io", "to": "harbor.example.com/quay-proxy"},
       {"from": "registry.k8s.io", "to": "harbor.example.com/k8s-proxy"}]
      """
    And the annotation "unmapped" contains an entry from "cert-manager-controller:v1.21.3" with reason "implicit-registry-disabled"
    And the annotation "unmapped" contains an entry from "ingress-nginx/controller:v1.15.1" with reason "implicit-registry-disabled"

  Scenario: Supported layouts: hub, defaultRegistry, templated tag, name, keys ending in Image and refs under images
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,ghcr.io=harbor.example.com/ghcr-proxy,cr.l5d.io=harbor.example.com/l5d-proxy
    When I render "charts.example.com/fixtures/image-maps" version "0.1.0" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/dockerhub-proxy/istio/ztunnel:1.31.0"
      image: "harbor.example.com/ghcr-proxy/kyverno/readiness-checker:v0.1.0"
      image: "harbor.example.com/dockerhub-proxy/grafana/grafana:12.0.0-distroless"
      image: "harbor.example.com/l5d-proxy/linkerd/proxy:12.0.0"
      image: "harbor.example.com/l5d-proxy/linkerd/controller:12.0.0"
      image: "harbor.example.com/ghcr-proxy/kedacore/http-add-on-operator:12.0.0"
      image: "harbor.example.com/dockerhub-proxy/chubaofs/cfs-server:3.2.0"
      image: "harbor.example.com/dockerhub-proxy/prom/prometheus:v2.55.1"
      """
    And the annotation "rewritten" contains:
      """
      [{"from": "docker.io/grafana/grafana", "to": "harbor.example.com/dockerhub-proxy/grafana/grafana"}]
      """
    And the annotation "rewritten" contains an entry to "harbor.example.com/dockerhub-proxy/chubaofs/cfs-server:3.2.0"
    And the annotation "rewritten" contains an entry to "harbor.example.com/dockerhub-proxy/prom/prometheus:v2.55.1"
    And the manifest has no annotation "io.container-registry.chartproxy.images.unmapped"
    When I pull "charts.example.com/fixtures/image-maps" version "0.1.0" through the proxy
    Then the pulled chart's "Chart.yaml" contains the line "image: harbor.example.com/dockerhub-proxy/istio/ztunnel:1.31.0"
