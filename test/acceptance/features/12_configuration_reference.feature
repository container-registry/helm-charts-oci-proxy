Feature: 12. Configuration reference
  All settings are process-wide environment variables. A variable that is set but empty is treated as
  unset; an invalid value stops the start.

  Background:
    Given the chart repositories of the user guide are served

  Scenario Outline: An invalid value of <variable> stops the start
    When I start the proxy with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy <variable>=<value>
    Then the proxy does not start
    And the log names "<variable>"

    Examples:
      | variable                   | value     |
      | REWRITE_IMAGES             | sometimes |
      | REWRITE_IMPLICIT_REGISTRY  | maybe     |
      | IMAGE_MAPPING_TTL          | soon      |
      | IMAGE_MAPPING_TTL          | 0         |
      | PREWARM_IMAGES             | maybe     |
      | PREWARM_BLOBS              | maybe     |
      | PREWARM_CONCURRENCY        | many      |
      | PREWARM_CONCURRENCY        | 0         |
      | PREWARM_REFERENCE          | latest    |
      | PREWARM_PLATFORMS          | amd64     |
      | PREWARM_SKIP_DISABLED      | maybe     |
      | PREWARM_REGISTRY           | harbor.example.com |
      | AUTO_PROVISION_PROXY_CACHE | maybe     |

  Scenario: Every invalid variable is reported, not only the first
    When I start the proxy with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy PREWARM_IMAGES=maybe PREWARM_CONCURRENCY=many
    Then the proxy does not start
    And the log names "PREWARM_IMAGES"
    And the log names "PREWARM_CONCURRENCY"

  Scenario: Variables that are set but empty are treated as unset
    When I start the proxy with:
      | REWRITE_IMAGES             |  |
      | IMAGE_MIRRORS              |  |
      | HARBOR_URL                 |  |
      | HARBOR_USERNAME            |  |
      | HARBOR_PASSWORD            |  |
      | REWRITE_IMPLICIT_REGISTRY  |  |
      | IMAGE_MAPPING_TTL          |  |
      | PREWARM_IMAGES             |  |
      | PREWARM_BLOBS              |  |
      | PREWARM_CONCURRENCY        |  |
      | PREWARM_REFERENCE          |  |
      | PREWARM_PLATFORMS          |  |
      | PREWARM_SKIP_DISABLED      |  |
      | PREWARM_REGISTRY           |  |
      | PREWARM_USERNAME           |  |
      | PREWARM_PASSWORD           |  |
      | AUTO_PROVISION_PROXY_CACHE |  |
    And I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the chart layer is byte for byte the upstream archive
    And the manifest has no annotation "io.container-registry.chartproxy.images.rewritten"

  Scenario: REWRITE_IMAGES defaults to false
    Given the proxy runs without image rewriting
    When I fetch the manifest of "charts.example.com/bitnami/valkey" version "2.2.3"
    Then the chart layer is byte for byte the upstream archive
    And the manifest annotation "images" contains "docker.io/bitnami/valkey:8.0.2-debian-12-r0"

  Scenario: HARBOR_URL alone is a mapping source
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    When I start the proxy with REWRITE_IMAGES=true HARBOR_URL=https://harbor.example.com HARBOR_USERNAME=robot$chartproxy-images HARBOR_PASSWORD=<robot-secret>
    And I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    Then the annotation "rewritten" contains 5 entries

  Scenario: An invalid value of an existing variable still stops the start
    When I start the proxy with PORT=notaport
    Then the proxy does not start
    And the log names "PORT"

  Scenario: REWRITE_DEPENDENCIES=true still requires PROXY_HOST
    When I start the proxy with REWRITE_DEPENDENCIES=true
    Then the proxy does not start
    And the log names "PROXY_HOST"
