# Network-isolated Pods through a dedicated shim

Use a disposable Linux node with NetworkIsolatedPods support enabled,
a dedicated sandboxnet namespace, rootful containerd, cgroup v2 and the
experimental sandboxed-runc prerequisites. The upstream discussion is in
[CONTAINERD.md](../../docs/CONTAINERD.md). This path does not route kubelet through
the experimental proxy. No NRI plugin or default CNI attachment is used
for the isolated workload. The provider Pod needs ordinary API connectivity.

## What changes for Kubernetes

**Start with one test node.** Keep the existing default runtime and CNI.
No Kubernetes or kubelet source changes are required.

- **Node and cluster operators** install the patched daemon, shim and sandbox init, add
  a dedicated containerd handler, and deploy the RuntimeClass, CRDs, RBAC,
  provider and network definitions below. Schedule participating Pods on
  prepared nodes.
- **Workload authors** set `runtimeClassName: sandboxnet`, `podNetwork: Isolated`
  and the `networking.sandbox.io/profile` annotation on the Pod. See the
  [example Pod](node-pod.yaml). Application images need no changes.
- **Other workloads** keep their current runtime and networking configuration.

### Can Pods omit runtimeClassName?

Containerd already selects its configured `default_runtime_name` when kubelet
sends an empty runtime handler. A future default-handler deployment could
therefore omit the RuntimeClass resource and the per-Pod runtimeClassName.
Participating Pods would still request isolation and select a profile.

**Keep the current PoC handler opt-in.** Making it the node default today
could block ordinary Pods, including the provider itself. The adapter
requires a private namespace and a profile for CRI requests. Before a
node-wide rollout, it needs to skip unannotated and host-networked Pods
during preparation and teardown, and the router must allow an empty
runtime class name. Verify that ordinary CNI Pods and system Pods start
and that an invalid requested profile still blocks startup.

## Build and reproduce without a cluster

Use a clean sibling checkout of containerd at `574e99f71`. Apply the
provider patch from this repository once. Skip these two commands if
your checkout already contains the sandbox_provider handler field.
The earlier networking-specific shim commit is incompatible.

```sh
git -C ../containerd apply --check "$PWD/demo/containerd-shim.patch"
git -C ../containerd apply "$PWD/demo/containerd-shim.patch"
```

From the sandbox-networking root run

```sh
set -e
bash demo/lab/build.sh ../containerd
(cd bin && sudo bash ../demo/lab/node.sh)
# Exercise the explicit socket alternative on the same disposable host.
(cd bin && sudo env STATIC_PROVIDER=1 bash ../demo/lab/node.sh)
```

The lab needs Linux, Podman, runc, static BusyBox, iproute2,
Python 3, jq, findmnt and crictl with isolated Pod support. The lab requires an
unused /run/sandbox-networking directory. It starts its own daemon and
uses a loopback HTTP fixture for the Kubernetes API. Run it before deploying the node service.

## Kubernetes deployment for testing

Install the patched containerd daemon, containerd-shim-sandboxed-runc-v2
and containerd-sandbox-init. The normal sandboxed shim build includes the
gRPC client. The Kubernetes path needs no build overlay or helper JSON.
Use a dedicated handler and a root-controlled Unix socket on each node.

```toml
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.sandboxnet]
  runtime_type = "io.containerd.runc.v2"
  runtime_path = "/usr/local/bin/containerd-shim-sandboxed-runc-v2"
  sandbox_provider = "sandboxnet"
  sandboxer = "shim"
  pod_annotations = ["networking.sandbox.io/profile"]
  disable_pause_image_pull = true
```

### Provider registration

With the default containerd state directory, a named or dynamically selectable shim handler enables two
directories on the node. Adjust the paths in [node.yaml](node.yaml) if
containerd uses a different state directory.

1. The router listens on `/run/containerd/sandbox-providers/sandboxnet.sock`.
   The filename supplies the provider name. Names start with a lowercase
   letter and contain at most 63 lowercase letters, digits or hyphens.
