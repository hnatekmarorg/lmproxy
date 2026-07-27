# LLM Proxy

A lightweight HTTP proxy for routing LLM requests that centralizes model configuration. Define `temperature`, `top_p`, `top_k`, `max_tokens` once in your server config—clients send clean, simple requests without any sampling parameters.

> **Shift the burden of sampling parameters from clients to the proxy server.**

## Table of Contents

- [Why This Exists](#why-this-exists)
- [What Makes It Different](#what-makes-it-different)
- [Features](#features)
- [Quick Start](#quick-start)
- [Basic Usage](#basic-usage)
- [Configuration](#configuration)
- [Docker Deployment](#docker-deployment)
- [Kubernetes / Helm Chart](#kubernetes--helm-chart)
- [Installation Wizard](#installation-wizard)
- [Systemd Deployment](#systemd-deployment)
- [Development](#development)
- [Architecture](#architecture)

## Why This Exists

**The problem:** Every client request needs to specify sampling parameters like `temperature`, `top_p`, `top_k`, `max_tokens`, etc. This creates:

- **Repetition** — Same parameters sent in every request
- **Drift** — Different clients using different defaults
- **Maintenance burden** — Changing a parameter means updating all clients
- **Leaky abstraction** — Clients need to know model-specific details

**The solution:** Define sampling parameters once in the proxy configuration. Clients send clean, simple requests. The proxy injects the right parameters based on which model they're using.

```yaml
# Server-side configuration (defined once)
endpoints:
  - host: https://your-llm-server.com
    models:
      - id: coding-model
        path: /coding
        body:
          model: my-model-name
          temperature: 0.1      # Focused, deterministic
          top_p: 0.95
          top_k: 40
          max_tokens: 8192
```

```bash
# Client request (no params needed)
curl -X POST http://proxy/coding/v1/chat/completions \
  -d '{"messages": [...]}'

# Proxy automatically adds:
# {"temperature": 0.1, "top_p": 0.95, "top_k": 40, "max_tokens": 8192, ...}
```

## What Makes It Different

| Feature | Typical Proxy | LLM Proxy |
|---------|--------------|-----------|
| **Sampling params** | Client must specify every time | Defined once in server config |
| **Default parameters** | None | Per-model defaults (temperature, top_p, etc.) |
| **Request merging** | Pass-through only | Auto-merges config + client request |
| **Model discovery** | Manual URL configuration | `/v1/models` endpoint (OpenAI-compatible) |
| **Configuration** | Hard-coded or env vars | YAML-based, human-readable |
| **SSE streaming** | Often broken or requires workarounds | First-class support, works out of the box |
| **Setup time** | Hours of coding | 5 minutes (build + config + run) |

**The key difference:** This isn't just a request forwarder. It's a **parameter management layer** that centralizes model configuration, so clients don't need to know about temperature, top_p, or any other sampling details.

## Features

- **Multi-endpoint support** — Route to multiple backend LLM servers
- **Model-specific configuration** — Per-model defaults (temperature, top_p, etc.)
- **Request body merging** — Auto-merge client requests with configured defaults
- **SSE streaming support** — Full Server-Sent Events streaming
- **Flexible path routing** — Map custom paths to different models
- **OpenAI-compatible model discovery** — `GET /v1/models` returns all configured models
- **Body-based routing** — Route requests by model ID (no path prefix needed)

## Quick Start

Get up and running in 5 minutes:

1. **Build the binary**

   ```bash
   go build -o lmproxy main.go
   ```

2. **Create a config file** (see [CONFIG.md](CONFIG.md) for full reference)

   ```yaml
   server:
     port: 9090

   endpoints:
     - host: https://your-llm-server.com
       models:
         - id: my-model
           path: /my-model
           body:
             model: my-model-name
             temperature: 0.7
   ```

3. **Run the proxy**

   ```bash
   ./lmproxy config.yaml
   ```

That's it. Your proxy is now listening on `http://localhost:9090`.

## Basic Usage

Send requests to your configured model paths:

```bash
curl -X POST http://localhost:9090/my-model/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

### Model Discovery

List all available models:

```bash
curl http://localhost:9090/v1/models
```

### Body-Based Routing

For pathless models, send requests directly to `/v1/chat/completions` with the model ID in the body:

```bash
curl -X POST http://localhost:9090/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "model": "my-model",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

This is compatible with the OpenAI API format, so you can use any OpenAI SDK directly.

## Configuration

See [CONFIG.md](CONFIG.md) for the complete configuration reference.

### Minimal Example

```yaml
server:
  port: 9090

endpoints:
  - host: https://your-llm-server.com
    models:
      - id: my-model
        path: /my-model
        body:
          model: my-model-name
```

## Docker Deployment

### Build the image

```bash
docker build -t lmproxy .
```

### Run the container

```bash
docker run -p 9090:9090 -v $(pwd)/config.yaml:/etc/lmproxy/config.yaml lmproxy /etc/lmproxy/config.yaml
```

The Dockerfile uses a multi-stage build:
1. **Builder stage** — Uses `golang:trixie` to compile the Go binary
2. **Runtime stage** — Uses `debian:12-slim` with only ca-certificates installed

The entrypoint is `lmproxy`, passing the config file as the first argument.

## Kubernetes / Helm Chart

A Helm chart is provided in `charts/lm-proxy/`.

### Install

```bash
helm install lm-proxy ./charts/lm-proxy -f charts/lm-proxy/values.yaml
```

### Key Values

| Value | Description | Default |
|-------|-------------|---------|
| `replicaCount` | Number of replicas | `1` |
| `image.repository` | Container image repository | `hnatekmarorg/lmproxy` |
| `image.tag` | Container image tag | `latest` |
| `image.pullPolicy` | Image pull policy | `IfNotPresent` |
| `ingress.enabled` | Enable ingress | `true` |
| `ingress.className` | Ingress class | `nginx` |
| `ingress.host` | Ingress hostname | `lm-proxy.example.com` |
| `ingress.tls.enabled` | Enable TLS | `true` |
| `config.server.port` | Proxy listen port | `9090` |
| `config.logging.level` | Log level | `info` |
| `config.logging.format` | Log format | `text` |
| `config.endpoints` | Backend endpoints (array) | `[]` |

See `charts/lm-proxy/values.yaml` for the full values reference.

## Installation Wizard

An interactive installer wizard is included in `cmd/install/`.

### Build

```bash
go build -o installer cmd/install/main.go
```

### Run

```bash
./installer
```

The wizard guides you through:
- **Server Configuration** — Listen port, log level, log format
- **Endpoint Configuration** — Backend LLM URLs and model definitions
- **Systemd Service** — Optional systemd service file generation

After the wizard completes, follow the post-installation steps shown in the output to build the proxy binary and deploy the generated files.

See [cmd/install/README.md](cmd/install/README.md) for full documentation.

## Systemd Deployment

For production deployments, the project includes a systemd service unit file (`lmproxy.service`) and deployment script (`deploy.sh`).

See [SYSTEMD_SETUP.md](SYSTEMD_SETUP.md) for the complete setup guide, including security hardening, troubleshooting, and auto-restart configuration.

## Development

### Build

```bash
go build -o lmproxy main.go
```

### Run Tests

```bash
go test -v ./...
```

### Run Locally

```bash
./lmproxy config.yaml
```

## Architecture

The request flow in LLM Proxy:

1. **Client Request** → Incoming HTTP request arrives at the proxy
2. **Path/Body Router** → Routes to the correct model by URL path prefix or body `model` field
3. **Config Lookup** → Looks up the model's configuration (defaults, extra body, chat template kwargs)
4. **Body Merging** → Merges client request body with configured defaults (client values take precedence)
5. **Backend** → Forwards the merged request to the upstream LLM server
6. **Response Streaming** → Streams the response back to the client (full SSE support)