# An optional sandbox provider for the experimental runc shim

The [containerd patch](../demo/containerd-shim.patch) targets `574e99f71`.
It adds opt-in CRI runtime handler settings and an out-of-process
[provider contract](../spec/shim/provider.proto). Build the patched daemon
and sandboxed shim normally. Released binaries without the patch do
not implement this experiment.

## How the Sandbox and Provider APIs fit together

**The Sandbox API lets containerd delegate the sandbox lifecycle to a
runtime. The Provider API lets that runtime delegate resource preparation
and cleanup.** A shim can implement the Sandbox API without using a provider.
If it delegates networking, the shim still decides when the sandbox is ready.

| Contract | Caller → implementation | Responsibility |
| --- | --- | --- |
| Sandbox API | containerd → sandbox controller or shim | Create, start and stop the shared execution environment |
| ProviderRegistration | provider → containerd CRI registry | Advertise a name and capabilities while the stream is open |
| SandboxProvider | participating shim → provider | Prepare networking and release it by sandbox ID |

Registration is optional for a fixed endpoint. The two provider services
currently share a [protobuf package](../spec/shim/provider.proto).
Separate services allow different deployment schedules, but the PoC does
not define separate version policies for them.

### What can change independently?

A provider author can replace an IPAM backend or implement the existing
contract in another language without changing the shim or Sandbox API.
Registration changes can also stay outside the Sandbox API when the shim
still receives the same endpoint and lifecycle guarantees.

Three integration points need coordination.

- **Configuration.** CRI passes a typed `ProviderConfig` through
  `Sandbox.extensions`. The shim needs to understand that extension.
- **Ordering.** The shim calls `PrepareSandbox` during `CreateSandbox`
  and `ReleaseSandbox` during teardown. A resource that needs a new
  lifecycle stage may require changes to the runtime contract.
- **Results.** The provider response and `SandboxAttachments.network`
  share [SandboxNetwork](../spec/shim/types/network.proto). The shim
  returns it from `StartSandbox`. Changes to its meaning must remain
  compatible across the provider, shim and CRI.

