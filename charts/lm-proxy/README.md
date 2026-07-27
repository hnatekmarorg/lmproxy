# lm-proxy Helm Chart

Kubernetes Helm chart for deploying LLM Proxy.

## Overview

This chart deploys the [LLM Proxy](https://github.com/hnatekmarorg/lmproxy) — a lightweight HTTP proxy for routing LLM requests that centralizes model configuration.

## Installing the Chart

### Add the chart (local path)

```bash
helm install lm-proxy ./charts/lm-proxy -f charts/lm-proxy/values.yaml
```

### With custom values

```bash
helm install lm-proxy ./charts/lm-proxy --set replicaCount=3 --set ingress.host=my-proxy.example.com
```

### Uninstall

```bash
helm uninstall lm-proxy
```

## Configuration

The following table lists the configurable parameters of the lm-proxy chart and their default values.

| Parameter | Description | Default |
|-----------|-------------|---------|
| `replicaCount` | Number of pod replicas | `1` |
| `image.repository` | Container image repository | `hnatekmarorg/lmproxy` |
| `image.tag` | Container image tag | `latest` |
| `image.pullPolicy` | Image pull policy | `IfNotPresent` |
| `ingress.enabled` | Enable Kubernetes Ingress | `true` |
| `ingress.className` | Ingress class name | `nginx` |
| `ingress.host` | Ingress hostname | `lm-proxy.example.com` |
| `ingress.tls.enabled` | Enable TLS | `true` |
| `ingress.tls.secretName` | TLS secret name | `lm-proxy-tls` |
| `config.server.port` | Proxy listen port | `9090` |
| `config.logging.level` | Log level (`debug`, `info`, `warn`, `error`) | `info` |
| `config.logging.format` | Log format (`text`, `json`) | `text` |
| `config.endpoints` | Backend LLM endpoints (array) | `[]` |

### Configuring Endpoints

To configure backend LLM endpoints, edit `values.yaml` or use `--set`:

```yaml
config:
  endpoints:
    - host: "https://llm-server.example.com"
      models:
        - id: "coding-model"
          path: "/coding"
          body:
            model: "my-model-name"
            temperature: 0.7
```

## Architecture

The chart creates:
- A **Deployment** with the specified number of replicas
- A **Service** exposing the proxy on the configured port
- An **Ingress** (if enabled) for external access
- A **ConfigMap** containing the proxy configuration