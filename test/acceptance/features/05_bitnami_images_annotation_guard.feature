Feature: 5. Bitnami charts and the images annotation guard
  Recent Bitnami charts call common.errors.insecureImages from NOTES.txt. It compares each rendered
  image with the chart's own images annotation in Chart.yaml. The proxy rewrites the images
  annotation with the same mapping as values.yaml, so rendered images and the annotation match again.

  Background:
    Given the chart repositories of the user guide are served

  Scenario: Overriding only image.registry against a proxy without rewriting makes the install fail
    Given the proxy runs without image rewriting
    When I render "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy with "--set image.registry=harbor.example.com/dockerhub-proxy"
    Then the rendering fails with "Original containers have been substituted"

  Scenario: The proxy rewrites the images annotation and values.yaml with the same mapping
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I pull "charts.example.com/bitnami/valkey" version "2.2.3" through the proxy
    Then the "images" annotation of the pulled chart's Chart.yaml contains:
      """
      - name: valkey
        image: harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0
      """
    And all 5 entries of the "images" annotation of the pulled chart start with "harbor.example.com/dockerhub-proxy/bitnami/"
    And every "registry: docker.io" line of the pulled chart's "values.yaml" reads "registry: harbor.example.com/dockerhub-proxy"
    When I render the pulled chart
    Then the rendered images are:
      """
      image: harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0
      """
    And the install dry run completes and its output contains "Original containers have been substituted" 0 times
    And the install dry run output contains no "WARNING"

  Scenario: The OCI manifest annotation images contains the rewritten references
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I fetch the manifest of "charts.example.com/bitnami/valkey" version "2.2.3"
    Then the manifest annotation "images" contains "harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0"
    And the manifest annotation "images" does not contain "docker.io/bitnami/"

  Scenario: artifacthub.io/images is rewritten the same way
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I fetch the manifest of "charts.example.com/fixtures/annotated" version "0.1.0"
    Then the manifest annotation "artifacthub.io/images" contains "harbor.example.com/dockerhub-proxy/bitnami/nginx:1.27.3-debian-12-r0"
    And the manifest annotation "artifacthub.io/images" does not contain "docker.io/bitnami/"

  Scenario: Images.lock names the same registries as the rest of the chart and keeps its digests
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy,quay.io=harbor.example.com/quay-proxy
    When I pull "charts.example.com/fixtures/annotated" version "0.1.0" through the proxy
    Then the pulled chart's "Images.lock" differs from the upstream file only on 1 lines, all matching "image: "
    And the pulled chart's "Images.lock" contains the line "image: harbor.example.com/dockerhub-proxy/bitnami/nginx:1.27.3-debian-12-r0"
    When I pull "charts.example.com/fixtures/umbrella" version "0.1.0" through the proxy
    Then the pulled chart's "charts/sub/Images.lock" contains the line "image: harbor.example.com/quay-proxy/org/sub:2"

  Scenario: Charts without an images annotation are not given one
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=harbor.example.com/quay-proxy
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the pulled chart's Chart.yaml has no "images" annotation
    And the manifest has no annotation "images"

  Scenario: Index versions listed only as oci:// URLs are answered with 404, as today
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=docker.io=harbor.example.com/dockerhub-proxy
    When I fetch the manifest of "charts.example.com/bitnami/valkey" version "2.3.0"
    Then the proxy answers 404