2. It opens a [Register stream](../../spec/shim/provider.proto) to
   `/run/containerd/sandbox-registration/registration.sock`. Containerd
   accepts one active registration per stable name. Unlisted names must advertise primary networking. A socket file
   alone cannot register a provider. The router reconnects on disconnect.
3. Before selecting the endpoint for a new sandbox, CRI calls the standard
   gRPC health Check method for `containerd.runtime.sandbox.provider.v1.SandboxProvider`
   with a two-second deadline. A missing or unhealthy provider blocks that
   handler. The router reports its own availability. PrepareSandbox still
   verifies all requested backend attachments before startup.
4. The shim receives the resolved socket. Cleanup uses the recorded path
   even if registration has ended. Keep the same provider at this path until
   all its leases are released.

Only trusted administrators and providers should have access to these
directories. The sample mounts registration read-only and the endpoint
directory read-write into the router. Anyone with write access there can
replace other providers' sockets. Use a single trusted router on shared nodes.

For a fixed endpoint, replace `sandbox_provider` with
`sandbox_provider_socket = "/run/sandbox-networking/provider.sock"`.
Set the router's `socket` to the same path, omit `registrationSocket`,
and remove the registration and endpoints volumes and mounts. This mode
uses direct RPCs without registration or a health preflight. The two handler
settings are mutually exclusive. Neither mode changes CRI NetworkReady.

### Deploy the router

Load the handler on the disposable node before labeling it. Keep CRI
namespace pins under /run/netns or /var/run/netns. Verify the host pin
directory propagates new mounts into the provider container. Build the image for the node architecture. Ensure the selected node has
the image in its k8s.io containerd namespace. For a single test node, from the project root run

```sh
docker build -t sandboxnet-node:lab -f demo/kubernetes/Dockerfile .
docker save sandboxnet-node:lab | sudo ctr -n k8s.io images import -
kubectl apply -f spec/kubernetes/network.yaml -f spec/kubernetes/profile.yaml
kubectl wait --for=condition=Established crd/networks.networking.sandbox.io
kubectl wait --for=condition=Established crd/networkprofiles.networking.sandbox.io
kubectl apply -f demo/kubernetes/node-networks.yaml -f demo/kubernetes/node-profile.yaml
kubectl apply -f demo/kubernetes/node.yaml
kubectl label node "$NODE" sandboxnet.io/handler=enabled
kubectl rollout status -n kube-system daemonset/sandboxnet-provider
kubectl apply -f demo/kubernetes/node-pod.yaml
kubectl describe pod -n sandboxnet agent
kubectl logs -n kube-system daemonset/sandboxnet-provider -c router
kubectl logs -n kube-system daemonset/sandboxnet-provider -c provider
```

The manifest uses a privileged test DaemonSet with host namespace visibility
and a root-only local socket. Limit access to trusted administrators. The
Role grants get for Pods in sandboxnet and the named profile and Networks. Restrict
Network and profile edits and which workloads may opt in through admission. The sample
only provisions private test veth pairs. It does not implement cluster IPAM,
NetworkPolicy, Kubernetes Service routing or an Internet gateway.

Remove the workload before removing the provider or handler. Confirm release
in the provider log and check that the sandbox ID's lease and peer namespace
pins are gone. Only then remove the example resources and node label.

## Configure provider routing

The [DaemonSet and ConfigMap](node.yaml) run a router and a static reference
backend. Restart them after config changes. Drain active sandboxes before
changing endpoints or state locations. The router reads Kubernetes via
client-go using its service account or an explicit KUBECONFIG in the lab.

