# Runtime validation

All results below are local ARM64 lab observations. Use a disposable Linux
machine with root privileges. The scripts start private runtimes and create
temporary namespace pins, links, sockets and local HTTP servers. Run from
bin after the [build instructions](../demo/README.md#containerd-integration).

| Path | Outcome | Evidence |
| --- | --- | --- |
| containerd native shim plus sandboxed runc | PASS | Two tasks, one runtime sandbox, HTTP and cleanup |
| CRI v1 plus CRI-O 1.38.0 and crun 1.21 | PASS | Real pod and worker, primary eth0 IPv4 preserved |
| Standalone Linux network namespace | PASS | HTTP from the namespace, cleanup on pin deletion |
| runsc release-20261226.0, systrap and netstack | Guest experiment only | Late host interface absent in guest, bridge switch worked |
| Kata Go 4.5.0 | Earlier guest experiment only | Startup rescan accepted first NIC, second NIC absent. See [Kata notes](../docs/KATA.md) |

## Cold plug

Both Linux launchers passed the shared [startup profile](cold.sh).
Use the prerequisites below plus nsenter and BusyBox sh, ip and grep.
From the repository root run

```sh
(cd bin && sudo bash ../demo/lab/demo.sh cold)
(cd bin && sudo env CRIO_BIN=/absolute/path/to/bin bash ../demo/lab/crio.sh cold)
```

The profile checks timeout rollback, preservation of a foreign interface,
delayed availability with zero workload containers, route loss on retry
and first-process address and route selection. CRI-O pod infrastructure
already exists during the wait.

## Shared Linux profile

Use iproute2, a static BusyBox with HTTP server, wget and timeout, Bash and
the Go toolchain. For native containerd use the matching source checkout and
runc as described in the root README.

```sh
cd bin
sudo bash ../demo/lab/demo.sh conformance
sudo bash ../demo/lab/standalone.sh
```

For CRI-O use an idle, dedicated test VM with crun at /usr/bin/crun,
conmon, podman, crictl, jq, nsenter and CNI ptp, loopback and host-local
plugins under /opt/cni/bin. Reserve 10.203.241.0/30 for the primary network.
The lab uses a local VFS image store and imports BusyBox as both the worker
and the pause image. Pass an absolute directory containing crio and pinns.
A separate containerd checkout is unnecessary for this profile.

```sh
mkdir -p bin
go build -o bin/sandboxctl ./cmd/sandboxctl
go build -tags nocontainerd -o bin/cri-networkd ./cmd/sandbox-networkd
cd bin
sudo env CRIO_BIN=/absolute/path/to/bin bash ../demo/lab/crio.sh
```

The test compares the primary address before and after changing secondary
networks. It checks an expected failed build request against a successful
data request. The CRI-O build logged "close of closed channel" during
shutdown with exit status zero. A baseline without the provider or controller
reproduced it. This build reported an unknown git commit. Do not infer
behavior for every CRI-O release from this test.

## gVisor boundary

Install a verified [runsc release](https://gvisor.dev/docs/user_guide/install/)
and run from bin with an absolute executable path.

```sh
sudo env RUNSC=/absolute/path/to/runsc bash ../demo/lab/gvisor.sh
```

The script uses a dedicated runtime root and an OCI bundle with a pre-existing
namespace. The initial build address was visible to BusyBox inside runsc.
Adding data later produced a host veth, while the workload had no data
address and the HTTP request returned network unreachable. Disconnecting
and reconnecting the peer from its bridge blocked and restored build HTTP.
After host veth deletion the workload retained its build address while HTTP
failed. This is consistent with [netstack](https://gvisor.dev/docs/architecture_guide/networking/)
maintaining its own network state. These observations do not generalize
to host networking, other runsc platforms or every gVisor version.

## Required extension experiment

Run the [cold plug](#cold-plug) prerequisites and build the normal lab
binaries first. From the project root, with Python 3 available, run

```sh
bash demo/lab/build-probe.sh ../containerd
(cd bin && sudo bash ../demo/lab/demo.sh extension)
```

Start with the [generic shim lifecycle patch](../demo/containerd-shim.patch).
A Go overlay adds one adapter source file to a separate shim executable.
The adapter registers an internal plugin. The build copies the example
[operator configuration](../demo/kubernetes/shim.json) alongside it. Keep this
file with the executable when moving the lab.

The launcher stores a [typed NetworkConfig](../spec/network.proto) under
`sandboxnet.v1.NetworkConfig` in `Sandbox.extensions`. The [SDK](../extension.go)
packs the plan as protobuf Any. Each attempt has a fresh request ID. Every
network listed is required. The namespace and sandbox ID come from the
runtime. A plan cannot select an executable, socket or namespace path.

The [external adapter](../demo/lab/probe.go.txt) invokes the configured
`sandboxctl apply-extension` during CreateSandbox. This lab uses a local
static provider and Linux attacher. Prepare verifies owned links, addresses
and routes before the helper returns the request ID. Keep the binaries
together in a trusted directory. The launcher compares the ID in verbose
SandboxStatus before StartSandbox. Only a matching ID permits startup.

| Linux ARM64 test with a clean containerd daemon | Result |
| --- | --- |
| Stock shim ignores the extension | Empty acknowledgment blocked startup |
| Supporting shim receives an unsupported network | Explicit rejection blocked startup |
| Target has only loopback before CreateSandbox | Shim provisioned build and data and both first processes verified addresses and routes |

The caller owns cleanup of the sandbox and lab namespaces. The helper has
no durable lease store. If the caller loses a response, inspect owned
resources before retry or teardown. Verbose status is an experimental
convention. The request ID correlates replies and does not authenticate
the runtime. Other launchers can still ignore it. This test does not cover
VM device creation, guest readiness or kubelet-driven Pods.
