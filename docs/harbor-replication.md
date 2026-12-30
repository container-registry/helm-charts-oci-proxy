# Replicate Helm charts into Harbor

You can use the Helm Chart OCI Proxy with the Harbor Container Registry.
Each chart repository needs to be added as its own registry endpoint.

Set the provider to _Docker Registry_ and the Endpoint URL to the proxy host followed by the
**complete path of the chart repository**, that is the URL under which its `index.yaml` lives, without `index.yaml`.
For `https://charts.jetstack.io/index.yaml` that is `https://chartproxy.container-registry.com/charts.jetstack.io`.
For `https://open-telemetry.github.io/opentelemetry-helm-charts/index.yaml` it is
`https://chartproxy.container-registry.com/open-telemetry.github.io/opentelemetry-helm-charts`, not just the host.

The path matters for wildcard filters. Harbor expands them through the registry catalog, and the proxy can only
enumerate a repository that is named in the endpoint URL. With a bare host, the catalog lists just the charts
already requested through that proxy instance, so a wildcard replicates nothing or a stray chart, while filters
that name each chart still work.

<p align="center"><img src="harbor_registry_endpoint.png" alt="Screenshot of adding Helm Chart OCI Proxy to Harbor" width=36%></p>

After adding the endpoint, create the replication rule with the proxy endpoint as the source registry.
The source resource filter uses the full repository name as the catalog lists it, `<repo host>/<repo path>/<chart>`:

| Goal | Name filter | Tag filter | Needs the path in the endpoint URL |
|------|-------------|------------|------------------------------------|
| Every chart in the repository | `open-telemetry.github.io/opentelemetry-helm-charts/**` | `**` | yes |
| A set of charts | `open-telemetry.github.io/opentelemetry-helm-charts/opentelemetry-{operator,collector}` | `**` | no |
| One chart, every version | `open-telemetry.github.io/opentelemetry-helm-charts/opentelemetry-operator` | `**` | no |
| One chart, one version | `open-telemetry.github.io/opentelemetry-helm-charts/opentelemetry-operator` | `0.63.0` | no |

Set the destination flattening to _Flatten All Levels_ if you want `<project>/<chart>` in Harbor instead of the
full path.

<p align="center"><img src="harbor_replication_rule.png" alt="Screenshot on how to create a replication rule for Helm Chart OCI Proxy to Harbor" width=36%></p>

A chart from a proxy with [image rewriting](image-proxying.md) is stored in its rewritten form. Clusters then install
it from Harbor and do not contact the proxy.