| Setting | Owner and meaning |
| --- | --- |
| sandbox_provider | Select a registered provider by name. |
| sandbox_provider_socket | Select an explicit endpoint instead. |
| registrationSocket | Router setting for the containerd registration service. Omit for fixed endpoints. |
| socket, stateDir, rollbackTimeout | Each service has its own socket and private persistent lease directory. Keep these under trusted host mounts. |
| runtimeClasses, profiles | The router permits only listed RuntimeClasses and namespace/profile pairs. Align the Role and scheduling with the allowlist. |
| providers, defaultProvider | Provider names map to distinct, trusted Unix sockets. Only legacy attachments use defaultProvider. |
| pins | Router and backend mapping of host namespace roots to container mount points. Adjust volume mounts to match. |
| backend, networks, networkRefs, peer, bridge | Static backend selects direct or bridge mode, IPv4 link pairs, peer and bridge names. Its local peer namespaces use the iproute2 convention. |

## Choose networks and routes

The [profile](node-profile.yaml) gives each attachment a logical name.
Its networkRef selects a [Network](node-networks.yaml) in the Pod namespace.
The Network selects the provider and supplies its opaque config. Restrict
write access to both resources to trusted operators.

| Attachment | Network | Sandbox interface | Routing |
| --- | --- | --- | --- |
| primary | workload-uplink | eth0 | Default via 192.0.2.1 |
| storage | storage-private | net1 | Connected 198.51.100.0/30 only |

The role controls routing independently of the name or list order. Use unique
interface names and at most one primary. All-secondary profiles request no
default route. The sample static provider accepts namespace/name pairs in
networkRefs and creates isolated veth peers. The default route demonstrates
route selection without providing Internet access or a Kubernetes Pod IP.

For a physical storage VLAN, an operator could register a VLAN provider,
authorize the new Network in the reader Role and change the storage
attachment's networkRef to storage-vlan-100. This illustrative config
requires a separate provider that understands these fields.

```yaml
apiVersion: networking.sandbox.io/v1alpha1
kind: Network
metadata:
  name: storage-vlan-100
  namespace: sandboxnet
spec:
  provider: vlan
  config:
    parent: eno2
    vlanID: 100
    mtu: 1500
```

A Pod selects a profile, never an executable or endpoint. The router groups
networks by provider and persists each attempted call before sending it.
Rollback and teardown use reverse order and the saved routes, even when the
Pod no longer exists. An offline provider can delay deletion. Operators must
retain the registered endpoint until release succeeds.

## Recovery

The shim records the selected socket in the bundle before preparation.
Stop publishes the exit before release. If the provider is offline,
removal can report an error after the sandbox has stopped. Retry removal
when the provider returns. Shim delete also reads the bundle record.

The example mounts persistent leases at /var/lib/sandbox-networking.
With pins configured, the router checks leases on startup and every 15
seconds. It retries release for previous boot IDs and missing namespace
pins. Keep the pin mappings stable and accessible for the lifetime of
the sandbox. Losing sight of a live pin can trigger premature cleanup.
A missing root directory stops that check. Direct providers must implement
their own orphan reconciliation.

## Implement a provider

To bypass the router, serve [SandboxProvider](../../spec/shim/provider.proto)
on the configured socket. Return a non-nil `PrepareSandboxResponse.network`.
With `primaryNetwork` enabled the sample router accepts ordinary Pods
subject to the existing identity, profile and RuntimeClass checks. It
reports the static primary address. See [operator selection](../../docs/CONTAINERD.md#primary-network-ownership).
Missing results block creation and trigger release. A provider can supply
`primary_ip` and `additional_ips` for the sandbox, but isolated Pods retain
empty Kubernetes IP status. Release must be idempotent by sandbox ID.

The following instructions apply to router backends.


Implement the [NodeProvider RPCs](../../spec/network.proto) on an operator-owned
Unix socket. PrepareSandbox receives the sandbox ID, host namespace path,
Pod identity, profile and resolved attachments for that provider. Each includes name,
network_ref, interface_name, role and config_json. Validate the config and
honor the requested interface and role before reporting success. Legacy
profiles use required_networks and static networks. The router rejects mixed
formats. Upgrade providers before enabling referenced profiles. Validate
ownership, apply the entire set idempotently and return success only after
verification. ReleaseSandbox must handle partial setup and duplicate calls.
Keep leases across restarts. The static backend is a reference implementation.
