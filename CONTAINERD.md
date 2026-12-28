# An optional sandbox provider for the experimental runc shim

The [containerd patch](containerd-shim.patch) targets `574e99f71`.
It adds an opt-in CRI runtime handler setting and an out-of-process
[provider contract](api/shim/provider.proto). Build the patched daemon
and sandboxed shim normally. Released binaries without the patch do
not implement this experiment.

## Architecture

```text
kubelet → containerd CRI → sandboxed-runc shim
                                  │
                    SandboxProvider over Unix gRPC
                                  │
                       one configured endpoint
                       /                    \
             direct provider          sandbox-networking
                                             │
                                      NodeProvider gRPC
                                      /              \
                                primary eth0     secondary net1
```

A networking project can implement SandboxProvider independently.
The router is one implementation. Its NodeProvider protocol, Kubernetes
resources and backend selection are external to containerd.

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

The operator selects one socket with `sandbox_provider_socket` on a
dedicated handler. No workload chooses that endpoint. See the
[deployment and recovery guide](kubernetes/NODE.md).

## Lifecycle and failure handling

1. CRI requires a Linux shim handler and an isolated private Pod network.
   The handler supplies the socket through a typed sandbox extension.
2. CreateSandbox records the socket in the bundle before PrepareSandbox.
   The request carries the ID, network namespace path and annotations.
   The provider must return a [SandboxNetwork](api/shim/types/network.proto)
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

The [Linux lab](lab/node.sh) runs containerd, CRI, runc and two gRPC
backends with HTTP fixtures for Kubernetes. It checks failed preparation,
rollback, stale identity, two containers sharing routes, stop during an
outage and forced shim death with the router online and offline. The
offline crash case stops the Pod through CRI and restarts the router.
A unit test simulates a boot ID change. Live kubelet, DaemonSet and
power-loss testing remain open.

Isolated Pods retain empty Pod IP status. A future primary-network mode
needs explicit ownership negotiation before CNI setup. The shared attachments message also
allows RestoreSandbox to return a network result. This does not implement
restore in the experimental shim. A future primary-network implementation
would need to populate the CRI Pod addresses and refresh serialized metadata
before persistence. Secondary interface addresses should not automatically
become Pod IPs. This patch leaves primary ownership and live profile changes open.

The [native overlay](lab/build-probe.sh) remains a separate extension
experiment. It is unnecessary for the Kubernetes provider path.

AI-assisted draft for human review.
