# Sandbox networking contracts (experimental)

## Scope and responsibilities

A sandbox may have a pinned network namespace before runtime creation. The caller selects a manager,
a runtime attacher and a provisioning implementation independently. The
[Go contracts](../contracts.go) are the extension points. The [wire service](../api/network.proto)
combines provisioning and attachment for callers. It is an experimental API,
with one trusted socket per sandbox. No runtime must implement this protocol
to participate in the host namespace profile.

| Component | Owns | Reference implementation |
| --- | --- | --- |
| SandboxManager | Discover, list, observe identity and readiness, signal possible changes | containerd store and shim, CRI v1, Linux namespace directory |
| NetworkProvider | Plan or allocate an endpoint and release it | Fixed IPv4 assignments in isolated service namespaces |
| RuntimeAttacher | Consume and remove the endpoint, enumerate observations, advertise capabilities | Linux veth, optionally connected to a bridge |
| Controller | Desired state, retries, lifecycle checks and retirement | sandbox-networkd using bbolt |

## Lifecycle and identity

A manager is scoped to one trusted endpoint and namespace. Get requires the
full sandbox ID. An incarnation is scoped to the manager, address, namespace,
ID and owner token. The native adapter uses creation time and controller. CRI
uses pod UID and sandbox creation time. Standalone uses the device and inode
of a dedicated network namespace pin. A changed owner suspends mutation.
Events only prompt another observation. Watch may return when streaming is
unavailable. Periodic observation is mandatory. A successful lookup with
Ready=false is not evidence of deletion.

CRI status and inventory must agree on absence. A namespace mismatch,
truncated ID, incomplete metadata, unavailable runtime, or conflicting
observation is an error. On Linux only use a trusted directory of namespace
pins. A missing directory is an error. Deleting a pin is the standalone
owner's signal to retire that sandbox, even if a process still holds it.
A provider must never infer ownership from the interface name alone.

## Initial attachment

`initial_attachment` is independent of live attachment. A launcher calls
`Prepare` with the complete required set and blocks all workload creation
until success. Keep the namespace pinned and exclude concurrent writers
through launch. A successful response records a point-in-time check.

Preparation is additive. Retries verify existing endpoints and leave
unrelated networks alone. Linux checks veth ownership, link state, address
prefix and direct route with the expected source. A VM launcher must also
verify guest readiness before releasing workloads.

On failure the service attempts reverse cleanup of new endpoints under
a separate bounded context and reports cleanup failures. Existing endpoints
remain intact. A lost response or deadline can leave the result unknown.
Keep launch blocked and retry the same plan against the same sandbox
instance or inspect and reconcile before teardown.

## Attachment semantics

The current identity is one network name per sandbox incarnation. Duplicate
attach and detach must converge. Providers must make repeated provisioning
safe. Reject unsupported capability requests before mutating runtime state.
Advertise supported endpoint kinds. A Linux bridge and a direct veth are
different attachment plans. A live service namespace must keep the same plan.

On attach, provision, consume, then observe. On ambiguous failure, retain
ownership and reconcile before releasing. On detach, remove, confirm absence,
then release. The static allocator holds no external leases. A future allocator
with durable leases must persist its release queue and reconcile interrupted
operations independently. The current controller only tracks a desired network
set. It cannot recover a lease that is invisible to runtime enumeration.

Ready is local to the selected attacher. For a Linux namespace this means an
owned interface with an IPv4 address and administrative link up. Never treat
the host observation as confirmation of a guest NIC, guest route or successful
application request. Test those separately. Runtime-specific consumers may
report stronger readiness only with supporting evidence.

## Errors and conformance

* InvalidArgument indicates an unknown network.
* NotFound indicates a sandbox ID mismatch on a bound provider.
* FailedPrecondition covers stale owners, incompatible topology or unconfirmed removal.
* AlreadyExists indicates a foreign interface occupying a requested name.
* Unimplemented denotes an unsupported operation or endpoint kind.
* Transport failures and lost replies require re-observation. They do not authorize cleanup.

The [Linux suite](../conformance/linux.sh) checks the dynamic-attach,
dynamic-detach and multiple-network capabilities, then exercises discovery,
identity, idempotency, independent reachability, desired-state repair and
cleanup. Exit 77 means the requested profile is unsupported. A failed claim
or failed probe is a test failure. The guest experiments report observations
separately. They do not count as passing the Linux profile.

## Relationship to existing projects

* [CRI](https://kubernetes.io/docs/concepts/containers/cri/) supplies pod
  lifecycle information. The CRI adapter does not require containerd's store.
  Standard status does not give this client a portable netns handle. The
  CRI-O fixture resolves the infra PID from verbose runtime information.
* [CNI](https://www.cni.dev/docs/spec/) already defines network configuration
  operations, including ADD, DEL and CHECK. The lab leaves primary networking
  to CRI-O and CNI. A CNI adapter could retain the network configuration and
  result across retries. A plugin doing the whole attachment must not be
  followed by a second attacher that creates a duplicate link.
* [NRI](https://github.com/containerd/nri) supplies lifecycle callbacks and
  resource adaptation in supporting runtimes. A future NRI integration could
  trigger reconciliation. The current controller runs without it.
* [Multus Dynamic Networks Controller](https://github.com/k8snetworkplumbingwg/multus-dynamic-networks-controller)
  connects changes to Kubernetes network selections to network operations.
  Do not run two reconcilers against the same attachments. This project
  experiments with execution environments outside Kubernetes as well.
* [KubeVirt](https://kubevirt.io/user-guide/network/hotplug/interfaces/) models
  desired VM devices separately from pod network availability. Treat its API
  as a possible adapter boundary. KubeVirt conformance has not been tested.

## Questions for runtime maintainers

Can an adapter obtain an incarnation-bound namespace handle without relying on
a host PID? Can the runtime report per-device completion and removed state?
Can an observer distinguish an unsupported operation from a failed request?
Start with a common behavioral suite before standardizing a transport.
