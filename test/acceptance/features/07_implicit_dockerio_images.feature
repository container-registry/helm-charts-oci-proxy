Feature: 7. Implicit docker.io images
  References without a registry are Docker Hub images. With REWRITE_IMPLICIT_REGISTRY=true (default)
  they are treated as docker.io and rewritten, but only when no sibling registry key exists in the
  same map, nor in the same map of a parent chart or subchart; with false they are reported as unmapped.

  Background:
    Given the chart repositories of the user guide are served

  Scenario: REWRITE_IMPLICIT_REGISTRY defaults to true
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.example.com/demo/demo" version "0.1.0" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/dockerhub-proxy/library/nginx:1.16.0"
      image: busybox
      """
    And the annotation "rewritten" contains:
      """
      [{"from": "nginx:1.16.0", "to": "harbor.example.com/dockerhub-proxy/library/nginx:1.16.0", "tagAssumed": true}]
      """
    And no rendered image contains "harbor.example.com" twice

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
      | false    | nginx:1.16.0                                            | unmapped   | {"from": "nginx:1.16.0", "reason": "implicit-registry-disabled", "tagAssumed": true}                         |
      | true     | harbor.example.com/dockerhub-proxy/library/nginx:1.16.0 | rewritten  | {"from": "nginx:1.16.0", "to": "harbor.example.com/dockerhub-proxy/library/nginx:1.16.0", "tagAssumed": true} |

  Scenario: A reference without a registry next to a sibling registry key is not rewritten
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,ghcr.io=harbor.example.com/ghcr-proxy REWRITE_IMPLICIT_REGISTRY=true
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the annotation "rewritten" is present
    And the pulled chart's "values.yaml" contains the line "repository: bitnami/redis"
    And the pulled chart's "values.yaml" contains the line "registry: """
    And the annotation "rewritten" has no entry from "bitnami/redis:7"
    And the annotation "unmapped" contains an entry from "bitnami/redis:7" with reason "implicit-registry-disabled"

  Scenario: A chart-wide registry key keeps references without a registry unchanged
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy,registry.k8s.io=harbor.example.com/k8s-proxy,docker.io=harbor.example.com/dockerhub-proxy REWRITE_IMPLICIT_REGISTRY=true
    When I render "charts.example.com/fixtures/registry-keys" version "0.1.0" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.21.3"
      image: "harbor.example.com/k8s-proxy/ingress-nginx/controller:v1.15.1"
      """
    And no rendered image contains "harbor.example.com" twice
    And the annotation "unmapped" contains an entry from "ingress-nginx/controller:v1.15.1" with reason "implicit-registry-disabled"

  Scenario: A registry without host is a Docker Hub namespace, references under image maps get docker.io
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,ghcr.io=harbor.example.com/ghcr-proxy,cr.l5d.io=harbor.example.com/l5d-proxy REWRITE_IMPLICIT_REGISTRY=true
    When I render "charts.example.com/fixtures/image-maps" version "0.1.0" through the proxy
    Then the rendered images include "harbor.example.com/dockerhub-proxy/chubaofs/cfs-server:3.2.0"
    And the rendered images include "harbor.example.com/dockerhub-proxy/prom/prometheus:v2.55.1"
    And no rendered image contains "harbor.example.com" twice

  Scenario: A parent chart overriding a subchart's repository keeps the subchart's registry
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy REWRITE_IMPLICIT_REGISTRY=true
    When I render "charts.example.com/fixtures/parent-registry" version "0.1.0" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/dockerhub-proxy/apache/airflow:3.2.2"
      image: "harbor.example.com/dockerhub-proxy/bitnamilegacy/postgresql:16.1.0"
      """
    And no rendered image contains "harbor.example.com" twice
    And the annotation "unmapped" contains an entry from "bitnamilegacy/postgresql:16.1.0" with reason "implicit-registry-disabled"
