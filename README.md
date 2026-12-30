# Sandbox networking

Prepare network interfaces before the first workload starts and release them
when the sandbox stops. This repository contains experimental provider
contracts, a Go SDK and a Linux reference implementation.

**Bring your own networking without building your own shim.** With a
[provider-aware shim](docs/CONTAINERD.md#why-not-write-a-custom-shim),
network authors can ship an independent gRPC service. The shim decides
when workloads may start. The PoC requires the patched sandboxed-runc shim.

| I want to… | Start here |
| --- | --- |
| Understand the use case | [Problem and adoption](docs/PROBLEM.md) |
| Evaluate cloud deployments | [Hyperscalers, AI agents and fleet readiness](docs/PROBLEM.md#hyperscalers-and-cloud-platforms) |
| Implement a provider | [Specification](spec/README.md) |
| Compare the APIs | [Lifecycle, registration and provider responsibilities](docs/CONTAINERD.md#how-the-sandbox-and-provider-apis-fit-together) |
| Review the containerd proposal | [Architecture](docs/CONTAINERD.md#architecture) and [why not NRI](docs/CONTAINERD.md#why-not-nri) |
| Run the two-provider demo | [Linux lab and Kubernetes setup](demo/kubernetes/NODE.md) |
| Explore SDK and CLI examples | [Demo guide](demo/README.md) |
| Verify runtime behavior | [Conformance tests](conformance/README.md) |

## Delegate primary networking without restarting containerd

On an existing provider-aware Linux shim handler, an administrator can
[select a registered provider](docs/CONTAINERD.md#primary-network-ownership)
without editing config.toml. Ordinary Pods on that handler skip CNI and
receive the provider's Pod IP. Registration alone never switches traffic.
Try the [kind ownership test](demo/kind/README.md#primary-network-test).

## How it fits together

```mermaid
flowchart TD
    K[kubelet] --> C[containerd CRI]
    C --> A[Sandbox API]
    A --> R[Patched sandboxed-runc shim]
    A -.-> O[Other participating shims]
    R --> P[SandboxProvider gRPC]
    O -.-> P
    P -->|Direct implementation| D[Network provider]
    P -->|Reference implementation| S[sandbox-networking router]
    S --> N[Primary network · eth0]
    S --> M[Secondary network · net1]
    style A fill:#dbeafe,color:#172554,stroke:#2563eb
    style P fill:#dcfce7,color:#14532d,stroke:#16a34a
```

Each sandbox uses one provider endpoint. Dashed paths show where another
runtime could opt in. See [provider discovery](docs/CONTAINERD.md#architecture)
and the [startup and teardown sequence](docs/CONTAINERD.md#lifecycle-and-failure-handling).

The experimental containerd shim calls a provider during sandbox creation.
That provider can implement networking directly or delegate to the
[reference router](demo/node). The router reads a NetworkProfile and
coordinates one or more backends. A failed preparation blocks workload
startup and triggers cleanup.

The [specification](spec/) includes the wire contracts and Kubernetes
schemas. The [demo](demo/) contains the router, sample deployment, lab
scripts and containerd patch. Direct providers can use the shim protocol
without deploying the router or its Kubernetes resources.

The [kind lab](demo/kind/) exercises a live kubelet and provider DaemonSet.
The Linux CRI lab uses Kubernetes API fixtures for failure testing.
See [Contributing](CONTRIBUTING.md)
for build, test and protocol generation commands.
