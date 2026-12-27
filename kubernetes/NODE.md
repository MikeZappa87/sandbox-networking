# Network-isolated Pods through a dedicated shim

Use a disposable Linux node with NetworkIsolatedPods support enabled,
a dedicated sandboxnet namespace, rootful containerd, cgroup v2 and the
experimental sandboxed-runc prerequisites. The upstream discussion is in
[CONTAINERD.md](../CONTAINERD.md). This path does not route kubelet through
the experimental proxy. No NRI plugin or default CNI attachment is used
for the isolated workload. The provider Pod needs ordinary API connectivity.

## What changes for Kubernetes

**Start with one test node.** Keep the existing default runtime and CNI.
No Kubernetes or kubelet source changes are required.

- **Node and cluster operators** install the patched shim and helpers, add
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
two-file patch from this repository once. Skip these two commands if
your checkout already contains the generic sandboxLifecycle interface.
The earlier networking-specific shim commit is incompatible.

```sh
git -C ../containerd apply --check "$PWD/containerd-shim.patch"
git -C ../containerd apply "$PWD/containerd-shim.patch"
```

From the sandbox-networking root run

```sh
set -e
bash lab/build.sh ../containerd
bash lab/build-probe.sh ../containerd
(cd bin && sudo bash ../lab/node.sh)
```

The last command needs Linux, Podman, runc, static BusyBox, iproute2,
Python 3, jq, findmnt and crictl with isolated Pod support. The lab requires an
unused /run/sandbox-networking directory. It starts its own daemon and
uses a loopback HTTP fixture for the Kubernetes API. Run it before deploying the node service.

## Kubernetes deployment for testing

Install containerd-shim-netprobe-v2, containerd-shim-netprobe-v2.json,
containerd-sandbox-init and sandboxnet-node together in a root-owned binary directory on the selected
node. The adapter loads [shim settings](shim.json) from the executable path plus .json. Relative helper paths resolve beside the executable. Set nativeHelper to an empty string on CRI-only nodes. Use the existing v3 runtime
handler configuration, adjusting the executable path for that installation.

```toml
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.sandboxnet]
  runtime_type = "io.containerd.runc.v2"
  runtime_path = "/usr/local/bin/containerd-shim-netprobe-v2"
  sandboxer = "shim"
  pod_annotations = ["networking.sandbox.io/profile"]
  disable_pause_image_pull = true
```

Load the handler on the disposable node before labeling it. Keep CRI
namespace pins under /run/netns or /var/run/netns. Verify the host pin
directory propagates new mounts into the provider container. Build the image for the node architecture. Ensure the selected node has
the image in its k8s.io containerd namespace. For a single test node, from the project root run

```sh
docker build -t sandboxnet-node:lab -f kubernetes/Dockerfile .
docker save sandboxnet-node:lab | sudo ctr -n k8s.io images import -
kubectl apply -f kubernetes/network.yaml -f kubernetes/profile.yaml
kubectl wait --for=condition=Established crd/networks.networking.sandbox.io
kubectl wait --for=condition=Established crd/networkprofiles.networking.sandbox.io
kubectl apply -f kubernetes/node-networks.yaml -f kubernetes/node-profile.yaml
kubectl apply -f kubernetes/node.yaml
kubectl label node "$NODE" sandboxnet.io/handler=enabled
kubectl rollout status -n kube-system daemonset/sandboxnet-provider
kubectl apply -f kubernetes/node-pod.yaml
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
| helper, nativeHelper, timeout, socket | Operator-owned shim JSON. Timeout bounds the helper process and its RPC. The socket selects the router. |
| nativeNetworks | Optional native static network file, relative to the shim or absolute. See the [CLI fixture](../cmd/sandboxctl/lab.json). |
| socket, stateDir, rollbackTimeout | Each service has its own socket and private persistent lease directory. Keep these under trusted host mounts. |
| runtimeClasses, profiles | The router permits only listed RuntimeClasses and namespace/profile pairs. Align the Role and scheduling with the allowlist. |
| providers, defaultProvider | Provider names map to distinct, trusted Unix sockets. Only legacy attachments use defaultProvider. |
| pins | Static backend mapping of host namespace roots to container mount points. Adjust volume mounts to match. |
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

## Implement a provider

Implement the [NodeProvider RPCs](../api/network.proto) on an operator-owned
Unix socket. PrepareSandbox receives the sandbox ID, host namespace path,
Pod identity, profile and resolved attachments for that provider. Each includes name,
network_ref, interface_name, role and config_json. Validate the config and
honor the requested interface and role before reporting success. Legacy
profiles use required_networks and static networks. The router rejects mixed
formats. Upgrade providers before enabling referenced profiles. Validate
ownership, apply the entire set idempotently and return success only after
verification. ReleaseSandbox must handle partial setup and duplicate calls.
Keep leases across restarts. The static backend is a reference implementation.
