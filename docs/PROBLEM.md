# Getting sandbox networking ready before workloads start and changing it later

A sandbox can be ready for containers while a network the application
requires is still missing. An init container that binds a secondary address
can fail before an asynchronous controller adds it. A host interface can
also exist without being visible inside a guest. Who confirms that the
workload can use each required network, and who cleans up after failure?

**The proposal** gives the component that controls startup a synchronous
way to delegate networking and refuse launch on failure. A provider owns
allocation, setup, verification and release. A cooperating runtime or
launcher controls ordering. Platforms can adopt the tests independently
of the Go SDK.

## What the containerd proposal adds

The [review patch](CONTAINERD.md) adds an optional runtime handler socket,
a containerd-owned gRPC contract and synchronous preparation in the
experimental sandboxed-runc shim. Providers run out of process. The
existing kubelet CRI protocol is unchanged.

* **Kubernetes** selects a [dedicated RuntimeClass](../demo/kubernetes/NODE.md)
  for a network-isolated Pod. The operator passes an allowlisted profile
  annotation through the existing handler. The shim sends the Pod
  identity and profile to a node router. The router checks the live Pod UID,
  isolation, RuntimeClass and profile, then waits for each selected provider
  to verify its links before RunPodSandbox succeeds.
  Failure blocks startup. Stop requests release, which can be retried after
  a provider outage. The annotation alone has no effect on the default handler.
* **Native clients** supply a typed NetworkConfig. The reference launcher
  checks the shim's acknowledgment before StartSandbox. Other clients must
  enforce that convention themselves.

The Linux CRI lab used real containerd, runc and an external gRPC provider.
Kubernetes API responses were fixtures. The [kind lab](../demo/kind/) verified cold setup and release with a live kubelet and provider DaemonSet. Real node reboot and guest device readiness remain untested.

## Two separate guarantees

**Startup networking.** A platform may require a particular interface, address
and route before the first workload process runs. Imagine an init container
that binds a listener to a secondary IP. Adding the IP a second later cannot
undo a failed bind. The requirement applies to init containers and sidecars
as well as the main application. Sandbox infrastructure may start earlier.

The proposed sequence is to declare the required endpoints, prepare them
before the runtime consumes its network configuration, confirm runtime
readiness, then allow workload start. A VM may need its devices specified
before boot. A Linux namespace can be prepared before any task joins it.
If a required attachment fails, keep workloads stopped and release partial
allocations or retry safely. Readiness checks must be possible without
starting the application. A guest agent can report device and route state.
Application traffic is a separate end-to-end check.

**Live networking.** Once a workload is running, a platform may additionally
need to change its connections. Switching a bridge port changes reachability.
Hotplug adds or removes a device in a running environment. A runtime can
support startup configuration without supporting either live operation.

**What we verified.** The [Linux startup tests](../conformance/README.md)
delayed the second network and observed no workload containers during the
wait. The first workload processes checked both addresses and routes. A
timeout blocked launch and removed the newly created veth pair. A conflicting
interface survived unchanged.

In the earlier caller-controlled tests, the containerd launcher waits before sandbox creation. The CRI-O launcher
waits after pod infrastructure creates the namespace and before creating
any workload. Both callers control launch. An asynchronous controller
observing ready sandboxes cannot enforce this ordering. Guest device
readiness remains a separate question for Kata and gVisor.

## A concrete example

Imagine a CI job running in a sandbox, an execution environment that can
outlive the individual commands or containers inside it. The job needs a
package mirror to build an application, then a private database to test it.
The two services live on different networks. The job needs to keep its
running processes and workspace as it moves between stages.

| Stage | Requested connections | What the platform should verify from inside the job |
| --- | --- | --- |
| Build | Package network | The job can fetch dependencies. |
| Transition | Neither secondary network | The mirror is unreachable before database access begins. |
| Test | Database network | The database responds and the mirror remains unreachable. |
| Finish | None | The platform has released the resources it allocated, even if another tool deleted the sandbox. |

This is an illustrative workflow. The lab used two isolated HTTP services
to test the same connectivity changes. An AI coding agent or a long-running
edge workload could have similar needs.

**Removing one connection does not prove isolation.** A primary network,
proxy or other route may still reach the same destination. If the requirement
is simply to restrict access over an existing connection, a firewall, proxy
or network policy may already solve it. This project is useful when the
connection itself must change, such as joining a separate network with its
own address and routes.

## Where the difficulty shows up