Another runtime could implement its own client for the provider RPCs
without implementing containerd's Sandbox API. It would need to supply
equivalent sandbox identity, namespace access, ordering and cleanup.
The [Go client](#using-the-client-in-another-go-runtime) uses containerd
request types. The PoC does not demonstrate native CRI-O adoption of these RPCs.

## Why not write a custom shim?

The [Sandbox API](https://github.com/containerd/containerd/blob/main/docs/sandbox-api.md)
already lets runtime authors implement a sandbox independently of CRI.
A custom shim makes sense when the runtime needs its own execution model.
For a network vendor that only needs to configure a namespace before startup,
that approach also means maintaining and distributing a runtime integration.

This proposal applies the same separation to network provisioning. Each
participating shim implements the lifecycle calls once. Network authors can
then ship and upgrade a [provider](../spec/shim/provider.proto) independently.
For example, an operator can switch the configured provider for new sandboxes
without rebuilding the shim or changing CRI.

The shim calls `PrepareSandbox` during `CreateSandbox` and fails creation if
preparation fails. It calls `ReleaseSandbox` on teardown. The provider owns
network setup and cleanup. The shim retains control of readiness and lifecycle.
The PoC demonstrates this with patched sandboxed-runc. Other shims would
need to adopt the contract before their users could do the same.

## Why not NRI?

**NRI can gate workload startup.** In this containerd version, a subscribed
NRI plugin can inspect [Linux namespace information](https://github.com/containerd/containerd/blob/574e99f712852006044224f41cee6f2b3cbe425e/internal/cri/nri/nri_api_linux.go#L622-L646)
and return an error from RunPodSandbox before kubelet creates the first
container. For configuring an existing Pod namespace at that point, NRI
is a reasonable choice.

The distinction is **when the runtime needs the result**. The
[CRI call order](https://github.com/containerd/containerd/blob/574e99f712852006044224f41cee6f2b3cbe425e/internal/cri/server/sandbox_run.go#L344-L435)
includes the following steps with the proposed provider.

The diagram follows an ordinary Pod with delegated primary networking.

```mermaid
flowchart TD
    K[kubelet calls RunPodSandbox] --> C[CRI checks ownership and provider health before CNI]
    C --> D[Skip CNI and call CreateSandbox]
    D --> P[Shim calls PrepareSandbox]
    P --> S[StartSandbox returns network attachments]
    S --> A[CRI validates and saves Pod IPs and attachments]
    A --> N[NRI RunPodSandbox]
    N --> R[CRI returns success to kubelet]
    R --> W[kubelet can create the first container]
    style P fill:#dcfce7,color:#14532d,stroke:#16a34a
    style N fill:#ffedd5,color:#7c2d12,stroke:#ea580c
```

By the time NRI runs, the sandbox has started and CRI has stored its
attachments. The [NRI RunPodSandbox response](https://github.com/containerd/containerd/blob/574e99f712852006044224f41cee6f2b3cbe425e/vendor/github.com/containerd/nri/pkg/api/api.proto#L238-L243)
is empty. It cannot contribute a network result to the earlier StartSandbox
response. A runtime that needs an interface before starting a guest would
also need a preparation point before guest startup. The Linux lab does
not demonstrate VM device attachment.

### Which extension point fits?

| Requirement | Current NRI integration | Sandbox provider PoC |
| --- | --- | --- |
| Reject startup before the first workload | Yes | Yes |
| Adjust container CPU, memory or environment | Yes | Outside the provider contract |
| Select a primary owner before CNI runs | Too late in RunPodSandbox | CRI checks node policy and registration |
| Prepare resources inside CreateSandbox | No | Shim calls PrepareSandbox |
| Return Pod IPs through SandboxAttachments | Empty RunPodSandbox response | Typed SandboxNetwork result |
| Use multiple plugins | Multiple subscribers | One endpoint per sandbox, optionally a router |

**Cold plug example.** Suppose a Kata guest needs a device at boot. If
the VM has already booted when NRI runs, adding the device may require
hot plug. A participating shim could call the provider before boot and
include the device in the initial VM configuration. This would require
Kata integration and a device contract beyond the current IP result.
The shim must place the call before boot even if boot occurs inside
CreateSandbox.

**Could NRI be extended?** An earlier hook could help choose an owner
before CNI. Supporting guest cold plug would also require coordination
with the shim at the point of device creation. Returning Pod addresses
would require a typed result and a path back to CRI. Reusing NRI discovery
would leave these lifecycle and cleanup decisions open.

**Why a separate registration service?** NRI already supports plugin
registration and lifecycle callbacks. The proposed stream lets CRI select
one required provider by handler name and pass its endpoint to the shim.
The shim calls it directly and records the endpoint for cleanup during
shim delete. Registration alone would be a weak reason to add a new API.
Whether to reuse existing discovery infrastructure is a separate review
question from where preparation and release execute.

NRI can still handle container adjustments and policy on the same node.
Assign each interface to one owner to avoid duplicate setup or cleanup.

## Architecture

```mermaid
flowchart TD
    K[kubelet] -->|RunPodSandbox| C
    subgraph containerd
        C[CRI plugin] -->|Named provider| G[Provider registry]
        G -->|Healthy endpoint| C
        C -->|Resolved or explicit socket| A[Sandbox API]
    end
    subgraph Shim
        S[CreateSandbox] --> L[Provider gRPC client]
    end
    A -->|ProviderConfig extension| S
    L -->|PrepareSandbox and ReleaseSandbox| P[One external provider endpoint]
    P -.->|Optional Register stream| G
    P -->|Direct| D[Provider-managed networking]
    P -->|Router| R[sandbox-networking]
    R -->|NodeProvider gRPC| B[One or more backends]
    D --> N[Sandbox network namespace]
    B --> N
    N --> W[Container A]
    N --> X[Container B]
    style containerd fill:#eff6ff,stroke:#2563eb
    style Shim fill:#fff7ed,stroke:#ea580c
    style P fill:#dcfce7,color:#14532d,stroke:#16a34a
```

A networking project can implement SandboxProvider independently.
The router is one implementation. Its NodeProvider protocol, Kubernetes
resources and backend selection are external to containerd.

### Which networking path runs?

```mermaid
flowchart TD
    C[Private Pod network] --> I{Isolated?}
    I -->|Yes| X[Skip CNI and suppress Pod IPs]
    X --> Y[Use isolated provider if configured]
    I -->|No| H{Primary selection for shim handler?}
    H -->|Absent| E[Existing CNI path]
    H -->|Present| D{Registered, capable and healthy?}
    D -->|No| F[Reject sandbox]
    D -->|Yes| S[Skip CNI and prepare through shim]
    S --> A{Valid primary IP?}
    A -->|No| F
    A -->|Yes| B[Persist ownership and publish Pod IPs]
```

## Primary network ownership

Use a Linux handler with `sandboxer = "shim"` and a provider-aware shim.
Leave both isolated provider settings unset on this handler. Existing
handlers with a fixed socket or provider name remain isolated-only.
A stock installation needs the patched binaries and a compatible handler
before dynamic selection works. Adding or switching providers then needs
no daemon restart or per-provider TOML change.

1. Deploy a trusted provider on the node. It serves the standard health
   service and opens a Register stream with `primary_network = true`.
   This advertises support without granting ownership.
2. As root, select one provider by stable name for the exact CRI handler.
   Keep the policy directory outside provider mounts. For the demo handler
   on a fresh lab node, run the following inside the node.

```sh
dir=/etc/containerd/sandbox-primary.d
install -d -m 0755 "$dir"
printf '%s\n' sandboxnet > "$dir/.new"
chmod 0644 "$dir/.new"
mv "$dir/.new" "$dir/sandboxnet-primary"
```

3. CRI reads the file before CNI for each new ordinary private sandbox.
   Both directory and file must be root-owned and deny group and other
   writes. Replace the file atomically. Missing policy uses CNI. Invalid
   policy, an absent registration, a missing capability or failed health
   check blocks startup. Provider loss never triggers CNI fallback while
   the selection is present. Host networking bypasses dynamic selection.
4. CRI brings up loopback. The shim prepares the network and returns the
   result through StartSandbox. CRI requires a valid primary IP, validates
   additional Pod addresses and saves them in sandbox metadata. Secondary
   interface addresses are not automatically published. Teardown uses the
   saved ownership even after policy changes or daemon recovery.
5. Remove the selection to restore CNI for new Pods. Keep the old provider
   serving its socket until existing sandboxes drain. For a default handler,
   ensure the provider can start independently of that handler to avoid
   blocking its own startup. The sample uses a separate CNI-backed handler
   for the DaemonSet.

NetworkReady tracks the default handler only. With primary ownership it
checks the selected registration and health service. Otherwise it uses
the existing CNI check. A nondefault handler failure blocks its own Pods
without marking the entire node unready.

## Using the client in another Go runtime

The patch includes `github.com/containerd/containerd/v2/pkg/sandboxprovider`.
A Go runtime can import it without the runc shim or sandbox-networking.
Build with gRPC enabled. The client accepts the Sandbox API's
`CreateSandboxRequest` and forwards the ID, network namespace path and
annotations to the operator-configured Unix socket.

Record cleanup intent before calling the provider. During CreateSandbox,
save the result for StartSandbox.

```go
client := sandboxprovider.New(socket)
network, err := client.PrepareSandbox(ctx, request)
if err != nil {
    // The runtime's rollback path must attempt release on partial setup.
    return err
}
attachments.Network = network
```

During teardown or crash recovery, recreate the client from the recorded
endpoint and retry failed cleanup before retiring the record.

```go
err := sandboxprovider.New(socket).ReleaseSandbox(ctx, sandboxID)
```

Each call owns its connection and honors the earlier of the caller's
deadline and a ten-second timeout. The runtime controls ordering, durable
state and retry policy. Other languages can use the protobuf contract directly.

## What the shim doesn't need to know

- Network policy or how to invoke CNI
- Backend provider sockets and routing
- Kubernetes annotation semantics, CRDs and network profiles
- IPAM, VLANs, routes and interface configuration
- Workload type, including AI agents
- The sandbox-networking project itself

The operator selects a registered name with `sandbox_provider` or an
explicit path with `sandbox_provider_socket`. The [registration guide](../demo/kubernetes/NODE.md#provider-registration)
describes the Unix socket layout. The registration stream runs between
the external provider and containerd's CRI service. CRI checks the selected
provider's gRPC health before each new assignment. The shim still invokes
both lifecycle RPCs directly. See [primary ownership](#primary-network-ownership) for readiness.
No workload chooses that endpoint. See the
[deployment and recovery guide](../demo/kubernetes/NODE.md).

## Lifecycle and failure handling

```mermaid
sequenceDiagram
    participant K as kubelet
    participant C as containerd CRI
    participant S as Sandbox shim
    participant P as Provider
    opt Named provider
        P->>C: Register(name)
        C-->>P: Acknowledge and keep stream open
    end
    K->>C: RunPodSandbox
    C->>S: CreateSandbox with ProviderConfig
    S->>S: Save release information
    S->>P: PrepareSandbox(ID, netns, annotations)
    alt Preparation fails
        P-->>S: Error
        S->>P: Attempt ReleaseSandbox(ID)
        S-->>C: Creation failed
        C-->>K: Reject sandbox before any workload starts
    else Preparation succeeds
        P-->>S: SandboxNetwork
        S-->>C: Sandbox created
        C->>S: StartSandbox
        S-->>C: SandboxAttachments.network
        C->>C: Validate and persist attachments
        C-->>K: Sandbox ready
        loop Each init or workload container
            K->>C: CreateContainer
            K->>C: StartContainer
        end
        K->>C: StopPodSandbox
        C->>S: StopSandbox
        S->>S: Publish stopped state and wake waiters
        S->>P: ReleaseSandbox(ID)
        P-->>S: Success or retryable cleanup failure
    end
```

1. CRI requires a Linux shim handler and a private Pod network for delegation.
   The handler supplies the resolved socket through a typed sandbox extension.
   Disconnecting a registration prevents new selections without invalidating
   the endpoint saved by an existing shim.
2. CreateSandbox records the socket in the bundle before PrepareSandbox.
   The request carries the ID, network namespace path and annotations.
   The provider must return a [SandboxNetwork](../spec/shim/types/network.proto)
   in PrepareSandboxResponse. An empty message confirms preparation without
   reporting addresses. An omitted result triggers rollback.
3. StartSandbox returns the same typed result in SandboxAttachments.network.
   CRI checks its presence for opted-in handlers before publishing the Pod.
   An older shim that ignores the extension fails this check. The result
   travels with the existing attachments, without a verbose status RPC.
4. Lifecycle mutations serialize. Provider calls run outside the state
   mutex so status, ping and wait can observe published state. After init
   exits the shim marks the sandbox stopped and wakes waiters before
   attempting ReleaseSandbox. A failed release can be retried.
5. Shim delete can release by ID from the bundle without a live service.
   Bundle state alone cannot cover a reboot or a provider outage during
   deletion. The reference router keeps persistent leases and reconciles
   them against the node boot ID and namespace pins. Direct implementations
   need equivalent recovery. Release must tolerate partial setup and replay.

## Evidence and limits

The [Linux lab](../demo/lab/node.sh) runs containerd, CRI, runc and two gRPC
backends with HTTP fixtures for Kubernetes. It checks failed preparation,
rollback, stale identity, two containers sharing routes, stop during an
outage and forced shim death with the router online and offline. The
offline crash case stops the Pod through CRI and restarts the router.
A unit test simulates a boot ID change. The [kind lab](../demo/kind/) verified registration, startup failure and release with a live kubelet and DaemonSet. Power loss remains untested.

Isolated Pods retain empty Pod IP status. The static demo demonstrates
address reporting on node-local links. It does not implement cluster-wide
IPAM, routable Pod connectivity, host ports, bandwidth policy, live profile
changes or shim restore. A production provider must address these gaps
before replacing the cluster network.

The [native overlay](../demo/lab/build-probe.sh) remains a separate extension
experiment. It is unnecessary for the Kubernetes provider path.

AI-assisted draft for human review.
