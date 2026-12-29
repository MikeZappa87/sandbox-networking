# Reference implementation and demos

Run commands from the repository root unless a section specifies another directory.

**[Start here — the problem, who benefits and when to adopt](../docs/PROBLEM.md)**

An experimental Go SDK, networking service and lifecycle controller for
running sandboxes. The same Linux conformance suite passes on native
containerd, CRI-O through CRI v1, and standalone network namespaces. The
SDK and reference provider do not import either runtime. The full daemon
includes both adapters. A CRI-only build excludes containerd packages.

* [Contracts and comparison with CNI, CRI, NRI and Multus](../spec/README.md)
* [Shared suite, tested versions, CRI-O and gVisor instructions](../conformance/README.md)
* [Kata investigation](../docs/KATA.md)
* [Lifecycle design and failure handling](../docs/DESIGN.md)

## Review the containerd POC

**You can try this on one node and leave the default runtime and CNI in place.**
The Kubernetes PoC uses a dedicated RuntimeClass for participating Pods.
It requires no Kubernetes or kubelet source changes. See [what operators
and workload authors change](kubernetes/NODE.md#what-changes-for-kubernetes).

The sample handler selects `sandbox_provider = "sandboxnet"`. The router
registers itself with containerd and reconnects after daemon restarts.
The operator still chooses the provider name once per handler. Pods never
supply a socket path.

See [Why not NRI?](../docs/CONTAINERD.md#why-not-nri) for the difference between
gating workload startup and preparing the sandbox before StartSandbox.

Start with the [maintainer proposal](../docs/CONTAINERD.md) and the
[containerd provider patch](containerd-shim.patch). The [RuntimeClass guide](kubernetes/NODE.md)
covers the local CRI test, node provider contract and proposed DaemonSet.
The CRI test uses client-go against a local HTTP fixture with two independent gRPC providers. The [kind lab](kind/) runs a live kubelet with one provider serving two networks.

## Build a Kubernetes network provider

There are two independent integration points.

- **Direct provider** — implement containerd's [SandboxProvider](../spec/shim/provider.proto)
  and [register by name](kubernetes/NODE.md#provider-registration) using
  a persistent stream and standard gRPC health checks. Alternatively, set
  `sandbox_provider_socket` to a fixed endpoint. You receive the sandbox ID, namespace path and annotations.
  Return a [SandboxNetwork](../spec/shim/types/network.proto) on success, even
  when it contains no addresses. The shim includes it in the existing
  StartSandbox attachments. Release uses the sandbox ID. You own durable allocation and recovery.
  This path requires no sandbox-networking deployment or CRDs.
- **Router backend** — use the supplied router for Kubernetes lookups,
  multiple providers, rollback and orphan recovery. The router serves
  SandboxProvider to the shim and calls NodeProvider on each backend.

With the [patched shim and router](kubernetes/NODE.md) deployed, your plugin
implements two gRPC methods from [spec/network.proto](../spec/network.proto).
Use any language with gRPC support. You can implement networking directly
or call an existing CNI plugin. The router handles Kubernetes API lookups.

```protobuf
service NodeProvider {
  rpc PrepareSandbox(NodeRequest) returns (Empty);
  rpc ReleaseSandbox(NodeRequest) returns (Empty);
}
```

1. **PrepareSandbox** receives the sandbox ID, host network namespace path,
   Pod identity, profile and your provider's resolved attachments. For each
   attachment, validate the provider-specific `config_json`, configure the
   requested interface and honor its routing role. Verify the entire set
   before returning success. An error blocks sandbox startup before kubelet
   creates the first init or application container.
2. **ReleaseSandbox** removes resources owned by your provider for that
   sandbox. Persist ownership across restarts. Both methods must tolerate
   retries, including cleanup after partial setup.

### Connect your provider to a Pod

Run the provider on the node with access to the target network namespace
and the privileges its networking operations require. Serve gRPC on an
operator-owned Unix socket. Add its name and socket to the router's
`providers` map. This example shows the relevant configuration fragment.

```json
{
  "providers": {
    "my-network": "/run/my-network/provider.sock"
  }
}
```

Mount the socket directory into the router if it runs in a container.
Then follow the [sample manifests](kubernetes/NODE.md#kubernetes-deployment-for-testing).

- Set [Network](kubernetes/node-networks.yaml) `spec.provider` to
  `my-network` and supply the configuration your plugin understands.
- Reference the Network by name in a [NetworkProfile](kubernetes/node-profile.yaml)
  in the same namespace. Allowlist the profile and grant the router read
  access to the profile and Networks.
- On the [Pod](kubernetes/node-pod.yaml), set `runtimeClassName: sandboxnet`,
  `podNetwork: Isolated` and the `networking.sandbox.io/profile` annotation.
  Kubernetes does not assign a Pod IP in this mode.

See the [Linux provider implementation](node/provider_linux.go)
and the [two-provider CRI lab](lab/node.sh) for setup and rollback examples.

### Can one Pod use multiple network providers?

**Yes, for isolated Pods.** The shim calls one router socket. The
router groups attachments by the provider named in each Network and sends
each provider only its own attachments. All containers in the Pod share
the resulting interfaces.

The [two-provider CRI lab](lab/node.sh) uses two independent gRPC services
with the static veth backend and a simulated Kubernetes API.

| Network | Provider | Interface | Role |
| --- | --- | --- | --- |
| workload-uplink | one | eth0 | Primary, supplies the default route |
| storage-private | two | net1 | Secondary, connected route only |

To reproduce this split with the [sample Networks](kubernetes/node-networks.yaml),
register two distinct provider sockets, change each Network's `spec.provider`
from `lab` to the corresponding provider above, and authorize each Network
on its backend. The [NetworkProfile](kubernetes/node-profile.yaml) stays the same.

If a provider fails during preparation, the router attempts cleanup in
reverse order, including the failing provider. Sandbox creation fails
before the first workload starts.

**Can I keep Cilium or Flannel on eth0 and add net1 to the same Pod?**
The current router requires `podNetwork: Isolated`. Using Cilium or Flannel
as a provider in that mode would require an adapter. Keeping the ordinary
Kubernetes CNI path for eth0 and adding secondary interfaces to a standard
Pod is a separate, unimplemented deployment model. Other Pods on the node
can continue using their existing CNI.

## Preferred native sandbox path

Use [Sandbox.extensions](../conformance/README.md#required-extension-experiment)
to deliver a typed plan to a supporting shim. No daemon patch, containerd
configuration section, NRI or CRI proxy is needed for this native client.
The launcher must require a matching acknowledgment before starting.
The Kubernetes experiments below use separate integration paths.

```go
plan, err := sandboxnet.PackNetworkConfig(&api.NetworkConfig{
    RequestId: rand.Text(),
    RequiredNetworks: []string{"build", "data"},
})
if err != nil {
    return err
}
if sb.Extensions == nil {
    sb.Extensions = make(map[string]typeurl.Any)
}
sb.Extensions[sandboxnet.NetworkExtension] = plan
```

Here `rand` is crypto/rand. See the [launcher](lab/main_linux.go) for
creation, acknowledgment and cleanup.

## Choosing a manager

| -manager | -address | -namespace | -id |
| --- | --- | --- | --- |
| containerd | containerd socket | containerd namespace | native sandbox ID |
| cri | CRI runtime socket | pod namespace | complete pod sandbox ID |
| standalone | dedicated Linux namespace pin directory | local scope label | pin filename |

Use list to discover IDs and identity to obtain the owner token. The provider
requires a separately selected namespace. CRI-O's verbose PID is a lab-specific
lookup. Never auto-select a host namespace. Use the socket with a trusted
provider bound to the same sandbox. Manage only the networks assigned to it.

## Cold plug before workload startup

Have the launcher pin the target network namespace and keep exclusive
control of launch through setup. Wait for every required network before
creating any init container, sidecar or application container.

```go
if _, err := c.Prepare(ctx, "build", "data"); err != nil {
    return err
}
return startWorkload(ctx)
```

With a provider bound to that namespace, the equivalent shell gate is

```sh
sandboxctl -id "$id" -socket "$socket" -timeout 10s prepare build data || exit 1
```

For local execution use `-target "$netns"` in place of the socket option.
Run the provider where it can reach the configured peer namespaces.
Use `attach` for later live changes. The asynchronous controller cannot
block kubelet or other launchers. See the [startup tests](../conformance/README.md).

## Client

The caller owns desired state. Bind a client to one sandbox and one trusted
provider socket. Reconcile validates names against provider capabilities,
removes unwanted networks first, then attaches missing or unready networks.
An empty desired set removes all managed connections. Serialize writers per
sandbox. A failed call can leave a partial transition. Retry with the same
desired set to observe what succeeded, including after a lost response.

```go
import sandboxnet "github.com/MikeZappa87/sandbox-networking"

func switchToData(ctx context.Context, socket, id string) error {
    c, err := sandboxnet.NewClient(socket, id)
    if err != nil {
        return err
    }
    defer c.Close()
    return c.Reconcile(ctx, "data")
}
```

Supply a deadline on the context. Reconcile runs once. It does not persist
intent or watch for changes. Use Attach, Inspect, List and Detach for
individual operations. See the [experimental gRPC contract](../spec/network.proto)
and [design notes](../docs/DESIGN.md).

## Build and test

Use Go 1.26 or newer. The client and socket tests run without root.

```sh
go test -race ./...
GOOS=linux CGO_ENABLED=0 go vet ./...
GOOS=linux CGO_ENABLED=0 go build -o /tmp/sandboxctl ./cmd/sandboxctl
```

To regenerate the wire types use Buf and the protoc-gen-go v1.36.11 and
protoc-gen-go-grpc v1.5.1 plugins on PATH.

```sh
buf format -w spec/network.proto
buf generate spec/network.proto --template spec/buf.gen.yaml
buf generate spec/shim --template spec/buf.shim.gen.yaml
```

## Linux reference provider

Only use this privileged fixture in a disposable lab with trusted inputs.
Run the server inside a private directory accessible only to the operator.
The target is an existing sandbox network namespace. The lab pre-creates
two isolated service namespaces named after the sandbox ID with suffixes
-build and -data. Each gets one fixed /30 subnet. The direct backend
uses a veth pair. The bridge backend adds a bridge on the service side.

```sh
# Server
sandboxctl -id example -target /run/netns/example -backend bridge -socket /run/lab/provider.sock serve

# Separate client
sandboxctl -id example -socket /run/lab/provider.sock reconcile build data
sandboxctl -id example -socket /run/lab/provider.sock list
sandboxctl -id example -socket /run/lab/provider.sock reconcile data
sandboxctl -id example -socket /run/lab/provider.sock reconcile --none
```

The server reads observed state from Linux. Ready describes local link and
address state only. There is no shared IPAM, automatic sandbox deletion
hook, or tenant isolation guarantee. Run one provider per sandbox.

## Containerd integration

Use a disposable Linux host with root, iproute2, runc and static BusyBox
with httpd, sleep, true, timeout, ip and wget. Use a containerd checkout with the
sandboxed runc shim and SandboxConfig.NetnsPath. Tested at 8a19275ea
with Go 1.27. The lab helper is compiled from the containerd checkout to
use its matching vendored API. No edits to that checkout are required.

```sh
bash demo/lab/build.sh ../containerd
(cd bin && sudo bash ../demo/lab/demo.sh)
```

The script starts a private daemon with CRI disabled. It verifies runtime
membership, foreign link protection, repeated operations, independent HTTP
access to both networks and unchanged task PIDs across four combinations
of backend and transport. In gRPC mode it kills and restarts the provider,
then manually deletes a link and reconciles it. Expect unreachable messages
during offline checks and possible exit 137 warnings from task cleanup.
The final line should say sandbox deleted.

### Controller and cleanup experiments

The pinned base already includes the upstream Update routing fix
(`59e335b86`). Run both variants
from bin on the same kind of disposable Linux host as the demo.

```sh
sudo bash ../demo/lab/demo.sh lifecycle
sudo bash ../demo/lab/demo.sh lifecycle release
```

Both probe UpdateSandbox with a typed extension. The experimental shim's
explicit Unimplemented response is expected. Optionally place an unpatched
helper named sandboxlab-before in bin to verify the original routing error
against the same daemon. The first variant checks provider reconciliation
after independent sandbox deletion. The second checks namespace lifetime
without an explicit detach. See [the decision record](../docs/DESIGN.md#integration-decision-from-the-lifecycle-lab).

## Automatic reconciliation

Use one sandbox-networkd process and private database per sandbox incarnation.
The following commands assume an existing running sandbox, its correct pinned
network namespace, and two provisioned service namespaces as described above.
Use a private directory and a stable daemon socket. Run only one writer.

```bash
daemon=(./sandbox-networkd -address "$containerd_socket" -namespace "$namespace" -id "$id")
owner=$("${daemon[@]}" identity)
./sandboxctl -id "$id" -target "$netns" -socket "$socket" -owner "$owner" -backend bridge serve &
# Wait for the provider socket before enrolling.
"${daemon[@]}" -state "$db" -socket "$socket" -owner "$owner" manage build data
```

Manage runs in the foreground. After a restart run
`./sandbox-networkd -state "$db" resume`. To replace the desired set, stop the
controller and run manage again for the same identity. Use manage --none to
request no networks. Stop and resume retain intent. Do not reuse a retired
file for another sandbox. Keep the provider running until retirement.

Run the restart, replacement and cleanup scenarios in the Linux lab with

```bash
bash demo/lab/build.sh ../containerd
(cd bin && sudo bash ../demo/lab/demo.sh managed reuse)
```

The script forcibly stops only its own test processes. It checks controller
and provider recovery, a containerd outage longer than the grace period,
reconnection, recreation with the same ID, and eventual removal of links.
The lab still owns provider termination, namespace mounts and service bridges.
The provider checks the owner value on each RPC. Supply the same -owner to
sandboxctl for inspection. This value identifies an incarnation and is not
a credential. Keep both sockets and the database private.

## Kata experiment

Use an isolated ARM64 Linux host with working KVM, vhost-vsock, vhost-net,
iproute2, static BusyBox and the extracted Kata Go static 4.5.0 bundle.
Set KATA_ROOT to the absolute path of the extracted opt/kata directory.
Use a trusted bundle. The lab rewrites the local QEMU firmware search path
and drops pmu=off for nested ARM KVM. It starts a private containerd and
a Kata task through io.containerd.kata.v2. No Kubernetes setup is required.

```bash
(cd bin && sudo env KATA_ROOT="$KATA_ROOT" bash ../demo/lab/kata.sh)
(cd bin && sudo env KATA_ROOT="$KATA_ROOT" bash ../demo/lab/kata.sh late)
```

The second run adds the first veth immediately after task start. The test
reports the guest address list, probes HTTP, adds a second host endpoint
and toggles the first endpoint's service bridge membership. See
[Kata findings](../docs/KATA.md) for the difference between link and guest readiness.

See the [required extension experiment](../conformance/README.md#required-extension-experiment) for the pre-start shim acknowledgment test.
