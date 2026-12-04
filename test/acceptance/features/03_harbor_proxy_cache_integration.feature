Feature: 3. Harbor proxy cache integration
  The proxy lists all Harbor projects, keeps the proxy cache projects (projects with a registry
  endpoint), and maps the host of each project's endpoint URL to <HARBOR_URL host>/<project name>.

  Background:
    Given the chart repositories of the user guide are served
    And Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list

  Scenario: The mapping is read from Harbor, with IMAGE_MIRRORS unset
    Given the proxy runs with Harbor discovery
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
      - --acme-http01-solver-image=harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver:v1.17.1
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck:v1.17.1"
      """

  Scenario: The hub.docker.com endpoint URL folds into docker.io
    Given Harbor has these proxy cache projects:
      | project         | endpoint   | type       | url                    |
      | dockerhub-proxy | docker-hub | docker-hub | https://hub.docker.com |
    And the proxy runs with Harbor discovery
    When I render "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy
    Then the rendered images include "harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0"

  Scenario: A docker-registry endpoint for registry.k8s.io maps registry.k8s.io
    Given Harbor has these proxy cache projects:
      | project   | endpoint        | type            | url                     |
      | k8s-proxy | docker-registry | docker-registry | https://registry.k8s.io |
    And the proxy runs with Harbor discovery
    When I render "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then the rendered images include "harbor.example.com/k8s-proxy/pause:3.10"

  Scenario: A static IMAGE_MIRRORS entry wins over Harbor for the same upstream host
    Given the proxy runs with Harbor discovery and IMAGE_MIRRORS=quay.io=mirror.example.com/static-quay
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "mirror.example.com/static-quay/jetstack/cert-manager-controller:v1.17.1"
    And no rendered image starts with "harbor.example.com/"

  Scenario: Projects and endpoints are read across pages
    Given Harbor lists 150 other projects and 150 other registry endpoints before them
    And the proxy runs with Harbor discovery
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"

  Scenario: A deleted proxy cache project stops being used after IMAGE_MAPPING_TTL plus MANIFEST_CACHE_TTL
    Given the proxy runs with Harbor discovery and IMAGE_MAPPING_TTL=1 MANIFEST_CACHE_TTL=1
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
    When the project "quay-proxy" is deleted in Harbor
    And I wait 3 seconds
    And I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "quay.io/jetstack/cert-manager-controller:v1.17.1"
    And the annotation "unmapped" contains 5 entries with reason "no-mapping"

  Scenario: Harbor unreachable, charts are served with the last mapping that was read successfully
    Given the proxy runs with Harbor discovery and IMAGE_MAPPING_TTL=1 MANIFEST_CACHE_TTL=1
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
    When I note the counter "harbor_mapping_errors"
    And Harbor becomes unreachable
    And I wait 3 seconds
    And I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
    And the counter "harbor_mapping_errors" has increased

  Scenario: Harbor unreachable from the start, charts are served with IMAGE_MIRRORS only
    Given Harbor is unreachable
    And the proxy runs with Harbor discovery and IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "quay.io/jetstack/cert-manager-controller:v1.17.1"
    And the counter "harbor_mapping_errors" is at least 1
    When I render "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy
    Then the rendered images include "harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0"

  @harbor
  Scenario: The robot of step 2 can list the proxy cache project and its endpoint
    Then the robot lists the project "quay-proxy" with a registry_id greater than 0
    And the robot lists a registry endpoint with the URL "https://quay.io"

  @harbor @network
  Scenario: Render the real cert-manager with the mapping of a real Harbor
    Given the proxy runs with Harbor discovery
    When I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "<harbor host>/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
