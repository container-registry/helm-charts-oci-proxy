Feature: 10. Deploying with the Helm chart
  Plain settings go in app.env_vars, which the chart renders as literal values; the credentials go in
  extraEnv, which the chart renders verbatim and therefore allows valueFrom.

  Background:
    Given the chart repositories of the user guide are served

  Scenario: The rendered Deployment carries the settings and the robot secret references
    When I render the proxy's own Helm chart with these values:
      """
      replicaCount: 1
      deploymentStrategy:
        type: Recreate

      app:
        env_vars:
          REWRITE_IMAGES: true
          HARBOR_URL: https://harbor.example.com
          IMAGE_MAPPING_TTL: 300
          # Optional static entries; they win over Harbor for the same host.
          IMAGE_MIRRORS: ""
          PREWARM_IMAGES: false

      extraEnv:
        - name: HARBOR_USERNAME
          valueFrom:
            secretKeyRef: {name: chartproxy-harbor, key: username}
        - name: HARBOR_PASSWORD
          valueFrom:
            secretKeyRef: {name: chartproxy-harbor, key: password}

      ingress:
        enabled: true
        hosts:
          - host: chartproxy.example.com
            paths: [{path: /, pathType: Prefix}]
        tls:
          - secretName: chartproxy-tls
            hosts: [chartproxy.example.com]
      """
    Then the Deployment has 1 replica and the "Recreate" strategy
    And the Deployment env contains "REWRITE_IMAGES" with the value "true"
    And the Deployment env contains "HARBOR_URL" with the value "https://harbor.example.com"
    And the Deployment env contains "HARBOR_USERNAME" from the secret "chartproxy-harbor" key "username" and no literal value
    And the Deployment env contains "HARBOR_PASSWORD" from the secret "chartproxy-harbor" key "password" and no literal value

  Scenario: The rendered environment with REWRITE_IMAGES true and no mapping source does not start
    When I render the proxy's own Helm chart with these values:
      """
      app:
        env_vars:
          REWRITE_IMAGES: true
      """
    And I start the proxy with the literal environment of the rendered Deployment
    Then the proxy does not start
    And the log names "REWRITE_IMAGES"

  Scenario: The rendered environment with Harbor discovery serves the chapter 2 lines
    Given Harbor has these proxy cache projects:
      | project    | endpoint | type | url             |
      | quay-proxy | quay     | docker-registry | https://quay.io |
    And a Harbor system robot "robot$chartproxy-images" with the permissions project:list and registry:list
    When I render the proxy's own Helm chart with these values:
      """
      app:
        env_vars:
          REWRITE_IMAGES: true
          HARBOR_URL: https://harbor.example.com
          IMAGE_MAPPING_TTL: 300
          IMAGE_MIRRORS: ""
          PREWARM_IMAGES: false
      """
    And I start the proxy with the literal environment of the rendered Deployment and the robot's credentials
    And I render "charts.jetstack.io/cert-manager" version "1.17.1" through the proxy
    Then the rendered images are:
      """
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-cainjector:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.17.1"
      - --acme-http01-solver-image=harbor.example.com/quay-proxy/jetstack/cert-manager-acmesolver:v1.17.1
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-webhook:v1.17.1"
      image: "harbor.example.com/quay-proxy/jetstack/cert-manager-startupapicheck:v1.17.1"
      """
