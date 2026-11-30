Feature: 7. Implicit docker.io images
  References without a registry are Docker Hub images. With REWRITE_IMPLICIT_REGISTRY=false (default)
  they are reported as unmapped; with true they are treated as docker.io and rewritten, but only when
  no sibling registry key exists in the same map.

  Background:
    Given the chart repositories of the user guide are served

  Scenario Outline: The chart created by helm create, with REWRITE_IMPLICIT_REGISTRY=<implicit>
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy REWRITE_IMPLICIT_REGISTRY=<implicit>
    When I render "charts.example.com/demo/demo" version "0.1.0" through the proxy
    Then the rendered images are:
      """
      image: "<nginx>"
      image: busybox
      """
    And the annotation "<annotation>" contains:
      """
      [<entry>]
      """
    And neither annotation mentions "busybox"
    And no rendered image contains "harbor.example.com" twice

    Examples:
      | implicit | nginx                                                   | annotation | entry                                                                                    |
      | false    | nginx:1.16.0                                            | unmapped   | {"from": "nginx:1.16.0", "reason": "implicit-registry-disabled"}                         |
      | true     | harbor.example.com/dockerhub-proxy/library/nginx:1.16.0 | rewritten  | {"from": "nginx:1.16.0", "to": "harbor.example.com/dockerhub-proxy/library/nginx:1.16.0"} |

  Scenario: A reference without a registry next to a sibling registry key is not rewritten
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,ghcr.io=harbor.example.com/ghcr-proxy REWRITE_IMPLICIT_REGISTRY=true
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "rewritten" is present
    And the pulled chart's "values.yaml" contains the line "repository: bitnami/redis"
    And the pulled chart's "values.yaml" contains the line "registry: """
    And the annotation "rewritten" has no entry from "bitnami/redis:7"
    And the annotation "unmapped" contains an entry from "bitnami/redis:7" with reason "implicit-registry-disabled"