A network change involves three different questions.

1. **Which workload owns the connection?** A sandbox manager identifies
   the running instance. If the manager becomes unavailable, the platform
   must avoid treating an outage as deletion. If an ID is reused, an old
   cleanup job must leave the replacement alone.
2. **Who supplies the connection?** A network provider allocates resources
   such as an address or a virtual link. It needs to handle retries without
   allocating duplicates and release resources once removal is confirmed.
3. **Can the workload use it?** An ordinary Linux container can share the
   host-managed network namespace. A VM has its own kernel. A userspace
   network stack can also maintain its own view. Each may need a different
   operation to make the connection usable.

The project separates those responsibilities so a platform can reuse the
same lifecycle logic while changing the runtime or network provider.

## Why existing tools may be enough

[CNI](https://www.cni.dev/docs/spec/) already defines operations to add,
check and remove network configuration. Kubernetes teams can also use
[Multus Dynamic Networks Controller](https://github.com/k8snetworkplumbingwg/multus-dynamic-networks-controller)
to respond to changes in network selection. A platform that already manages
these transitions reliably has little reason to deploy another controller.
Two controllers managing the same attachment can undo each other’s work.

The case for this project is strongest when a platform supports multiple
runtime environments or operates outside Kubernetes. A shared contract lets
the platform ask which changes are supported, retry an interrupted operation
and run the same workload-level checks on each implementation. A runtime
team can adopt those tests without adopting the daemon.

## What we measured

| Local ARM64 experiment | Result | Implication |
| --- | --- | --- |
| Dedicated containerd CRI handler | An offline provider and a stale UID blocked creation. Two containers verified networks from separate providers. A second-provider rejection rolled back the first. Cleanup survived a shim crash with the router online and offline. | An opt-in shim can enforce startup ordering and coordinate normal teardown. |
| Native containerd, CRI-O through CRI v1, and standalone Linux namespaces | All three passed the same tests for two independent networks, HTTP access, repair and cleanup. CRI-O kept its primary IPv4 address. | The Linux implementation can run externally alongside existing primary networking. |
| Kata and gVisor | Adding a second host interface left the running workload without the new address. Removing the first host interface stopped traffic while its address remained visible inside. | A host link alone cannot establish guest readiness or device removal. |
| Existing bridge connection on Kata and gVisor | Disconnecting and reconnecting the host bridge port stopped and restored HTTP access. | Some workloads only need switching on an existing interface. They can avoid guest device changes. |

Kata also accepted a first interface during a short startup window. That
experiment did not demonstrate arbitrary device changes later in the session.
See the [test matrix](../conformance/README.md) and [Kata evidence](KATA.md).

## What adoption would change

| Adopter | Potential benefit | Work and responsibility |
| --- | --- | --- |
| Platform or CI team | Keep a job running across network transitions and reuse recovery logic across runtimes. | Choose the desired connections, verify application access, operate a privileged provider and assign one owner per attachment. |
| containerd or CRI-O maintainer | Use the same tests to evaluate lifecycle behavior and identify gaps. | Review how clients identify a sandbox and obtain its network namespace safely. The tested Linux path requires no new runtime API. |
| Kata or gVisor maintainer | Make support for live changes explicit so callers can avoid unsupported operations. | Decide how to report guest-visible readiness and removal, and whether to expose additional runtime operations. |
| Network provider author | Reuse one set of lifecycle expectations across several sandbox managers. | Implement repeatable allocation and release, including recovery when a response is lost. |

These are expected benefits. The experiments have not measured cost savings,
fleet-scale reliability or performance. The current reference implementation
uses fixed addresses, one controller per sandbox and trusted namespace
selection. The CRI-O lab obtains a process ID from runtime-specific verbose
status. Portable namespace discovery and durable cleanup of external address
leases remain open problems.

## Adoption decision

**Start with the tests.** Pick one workload that currently needs a restart
or custom runtime-specific code to change networks. Compare the existing
solution and this prototype on the same workload. Record restarts, time to
verified connectivity, failed transitions and resources left after deletion.
Repeat with the provider offline, then with a reused sandbox ID.

If the current system already meets those requirements, keep it. If the gap
is guest device handling, take the failing test to the runtime maintainers
before proposing a new containerd or CRI-O API. If the gap is duplicated
Linux lifecycle code, pilot the external library with one team.

[Implementation contracts](../spec/README.md) · [Lifecycle design](DESIGN.md) · [Run the prototype](../demo/README.md)
