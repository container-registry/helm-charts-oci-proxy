Feature: 2. Quick start with a static mirror
  Pull cert-manager through the proxy with its quay.io images pointed at a mirror, without Harbor.
  The mirror host does not have to exist; nothing pulls an image.

  Background:
    Given the chart repositories of the user guide are served

  Scenario: Render cert-manager without and with a static mapping
    Given the proxy runs without image rewriting
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images are:
      """
      image: "quay.io/jetstack/cert-manager-cainjector:v1.17.1"
      image: "quay.io/jetstack/cert-manager-controller:v1.17.1"
      - --acme-http01-solver-image=quay.io/jetstack/cert-manager-acmesolver:v1.17.1
      image: "quay.io/jetstack/cert-manager-webhook:v1.17.1"
      image: "quay.io/jetstack/cert-manager-startupapicheck:v1.17.1"
      """
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy as "step 1"
    Given the proxy is restarted with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
      - --acme-http01-solver-image=harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver:v1.17.1
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck:v1.17.1"
      """
    And no rendered image starts with "quay.io/"
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the chart digest differs from the one pulled as "step 1"
    And the pulled chart's "values.yaml" differs from the one pulled as "step 1" only on 5 lines, all matching "repository: "

  @network
  Scenario: Render the real cert-manager 1.17.1 from charts.jetstack.io
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
      - --acme-http01-solver-image=harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver:v1.17.1
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck:v1.17.1"
      """
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the pulled chart's "values.yaml" differs from the upstream file only on 5 lines, all matching "repository: "

  Scenario: The longest repository prefix wins, on whole path segments
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,docker.io/bitnami=harbor.example.com/dockerhub-proxy/bitnamilegacy,quay.io/jetstack=harbor.example.com/jetstack,quay.io/jet=harbor.example.com/wrong
    When I render "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy
    Then the rendered images are:
      """
      image: harbor.example.com/dockerhub-proxy/bitnamilegacy/valkey:8.0.2-debian-12-r0
      """
    When I pull "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy
    Then every "registry: docker.io" line of the pulled chart's "values.yaml" reads "registry: harbor.example.com/dockerhub-proxy"
    And all 5 entries of the "images" annotation of the pulled chart start with "harbor.example.com/dockerhub-proxy/bitnamilegacy/"
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the pulled chart's "values.yaml" contains the line "repository: harbor.example.com/jetstack/cert-manager-controller"

  Scenario: An excluded prefix is not rewritten and listed as excluded
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,docker.io/bitnami=-
    When I fetch the manifest of "charts.example.com/fixtures/annotated" version "0.1.0"
    Then the annotation "unmapped" contains an entry from "docker.io/bitnami/nginx:1.27.3-debian-12-r0" with reason "excluded"
    And the chart layer is byte for byte the upstream archive

  Scenario: REWRITE_IMAGES=true without a mapping source is rejected at start
    When I start the proxy with REWRITE_IMAGES=true
    Then the proxy does not start
    And the log names "REWRITE_IMAGES"

  Scenario Outline: An IMAGE_MIRRORS entry with an invalid key or target is rejected at start
    When I start the proxy with REWRITE_IMAGES=true IMAGE_MIRRORS=<entry>
    Then the proxy does not start
    And the log names "IMAGE_MIRRORS"

    Examples:
      | entry                                          |
      | https://quay.io=harbor.example.com/quay-proxy  |
      | quay.io/Jetstack=harbor.example.com/quay-proxy |
      | quay.io/=harbor.example.com/quay-proxy         |
      | quay.io=https://harbor.example.com/quay-proxy  |
      | quay.io=harbor.example.com:99999/quay-proxy    |
      | quay.io=                                       |
      | quay.io                                        |

  Scenario: Every invalid IMAGE_MIRRORS value is reported, not only the first
    When I start the proxy with REWRITE_IMAGES=true IMAGE_MIRRORS=https://quay.io=harbor.example.com/a,ghcr.io=https://harbor.example.com/b
    Then the proxy does not start
    And the log names "https://quay.io"
    And the log names "https://harbor.example.com/b"
