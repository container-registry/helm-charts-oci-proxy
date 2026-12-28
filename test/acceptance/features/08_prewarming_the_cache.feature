Feature: 8. Pre-warming the cache
  With PREWARM_IMAGES=true, after a chart is rewritten and served, the proxy requests the manifest of
  every rewritten image through its target. Pre-warming runs in the background and never delays or
  fails a chart pull.

  Background:
    Given the chart repositories of the user guide are served
    And Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    And Harbor can serve these images:
      | repository                                         | tag     | platforms |
      | quay-proxy/jetstack/cert-manager-controller        | v1.17.1 | 2         |
      | quay-proxy/jetstack/cert-manager-webhook           | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-cainjector        | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-acmesolver        | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-startupapicheck   | v1.17.1 | 1         |

  Scenario: The images of cert-manager end up in the proxy cache project
    Given the proxy runs with Harbor discovery and PREWARM_IMAGES=true
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds the Harbor project "quay-proxy" lists the repositories:
      """
      quay-proxy/jetstack/cert-manager-acmesolver
      quay-proxy/jetstack/cert-manager-cainjector
      quay-proxy/jetstack/cert-manager-controller
      quay-proxy/jetstack/cert-manager-startupapicheck
      quay-proxy/jetstack/cert-manager-webhook
      """
    And within 10 seconds the repository "jetstack/cert-manager-controller" of the Harbor project "quay-proxy" has an artifact tagged "v1.17.1"

  Scenario: The helm pull returns as fast as without pre-warming
    Given Harbor's registry answers every request after 3000 ms
    And the proxy runs with Harbor discovery and PREWARM_IMAGES=true
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the pull returned within 2000 ms
    And within 15 seconds Harbor's registry received GET requests for:
      """
      /v2/quay-proxy/jetstack/cert-manager-controller/manifests/v1.17.1
      """

  Scenario: Every rewritten image is requested by tag, each platform manifest too, with the Harbor credentials
    Given the proxy runs with Harbor discovery and PREWARM_IMAGES=true
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds Harbor's registry received GET requests for:
      """
      /v2/quay-proxy/jetstack/cert-manager-controller/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-webhook/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-cainjector/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-acmesolver/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-startupapicheck/manifests/v1.17.1
      """
    And within 10 seconds Harbor's registry received a GET for every platform manifest of "quay-proxy/jetstack/cert-manager-controller:v1.17.1"
    And every manifest request to Harbor's registry was authorized with a token issued to "robot$chartproxy-images"
    And Harbor's registry received no blob requests

  Scenario: PREWARM_BLOBS=true also requests the layers and config blobs
    Given the proxy runs with Harbor discovery and PREWARM_IMAGES=true PREWARM_BLOBS=true
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds Harbor's registry received GET requests for the blobs of "quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
    And within 10 seconds Harbor's registry received GET requests for the blobs of "quay-proxy/jetstack/cert-manager-controller:v1.17.1"

  Scenario: With PREWARM_IMAGES=false (default) the same pull leaves the project without repositories
    Given the proxy runs with Harbor discovery
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the annotation "rewritten" is present
    And after 3 seconds the Harbor project "quay-proxy" lists no repositories

  Scenario: prewarm_requests increases by at least 5, prewarm_failures stays unchanged
    Given the proxy runs with Harbor discovery and PREWARM_IMAGES=true
    When I note the counter "prewarm_failures"
    And I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds the counter "prewarm_requests" is at least 5
    And after 2 seconds the counter "prewarm_failures" is unchanged

  Scenario: Requests to a static mirror are anonymous GETs of manifests and, with PREWARM_BLOBS=true, blobs
    Given the static mirror "mirror.example.com" can serve these images:
      | repository                                         | tag     | platforms |
      | quay-proxy/jetstack/cert-manager-controller        | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-webhook           | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-cainjector        | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-acmesolver        | v1.17.1 | 1         |
      | quay-proxy/jetstack/cert-manager-startupapicheck   | v1.17.1 | 1         |
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=mirror.example.com/quay-proxy PREWARM_IMAGES=true PREWARM_BLOBS=true
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 10 seconds the static mirror received GET requests for:
      """
      /v2/quay-proxy/jetstack/cert-manager-controller/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-webhook/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-cainjector/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-acmesolver/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-startupapicheck/manifests/v1.17.1
      """
    And within 10 seconds the static mirror received GET requests for the blobs of "quay-proxy/jetstack/cert-manager-controller:v1.17.1"
    And no request to the static mirror carried an Authorization header

  Scenario: A reference that has only a digest is warmed by digest
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=mirror.example.com/ghcr-proxy PREWARM_IMAGES=true
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    # The fixture's digest is that of empty content, which no image has, so the request is answered 404.
    Then within 10 seconds the static mirror received GET requests, answered or not, for:
      """
      /v2/ghcr-proxy/x/digest/manifests/sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
      """

  # The edge fixture's ghcr.io/x/both:1.2@<digest> carries a tag and a digest; its digest is that of empty
  # content, so the requests are answered 404 and only their paths are checked.
  Scenario: A reference with a tag and a digest is warmed by digest (PREWARM_REFERENCE=digest, default)
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=mirror.example.com/ghcr-proxy PREWARM_IMAGES=true
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then within 10 seconds the static mirror received GET requests, answered or not, for:
      """
      /v2/ghcr-proxy/x/both/manifests/sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
      """
    And after 2 seconds the static mirror received exactly 0 GET requests for "/v2/ghcr-proxy/x/both/manifests/1.2"

  Scenario: PREWARM_REFERENCE=tag warms a reference with a tag and a digest by tag
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=mirror.example.com/ghcr-proxy PREWARM_IMAGES=true PREWARM_REFERENCE=tag
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then within 10 seconds the static mirror received GET requests, answered or not, for:
      """
      /v2/ghcr-proxy/x/both/manifests/1.2
      """
    And after 2 seconds the static mirror received exactly 0 GET requests for "/v2/ghcr-proxy/x/both/manifests/sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

  Scenario: PREWARM_REFERENCE=both warms a reference with a tag and a digest by tag and by digest
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=mirror.example.com/ghcr-proxy PREWARM_IMAGES=true PREWARM_REFERENCE=both
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then within 10 seconds the static mirror received GET requests, answered or not, for:
      """
      /v2/ghcr-proxy/x/both/manifests/1.2
      /v2/ghcr-proxy/x/both/manifests/sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
      """

  Scenario: PREWARM_REFERENCE leaves references with only a tag or only a digest unchanged
    Given the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=ghcr.io=mirror.example.com/ghcr-proxy PREWARM_IMAGES=true PREWARM_REFERENCE=tag
    When I pull "charts.example.com/fixtures/edge" version "0.1.0" through the proxy
    Then within 10 seconds the static mirror received GET requests, answered or not, for:
      """
      /v2/ghcr-proxy/x/y/manifests/1
      /v2/ghcr-proxy/x/digest/manifests/sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
      """

  Scenario: A private mirror that is not Harbor gets its own credentials
    Given the static mirror "mirror.example.com" can serve these images:
      | repository                              | tag    | platforms |
      | k8s-proxy/metrics-server/metrics-server | 0.9.0  | 1         |
    And the static mirror accepts only the user "puller" with the password "mirror-secret"
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=registry.k8s.io=mirror.example.com/k8s-proxy PREWARM_IMAGES=true PREWARM_BLOBS=true PREWARM_REGISTRY=mirror.example.com PREWARM_USERNAME=puller PREWARM_PASSWORD=mirror-secret
    When I pull "charts.example.com/fixtures/assumed-tag" version "0.1.0" through the proxy
    Then within 10 seconds the static mirror received GET requests for the blobs of "k8s-proxy/metrics-server/metrics-server:0.9.0"
    And the log contains no "mirror-secret"

  Scenario Outline: A mirror that limits requests with Retry-After: <seconds>
    Given the static mirror "mirror.example.com" can serve these images:
      | repository                              | tag    | platforms |
      | k8s-proxy/metrics-server/metrics-server | 0.9.0  | 1         |
    And the static mirror answers the next 1 request with 429 and "Retry-After: <seconds>"
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=registry.k8s.io=mirror.example.com/k8s-proxy PREWARM_IMAGES=true
    When I pull "charts.example.com/fixtures/assumed-tag" version "0.1.0" through the proxy
    Then after 5 seconds the static mirror received exactly <requests> GET requests for "/v2/k8s-proxy/metrics-server/metrics-server/manifests/0.9.0"

    Examples:
      | seconds | requests |
      | 2       | 2        |
      | 3600    | 1        |

  Scenario: PREWARM_PLATFORMS limits the platform manifests that are requested
    Given the static mirror "mirror.example.com" can serve these images:
      | repository                              | tag    | platforms |
      | k8s-proxy/metrics-server/metrics-server | 0.9.0  | 4         |
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=registry.k8s.io=mirror.example.com/k8s-proxy PREWARM_IMAGES=true PREWARM_PLATFORMS=linux/amd64,linux/arm64
    When I pull "charts.example.com/fixtures/assumed-tag" version "0.1.0" through the proxy
    Then after 3 seconds the static mirror received a GET for exactly 2 platform manifests of "k8s-proxy/metrics-server/metrics-server:0.9.0"

  Scenario Outline: Images of disabled components, with PREWARM_SKIP_DISABLED=<skip>
    Given the static mirror "mirror.example.com" can serve these images:
      | repository               | tag | platforms |
      | quay-proxy/org/app       | 1   | 1         |
      | quay-proxy/org/exporter  | 2   | 1         |
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=quay.io=mirror.example.com/quay-proxy PREWARM_IMAGES=true PREWARM_SKIP_DISABLED=<skip>
    When I pull "charts.example.com/fixtures/disabled" version "0.1.0" through the proxy
    Then the pulled chart's "values.yaml" contains the line "image: mirror.example.com/quay-proxy/org/exporter:2"
    And within 10 seconds the static mirror received GET requests for:
      """
      /v2/quay-proxy/org/app/manifests/1
      """
    And after 2 seconds the static mirror received exactly <requests> GET requests for "/v2/quay-proxy/org/exporter/manifests/2"

    Examples:
      | skip  | requests |
      | false | 1        |
      | true  | 0        |

  Scenario: A tag assumed from appVersion is requested with the other "v" form when it does not exist
    Given the static mirror "mirror.example.com" can serve these images:
      | repository                              | tag    | platforms |
      | k8s-proxy/metrics-server/metrics-server | v0.9.0 | 1         |
    And the proxy runs with REWRITE_IMAGES=true IMAGE_MIRRORS=registry.k8s.io=mirror.example.com/k8s-proxy PREWARM_IMAGES=true
    When I note the counter "prewarm_failures"
    And I pull "charts.example.com/fixtures/assumed-tag" version "0.1.0" through the proxy
    Then within 10 seconds the static mirror received GET requests, answered or not, for:
      """
      /v2/k8s-proxy/metrics-server/metrics-server/manifests/0.9.0
      """
    And within 10 seconds the static mirror received GET requests for:
      """
      /v2/k8s-proxy/metrics-server/metrics-server/manifests/v0.9.0
      """
    And after 2 seconds the counter "prewarm_failures" is unchanged

  Scenario: Repeated references are requested once
    Given the proxy runs with Harbor discovery and PREWARM_IMAGES=true
    When I pull "charts.example.com/fixtures/dupes" version "0.1.0" through the proxy
    Then within 10 seconds Harbor's registry received GET requests for:
      """
      /v2/quay-proxy/jetstack/cert-manager-controller/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-webhook/manifests/v1.17.1
      """
    And after 2 seconds Harbor's registry received exactly 1 GET request for "/v2/quay-proxy/jetstack/cert-manager-controller/manifests/v1.17.1"

  Scenario: At most PREWARM_CONCURRENCY requests run at once
    Given Harbor's registry answers every request after 500 ms
    And the proxy runs with Harbor discovery and PREWARM_IMAGES=true PREWARM_CONCURRENCY=2
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 15 seconds Harbor's registry received GET requests for:
      """
      /v2/quay-proxy/jetstack/cert-manager-controller/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-webhook/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-cainjector/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-acmesolver/manifests/v1.17.1
      /v2/quay-proxy/jetstack/cert-manager-startupapicheck/manifests/v1.17.1
      """
    And at most 2 requests to Harbor's registry ran at the same time

  @harbor @network
  Scenario: A real Harbor stores the pre-warmed cert-manager images
    Given the proxy runs with Harbor discovery and PREWARM_IMAGES=true PREWARM_BLOBS=true
    When I pull "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then within 300 seconds the Harbor project "quay-proxy" lists the repositories:
      """
      quay-proxy/jetstack/cert-manager-acmesolver
      quay-proxy/jetstack/cert-manager-cainjector
      quay-proxy/jetstack/cert-manager-controller
      quay-proxy/jetstack/cert-manager-startupapicheck
      quay-proxy/jetstack/cert-manager-webhook
      """
