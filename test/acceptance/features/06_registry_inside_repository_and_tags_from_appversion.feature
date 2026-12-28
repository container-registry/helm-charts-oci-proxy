Feature: 6. Registry inside repository and tags from appVersion
  Charts without a registry key, such as cert-manager, carry the registry as the first path segment
  of repository. A commented-out key is not a value. An empty or missing tag is reported with the
  chart's appVersion and marked as assumed.

  Background:
    Given the chart repositories of the user guide are served
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy,ghcr.io=harbor.example.com/ghcr-proxy

  Scenario: The quay.io prefix of repository is replaced; the commented-out registry stays a comment
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the pulled chart's "values.yaml" contains the line "# registry: quay.io" 5 times
    And the lines of the pulled chart's "values.yaml" matching "repository: " are:
      """
      repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller
      repository: harbor.example.com/quay-proxy/jetstack/cert-manager-webhook
      repository: harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector
      repository: harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver
      repository: harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck
      """
    And line numbers of the pulled chart's "values.yaml" match the upstream file
    And the pulled chart's "values.yaml" has as many lines matching "tag:" as the upstream file

  Scenario: The rewritten annotation lists each reference with the appVersion tag
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "rewritten" contains:
      """
      [{"from": "quay.io/jetstack/cert-manager-controller:v1.17.1",
        "to": "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1", "tagAssumed": true}]
      """

  Scenario: A digest is kept unchanged, also as repo:tag@sha256
    When I fetch the manifest of "charts.example.com/fixtures/edge" version "0.1.0"
    Then the annotation "rewritten" contains:
      """
      [{"from": "ghcr.io/x/digest@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
        "to": "harbor.example.com/ghcr-proxy/x/digest@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
       {"from": "ghcr.io/x/both:1.2@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
        "to": "harbor.example.com/ghcr-proxy/x/both:1.2@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}]
      """

  Scenario: A numeric tag is reported as Helm renders it
    When I fetch the manifest of "charts.example.com/fixtures/edge" version "0.1.0"
    Then the annotation "rewritten" contains:
      """
      [{"from": "ghcr.io/x/floaty:1.1", "to": "harbor.example.com/ghcr-proxy/x/floaty:1.1"}]
      """

  Scenario: In an image string only the registry prefix is replaced
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the pulled chart's "values.yaml" contains the line "image: "harbor.example.com/ghcr-proxy/x/y:1""

  @network
  Scenario: The real cert-manager 1.17.1 values.yaml keeps its line numbers
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then lines 141 to 147 of the pulled chart's "values.yaml" are:
      """
        # The container registry to pull the manager image from.
        # +docs:property
        # registry: quay.io

        # The container image for the cert-manager controller.
        # +docs:property
        repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller
      """
    And the numbered lines of the pulled chart's "values.yaml" matching "repository: " are:
      """
      147:  repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller
      880:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-webhook
      1189:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector
      1248:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver
      1381:    repository: harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck
      """
