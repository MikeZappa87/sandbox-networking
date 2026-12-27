# A sandbox lifecycle plugin for the experimental runc shim

**Maintainer question** — Should the sandboxed-runc shim let an optional,
linked plugin prepare resources before publishing a sandbox and release
them during teardown?

The [patch](containerd-shim.patch) applies to containerd
`574e99f712852006044224f41cee6f2b3cbe425e`. It changes two files with
142 additions and three deletions, including 85 test lines. The production
change is confined to the experimental shim service. The daemon, CRI,
public protobufs and configuration schema stay unchanged.

## Why the hook exists

A network-isolated Pod can have its namespace ready before the interfaces
requested by its application exist. A controller reacting to an already
running sandbox can race the first init container. A synchronous check in
CreateSandbox lets the runtime return failure to the caller before it
can start workloads.

## Proposed boundary

The service looks up an optional internal plugin named `sandbox-lifecycle`
using containerd's existing plugin registry. A normal build has no plugin.
An opt-in build can provide one implementation of this private Go interface.

```go
type sandboxLifecycle interface {
    PrepareSandbox(context.Context, *api.CreateSandboxRequest) (map[string]string, error)
    ReleaseSandbox(context.Context, string) error
}
```

The shim calls PrepareSandbox after setting up namespaces and files and
before publishing the instance. It copies returned acknowledgments into
verbose status. On error it attempts bounded cleanup even if the original
context was canceled. Stop and shutdown retry an unsuccessful release.
The plugin runs under the shim's lifecycle lock. It must bound its calls,
avoid reentering the shim and tolerate duplicate cleanup after partial
preparation. An unavailable plugin dependency can delay sandbox deletion.

## What containerd doesn't need to know

The proposed hook controls when preparation and release run. It adds no
dependencies or decisions about any of the following to the shim service.

- Networking and network policy
- CNI
- Provider sockets or endpoints
- Kubernetes annotations or custom resource definitions (CRDs)
- IPAM, VLANs, routing or interfaces
- Network profiles
- AI agents or other workload types
- The sandbox-networking project itself

## Architecture

```text
                 containerd
                      │
            sandboxed-runc shim
                      │
          Optional lifecycle hook
                      │
  ─────── containerd project boundary ───────
                      │
      Linked sandbox-networking plugin
                      │
             Provider router
                      │
             gRPC provider API
                      │
          ┌───────────┼───────────┐
          │           │           │
      Static veth   CNI adapter   Custom provider
         (PoC)      (possible)     (possible)
```

The project boundary shows who maintains the code. The linked plugin runs
inside the shim process. The router and providers run separately.
The sandbox-networking project chooses the provider protocol and can
change how it configures networks without changing the shim hook.

## Kubernetes adoption

Operators can try the shim on one node while keeping the default runtime
and CNI unchanged. The example uses a dedicated RuntimeClass. The generic
hook has no RuntimeClass requirement. The [deployment guide](kubernetes/NODE.md#what-changes-for-kubernetes)
explains the opt-in setup and why the current adapter needs more work
before it can serve as the node default.

## Example maintained outside containerd

The [adapter](lab/probe.go.txt) is compiled into a separate shim through
a Go build overlay. It owns the network-specific protocol, trusted helper
selection and timeouts. This is a linked plugin. Copying a binary onto a
node cannot register it dynamically in a stock shim.

* Native clients send a typed NetworkConfig in Sandbox.extensions and
  require a matching request ID in verbose status before StartSandbox.
* Kubernetes selects a dedicated RuntimeClass. The operator allowlists
  a profile annotation through the existing handler settings. The adapter
  uses CRI identity annotations and the namespace supplied by the runtime.
  The router verifies the live Pod and resolves a NetworkProfile through
  client-go. No private CRI metadata encoding is parsed. A rejected profile
  or failed provider causes RunPodSandbox to fail.

See the [operator guide](kubernetes/NODE.md) for configuration and the
[Linux lab](lab/node.sh) for the two-provider example. Neither the provider
names, helper binaries, socket addresses nor the networking types are
part of the containerd diff.

## Evidence and open questions

The Linux ARM64 lab used real containerd, CRI, runc and separate gRPC
providers with HTTP fixtures for Kubernetes reads. An offline router and
a stale UID blocked startup. When the second provider rejected the plan,
the first rolled back. Two containers verified both networks. Stopping
with the router offline reported failure. Restart and retry removed the
links, peers and lease records. The [native tests](conformance/README.md)
also exercised unsupported extensions, delayed links and route loss.

Still open are live kubelet and DaemonSet validation, admission and node
selection, abrupt shim loss, orphan reconciliation, guest readiness, and
the cost of serializing calls during outages. The hook runs after namespace
setup. VM device realization before boot may need an earlier boundary.

Reviewers should consider whether an internal plugin is the right scope,
whether cleanup should hold the service lock, and whether verbose status
is sufficient for native acknowledgments. The reference provider and
deployment files are outside the upstream line count.

AI-assisted prototype and draft. Human review is required before submission.
