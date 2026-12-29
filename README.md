# Sandbox networking

Prepare network interfaces before the first workload starts and release them
when the sandbox stops. This repository contains experimental provider
contracts, a Go SDK and a Linux reference implementation.

| I want to… | Start here |
| --- | --- |
| Understand the use case | [Problem and adoption](docs/PROBLEM.md) |
| Implement a provider | [Specification](spec/README.md) |
| Review the containerd proposal | [Architecture and why not NRI](docs/CONTAINERD.md) |
| Run the two-provider demo | [Linux lab and Kubernetes setup](demo/kubernetes/NODE.md) |
| Explore SDK and CLI examples | [Demo guide](demo/README.md) |
| Verify runtime behavior | [Conformance tests](conformance/README.md) |

## How it fits together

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
