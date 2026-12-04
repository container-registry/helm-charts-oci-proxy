Feature: 11. Limitations and troubleshooting

  Background:
    Given the chart repositories of the user guide are served

  Scenario: global.imageRegistry overrides the rewrite
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy with "--set global.imageRegistry=registry.example.org"
    Then the rendered images are:
      """
      image: registry.example.org/bitnami/valkey:8.0.2-debian-12-r0
      """

  Scenario: A rewritten chart is a different archive with a different digest
    Given the proxy runs without image rewriting
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    And I remember the chart digest as "upstream"
    Given the proxy is restarted with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the chart digest differs from "upstream"
    And the chart layer differs from the upstream archive

  Scenario: A mapping change gives a new digest on the next preparation of the same version
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    And the proxy runs with Harbor discovery and IMAGE_MAPPING_TTL=1 MANIFEST_CACHE_TTL=1
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "rewritten" contains 5 entries
    And I remember the chart digest as "first mapping"
    When the project "quay-proxy" is deleted in Harbor
    And Harbor has these proxy cache projects:
      | project       | endpoint | type | url             |
      | quay-mirror-2 | quay     | docker-registry | https://quay.io |
    And I wait 3 seconds
    And I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "rewritten" contains an entry to "harbor.example.com/quay-mirror-2/jetstack/cert-manager-controller:v1.17.1"
    And the chart digest differs from "first mapping"

  Scenario: A chart already served keeps a verifiable blob after the mapping changed
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    And the proxy runs with Harbor discovery and IMAGE_MAPPING_TTL=1 MANIFEST_CACHE_TTL=60
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "rewritten" contains 5 entries
    When the project "quay-proxy" is deleted in Harbor
    And I wait 2 seconds
    And I fetch the manifest of "charts.example.com/fixtures/dupes" version "0.1.0"
    And I download the chart layer of the "charts.jetstack.io/cert-manager" manifest served first
    Then the downloaded layer matches the digest in that manifest
    And the downloaded layer contains "harbor.example.com/quay-proxy/jetstack/cert-manager-controller" in "cert-manager/values.yaml"

  Scenario: Nested charts/*.tgz are passed through unchanged and listed as nested-archive
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I render "charts.example.com/fixtures/umbrella" version "0.1.0" through the proxy
    Then the annotation "unmapped" contains an entry from a path ending in "charts/nested-0.1.0.tgz" with reason "nested-archive"
    And the rendered images include "quay.io/org/nested:3"
    And the rendered images include "harbor.example.com/quay-proxy/org/sub:2"
    And the pulled chart's "charts/nested-0.1.0.tgz" is byte for byte the upstream one

  Scenario: Harbor proxy_cache_filter_pattern is ignored
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And the Harbor project "quay-proxy" has proxy_cache_filter_pattern "jetstack/cert-manager-controller"
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    And the proxy runs with Harbor discovery
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
    And the annotation "rewritten" contains 5 entries
