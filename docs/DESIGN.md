# Sandbox network ownership and lifecycle

## Proposed ownership and failure semantics

| Owner | Responsibility |
| --- | --- |
| Orchestrator | Persist desired state, bind a sandbox incarnation and attachment ID, serialize operations with stop, reconcile after restart |
| Provider | Allocate and release endpoint, IPs and policy, return a typed endpoint descriptor and lease |
| Runtime | Advertise supported endpoint kinds and hotplug operations, consume or eject a device when required, report observed state |

For each attachment, persist intent before allocation. Pass the lease and
generation through retries. Reusing an ID with different parameters should
conflict. On timeout, query observed state before retrying. On detach, confirm
runtime removal before releasing provider resources. If the runtime is gone,
confirm device teardown or retain the lease for reconciliation. Block new
attaches during shutdown. Support multiple independent IDs per sandbox.
A transport disconnect alone must never imply detachment. Define guest readiness
separately from device presence. These are design requirements beyond this demo.

## Existing contracts and alternatives

- [Scope](https://github.com/containerd/containerd/blob/8a19275ea/SCOPE.md) puts interface management above containerd. The
  [sandbox config](https://github.com/containerd/containerd/blob/8a19275ea/api/types/sandbox.proto) carries netns_path as input.
  SandboxAttachments describes runtime outputs for child containers. Treating
  that output as a mutable request would reverse ownership.
- [UpdateSandbox](https://github.com/containerd/containerd/blob/8a19275ea/docs/sandbox-api.md#optional-sandbox-updates) can convey
  desired state via field paths. First try a versioned extension with a capable
  shim. Require explicit capability discovery and an observed generation.
  Without these, a successful metadata update cannot establish device readiness.
  Compare with a dedicated optional shim operation if per-device results or
  asynchronous completion cannot be represented cleanly. Unsupported controllers
  must preserve existing behavior and explicitly reject unsupported requests.
- [CNI](https://www.cni.dev/docs/spec/) already models multiple attachments and
  repeatable DEL. A CNI adapter can map attachment IDs to stable interface names
  and preserve the original configuration for cleanup. No CNI dependency is
  needed in the contract.
- [HCSShim ncproxy](https://pkg.go.dev/github.com/Microsoft/hcsshim/pkg/ncproxy/ncproxygrpc/v1)
  provides gRPC precedent for separating endpoint and NIC operations.
  [Kata agent](https://github.com/kata-containers/kata-containers/blob/main/src/libs/protocols/protos/agent.proto)
  exposes guest interface updates and listing. Those methods alone do not
  demonstrate hypervisor hotplug. Validate host device addition, guest readiness,
  removal during shutdown and recovery after a lost reply on a VM backend.

## Findings from the native client

The remote controller proxy drops WithRuntimePath. Naming the runtime
io.containerd.sandboxed-runc.v2 lets the daemon resolve the experimental shim
from PATH. The shim in this checkout consumes SandboxConfig directly. No CRI
request or pause image is needed.

Start returns the network namespace in SandboxAttachments. The public store
[rejects client updates](https://github.com/containerd/containerd/blob/8a19275ea/plugins/services/sandbox/store_service.go) to
attachments. The demo validates the returned path at start and subsequently
reads the caller-owned Config.NetnsPath. Task membership and joining a namespace
are distinct operations. The client supplies both the sandbox ID and the OCI
network namespace path.

This experiment found no need to change the sandbox protocol for Linux.
It does not establish whether VM hotplug can be implemented externally.
Test that next, including a lost response after guest device creation and a
concurrent sandbox shutdown. The early direct lab reconstructed observed Linux state after a provider
restart. Later experiments added managed reconciliation and restart tests.
See [the shim proposal](CONTAINERD.md) for the separate CRI lifecycle.

## Integration decision from the lifecycle lab

Keep Linux networking external. A remote controller Update is unnecessary
for either backend. The upstream client routing fix landed in `59e335b86` and is
included in the base used by the [shim patch](../demo/containerd-shim.patch). At 8a19275ea the proxy omitted ControllerUpdateRequest.sandboxer,
so the daemon rejected the request before dispatch. With the client field
populated, the same unmodified daemon forwarded a typed extension probe to
sandboxed runc, which returned Unimplemented. This confirms dispatch only.
The shim has no handler that interprets attachment requests. Update returns
no observed attachment state. Do not infer device readiness from RPC success.

The second experiment stops both tasks, then calls controller Stop, Shutdown
and store Delete while the provider owns two veth pairs. Both survive because
the lab mount and the provider's open handle pin the namespace. Two independent
runs show different cleanup mechanisms.

* A confirmed store NotFound followed by reconciliation to the empty set
  removed both pairs while the namespace was still pinned.
* Removing the mount alone left both links visible to the provider. Closing
  its last handle destroyed the namespace and Linux removed both peer links.
  Service bridges remained until the lab removed the service namespaces.

This is a one-shot experiment, not an automatic cleanup service. The random
sandbox ID is never reused and the lab owns all pins. A real owner should
stop new operations, reconcile before deletion, close handles, release mounts
and record completion. After out-of-band deletion, reconcile against durable
ownership records scoped to daemon, namespace and immutable sandbox incarnation.
Never infer deletion from an unavailable daemon. Store absence alone does not
prove a runtime has stopped. Guard against ID reuse and do not expect namespace
teardown to release external IPAM allocations. A provider restart must retain
the backend choice because a service bridge keeps its address after detach.

Revisit a runtime API only when an endpoint requires runtime action, such as
hotplugging a provisioned TAP into a VM. First test a capable shim using the
existing Update extension channel. Require capability negotiation, idempotent
request identity and an observable completion result before choosing a new RPC.

## Lifecycle controller implementation

The managed lab now automates the earlier one-shot experiment. The provider
owns an exclusive network set for one namespace. sandbox-networkd records
daemon socket, containerd namespace, ID, controller, creation time, provider
socket and desired networks before applying any mutation. bbolt serializes
access to that file. Subscribe wakes the loop on sandbox events. A periodic
timer handles missed events and reconnects independently of the stream.

On each pass the controller reads metadata and asks the runtime for status.
Only SANDBOX_READY and a matching creation timestamp and controller allow
normal reconciliation. A changed identity suspends writes. Provider RPCs
also carry the creation timestamp in metadata so a replacement provider
can reject stale calls. This is a correlation check, not authorization.
The operator must bind the right namespace and provider to that identity.

Cleanup requires repeated NotFound from both the store and controller across
the grace period, including a second store read after status. Transport errors
reset the absence timer. The controller retries unsuccessful release and
records retirement only after successful reconciliation to the empty set.
There is no transactional lock across daemons. Keep the daemon endpoint,
database and provider socket under exclusive control. A replacement daemon
with an empty store at the same path cannot be distinguished from deletion.
The managed lab tests reconnection to the same daemon state. A production
deployment still needs durable daemon identity and provider-owned lease GC.
