Feature: 9. Auto-provisioning proxy cache projects
  With AUTO_PROVISION_PROXY_CACHE=true the proxy creates a Harbor registry endpoint named auto-<host>
  and a private proxy cache project named proxy-<host> for an upstream host without a mapping that
  AUTO_PROVISION_HOSTS allows. IP addresses and single-label hosts are refused unless
  ALLOW_PRIVATE_NETWORKS=true. The new project is used from the next preparation of a chart.

  Background:
    Given the chart repositories of the user guide are served
    And a Harbor without a quay.io proxy cache project

  Scenario: Pulling cert-manager creates proxy-quay-io; the next preparation uses it
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io MANIFEST_CACHE_TTL=1 IMAGE_MAPPING_TTL=1
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the annotation "unmapped" contains 5 entries with reason "no-mapping"
    And within 10 seconds Harbor has a project "proxy-quay-io" with a registry_id greater than 0 and metadata.public "false"
    And the Harbor project "proxy-quay-io" has metadata.max_upstream_conn "-1"
    And Harbor has a registry endpoint "auto-quay-io" of type "docker-registry" with the URL "https://quay.io"
    When I wait 3 seconds
    And I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images include "harbor.example.com/proxy-quay-io/jetstack/cert-manager-controller:v1.17.1"
    And the annotation "rewritten" contains 5 entries

  Scenario: Restarting the proxy and pulling again creates no second project and logs no error
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds Harbor has a project "proxy-quay-io" with a registry_id greater than 0 and metadata.public "false"
    Given the proxy is restarted with the same settings
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    And I wait 2 seconds
    Then Harbor has exactly 1 project named "proxy-quay-io"
    And Harbor has exactly 1 registry endpoint named "auto-quay-io"
    And the log contains no "error"

  Scenario: An endpoint that already exists (HTTP 409) is treated as success
    Given Harbor has a registry endpoint "auto-quay-io" of type "docker-registry" for "https://quay.io" and no project
    And the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds Harbor has a project "proxy-quay-io" on the registry endpoint "auto-quay-io"

  Scenario Outline: Endpoint type and names per upstream host
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=docker.io,ghcr.io,gcr.io,registry.example.com:5000
    When I pull "charts.example.com/fixtures/multi" version "0.1.0" through the proxy
    Then within 10 seconds Harbor has a registry endpoint "<endpoint>" of type "<type>"
    And within 10 seconds Harbor has a project "<project>" with a registry_id greater than 0 and metadata.public "false"

    Examples:
      | endpoint                       | type            | project                         |
      | auto-docker-io                 | docker-hub      | proxy-docker-io                 |
      | auto-ghcr-io                   | github-ghcr     | proxy-ghcr-io                   |
      | auto-gcr-io                    | docker-registry | proxy-gcr-io                    |
      | auto-registry-example-com-5000 | docker-registry | proxy-registry-example-com-5000 |

  Scenario: A trailing dot is dropped, and a host whose slug breaks Harbor's name rules gets a hashed name
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io,*.ch
    When I fetch the manifest of "charts.example.com/fixtures/names" version "0.1.0"
    Then within 10 seconds Harbor has a project "proxy-quay-io" with a registry_id greater than 0 and metadata.public "false"
    And Harbor has a registry endpoint "auto-quay-io" of type "docker-registry" with the URL "https://quay.io"
    And within 10 seconds Harbor has a project "proxy-xn-bcher-kva-ch-96765cb7" with a registry_id greater than 0 and metadata.public "false"
    And Harbor has a registry endpoint "auto-xn-bcher-kva-ch-96765cb7" of type "docker-registry" with the URL "https://xn--bcher-kva.ch"

  Scenario: Amazon ECR and Azure Container Registry hosts are skipped with a log line
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=*
    When I fetch the manifest of "charts.example.com/fixtures/cloud" version "0.1.0"
    And I wait 2 seconds
    Then Harbor received no create requests
    And the annotation "unmapped" contains an entry from "123456789012.dkr.ecr.eu-central-1.amazonaws.com/app:1" with reason "no-mapping"
    And the annotation "unmapped" contains an entry from "example.azurecr.io/app:1" with reason "no-mapping"
    And the log names "123456789012.dkr.ecr.eu-central-1.amazonaws.com"
    And the log names "example.azurecr.io"

  Scenario: The Harbor host and static mirror targets get no proxy cache
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=* IMAGE_MIRRORS=docker.io=mirror.example.com/dockerhub
    When I fetch the manifest of "charts.example.com/fixtures/own" version "0.1.0"
    And I wait 2 seconds
    Then Harbor received no create requests
    And the annotation "unmapped" contains an entry from "harbor.example.com/team/app:1" with reason "no-mapping"
    And the log names "harbor.example.com: the Harbor this proxy maps to"
    And the log names "mirror.example.com: a mirror target"

  # The failed first read is cached for IMAGE_MAPPING_TTL, so the second chart sees quay.io unmapped although
  # Harbor proxies it; creating proxy-quay-io then would duplicate quay-proxy, which keeps the mapping.
  Scenario: A failed first mapping read creates no duplicate of an existing proxy cache
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type            | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And Harbor is unreachable
    And the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io IMAGE_MAPPING_TTL=600
    When I fetch the manifest of "charts.example.com/fixtures/cloud" version "0.1.0"
    And Harbor becomes reachable again
    And I fetch the manifest of "charts.jetstack.io/cert-manager" version "1.17.1"
    And I wait 2 seconds
    Then Harbor has exactly 0 projects named "proxy-quay-io"
    And Harbor has exactly 0 registry endpoints named "auto-quay-io"

  # The harness runs every proxy with ALLOW_PRIVATE_NETWORKS=true, because its upstreams are local. That
  # setting permits IP addresses and single-label hosts, so their refusal without it is covered by the
  # unit test TestProvisionerRefusesPrivateHosts; here they still need AUTO_PROVISION_HOSTS.
  Scenario: With ALLOW_PRIVATE_NETWORKS=true, IP addresses and single-label hosts still need AUTO_PROVISION_HOSTS
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=other.example.org
    When I fetch the manifest of "charts.example.com/fixtures/private" version "0.1.0"
    And I wait 2 seconds
    Then Harbor received no create requests for "169.254.169.254", "10.0.0.1" or "localhost"
    And within 10 seconds Harbor has a registry endpoint "auto-other-example-org" of type "docker-registry"
    And the annotation "unmapped" contains an entry from "169.254.169.254/latest/meta-data:1" with reason "no-mapping"
    And the log names "169.254.169.254"
    And the log names "10.0.0.1:2375"
    And the log names "localhost:5000"

  Scenario: Hosts that AUTO_PROVISION_HOSTS does not match get no proxy cache
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io,*.gcr.io
    When I fetch the manifest of "charts.example.com/fixtures/private" version "0.1.0"
    And I wait 2 seconds
    Then Harbor received no create requests
    And the log names "other.example.org"

  Scenario: AUTO_PROVISION_PROXY_CACHE=true without AUTO_PROVISION_HOSTS does not start
    When I start the proxy with REWRITE_IMAGES=true HARBOR_URL=https://harbor.example.com HARBOR_USERNAME=admin HARBOR_PASSWORD=Harbor12345 AUTO_PROVISION_PROXY_CACHE=true
    Then the proxy does not start
    And the log names "AUTO_PROVISION_HOSTS"

  Scenario: AUTO_PROVISION_PROXY_CACHE=true without HARBOR_URL does not start
    When I start the proxy with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy AUTO_PROVISION_PROXY_CACHE=true
    Then the proxy does not start
    And the log names "AUTO_PROVISION_PROXY_CACHE"

  Scenario: AUTO_PROVISION_PROXY_CACHE=true without credentials does not start
    When I start the proxy with REWRITE_IMAGES=true HARBOR_URL=https://harbor.example.com AUTO_PROVISION_PROXY_CACHE=true
    Then the proxy does not start
    And the log names "AUTO_PROVISION_PROXY_CACHE"

  @harbor @network
  Scenario: A real Harbor gets proxy-quay-io
    Given the proxy runs with Harbor administrator credentials and AUTO_PROVISION_PROXY_CACHE=true AUTO_PROVISION_HOSTS=quay.io
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 30 seconds Harbor has a project "proxy-quay-io" with a registry_id greater than 0 and metadata.public "false"
    And Harbor has a registry endpoint "auto-quay-io" of type "docker-registry" with the URL "https://quay.io"
