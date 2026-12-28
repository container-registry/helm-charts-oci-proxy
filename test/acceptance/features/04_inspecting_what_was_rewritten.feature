Feature: 4. Inspecting what was rewritten
  The OCI manifest the proxy serves carries io.container-registry.chartproxy.images.rewritten and
  io.container-registry.chartproxy.images.unmapped. Each value is a JSON string. An annotation is
  omitted when its list is empty.

  Background:
    Given the chart repositories of the user guide are served

  Scenario: The rewritten list of cert-manager with the setup of chapter 2
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "rewritten" is exactly:
      """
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
      """
    And the manifest has no annotation "io.container-registry.chartproxy.images.unmapped"

  Scenario: Only docker.io mapped, cert-manager is unmapped and has the layer digest of REWRITE_IMAGES=false
    Given the proxy runs without image rewriting
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    And I remember the chart layer digest as "rewriting disabled"
    And I remember the chart digest as "manifest without rewriting"
    Given the proxy is restarted with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the manifest has no annotation "io.container-registry.chartproxy.images.rewritten"
    And the annotation "unmapped" is exactly:
      """
      [
        {"from": "quay.io/jetstack/cert-manager-controller:v1.17.1", "reason": "no-mapping", "tagAssumed": true},
        {"from": "quay.io/jetstack/cert-manager-webhook:v1.17.1", "reason": "no-mapping", "tagAssumed": true},
        {"from": "quay.io/jetstack/cert-manager-cainjector:v1.17.1", "reason": "no-mapping", "tagAssumed": true},
        {"from": "quay.io/jetstack/cert-manager-acmesolver:v1.17.1", "reason": "no-mapping", "tagAssumed": true},
        {"from": "quay.io/jetstack/cert-manager-startupapicheck:v1.17.1", "reason": "no-mapping", "tagAssumed": true}
      ]
      """
    And the chart layer digest equals "rewriting disabled"
    And the chart digest differs from "manifest without rewriting"

  Scenario: With REWRITE_IMAGES=false neither annotation is present
    Given the proxy runs without image rewriting
    When I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the manifest has no annotation "io.container-registry.chartproxy.images.rewritten"
    And the manifest has no annotation "io.container-registry.chartproxy.images.unmapped"

  Scenario: A tag taken from appVersion is marked, because the templates may render another one
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=registry.k8s.io=harbor.example.com/k8s-proxy
    When I render "charts.example.com/fixtures/assumed-tag" version "0.1.0" through the proxy
    And I fetch the manifest of "charts.example.com/fixtures/assumed-tag" version "0.1.0"
    Then the rendered images include "harbor.example.com/k8s-proxy/metrics-server/metrics-server:v0.9.0"
    And the annotation "rewritten" is exactly:
      """
      [{"from": "registry.k8s.io/metrics-server/metrics-server:0.9.0",
        "to": "harbor.example.com/k8s-proxy/metrics-server/metrics-server:0.9.0", "tagAssumed": true}]
      """

  Scenario: An entry names every place of the reference in values.yaml, also in a subchart
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy,ghcr.io=harbor.example.com/ghcr-proxy
    When I fetch the manifest of "charts.example.com/fixtures/umbrella" version "0.1.0"
    Then the annotation "rewritten" contains:
      """
      [{"from": "quay.io/org/top:1", "to": "harbor.example.com/quay-proxy/org/top:1", "paths": ["image"]},
       {"from": "quay.io/org/sub:2", "to": "harbor.example.com/quay-proxy/org/sub:2", "paths": ["charts/sub:image.repository"]}]
      """
    When I fetch the manifest of "charts.example.com/fixtures/edge" version "0.1.0"
    Then the annotation "rewritten" contains:
      """
      [{"from": "ghcr.io/x/anchored:3", "to": "harbor.example.com/ghcr-proxy/x/anchored:3",
        "paths": ["base.repository", "anchored.repository"]}]
      """
    And the annotation "unmapped" contains:
      """
      [{"from": "registry.k8s.io/pause:3.10", "reason": "no-mapping", "paths": ["k8s.repository"]}]
      """

  Scenario: Every "to" is its "from" with the registry host replaced, and helm template renders the "to"
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=harbor.example.com/ghcr-proxy,docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "rewritten" is present
    And every "to" equals its "from" with the mapped registry host replaced by the target
    And every image helm template renders from a "rewritten" entry equals that entry's "to"

  Scenario: A reference found in both values.yaml and the images annotation appears once
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I fetch the manifest of "charts.example.com/bitnami/valkey" version "2.2.3"
    Then the annotation "rewritten" contains exactly one entry from "docker.io/bitnami/valkey:8.0.2-debian-12-r0"

  Scenario: Counters on DIAG_ADDR after pulling cert-manager once into a fresh proxy
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the counter "images_rewritten" is 5
    And the counter "images_unmapped" is 0
    And the counter "image_rewrite_failures" is 0
    And the counters prewarm_requests, prewarm_failures and prewarm_dropped are published
    And the log has one line for "cert-manager" with its counts, not one line per image

  Scenario: harbor_mapping_errors is published with Harbor discovery
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    And the proxy runs with Harbor discovery
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the counter "harbor_mapping_errors" is 0
