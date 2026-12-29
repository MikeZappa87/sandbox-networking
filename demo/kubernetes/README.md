# Kubernetes sandbox networking

Use the [dedicated RuntimeClass and node provider](NODE.md) for the current integration.
Use node-profile.yaml and node-pod.yaml with that handler. The example.yaml
below belongs to a separate lab.

## Historical CRI proxy experiment

The [CRI proxy](../../cmd/sandbox-cri-gate) holds CreateContainer for a Pod
with the `networking.sandbox.io/profile` annotation. This includes init
containers, sidecars and application containers. No containerd patch is
required. The kubelet must use the proxy as its runtime endpoint.

RunPodSandbox still creates the isolated sandbox. The proxy queries the
upstream CRI status on every create, including ordinary Pods. When neither
the request nor the sandbox selects a profile, it forwards the request
after that lookup. For selected Pods, the two annotations must agree.
The proxy checks the live Pod UID, namespace, isolation mode and profile,
then reads the namespaced NetworkProfile. Every attachment is required.
The reference provider uses the network name as the interface name.

The gate calls Prepare on the provider socket for this sandbox ID, with
the same owner token as the CRI manager. It forwards CreateContainer
only after successful verification. A missing provider, invalid profile,
identity mismatch or timeout returns an error. A retry rechecks the plan.
The preparation budget is 20 seconds or the caller's shorter deadline.

## Disposable node setup

Use a Linux node supporting [network-isolated Pods](https://www.kubernetes.dev/resources/keps/6313/)
with the feature enabled, a sandboxnet namespace and a trusted node operator.
The example uses the static provider's build and data networks.
Restrict profile writes and admission of the annotation to approved users.
The allow flag approves one namespace/profile pair for the entire node.
Use a dedicated kubeconfig with only get access to Pods and NetworkProfiles
in that namespace. The proxy uses client-go with this kubeconfig.

From the repository root, install the CRD as an administrator and build
the binaries. Create the runtime directory with private permissions.

```sh
kubectl apply -f spec/kubernetes/profile.yaml
kubectl wait --for=condition=Established crd/networkprofiles.networking.sandbox.io
go build -o bin/ ./cmd/...
install -d -m 0700 /run/snet
runtime=/run/containerd/containerd.sock
KUBECONFIG=/etc/snet/reader.conf bin/sandbox-cri-gate \
  -listen /run/snet/cri.sock -runtime "$runtime" \
  -providers /run/snet -allow sandboxnet/restricted-agent
```

On this test node route kubelet's container runtime endpoint to
`unix:///run/snet/cri.sock`. Keep direct runtime access restricted to
trusted components. Use the original runtime socket for the node provider.
Apply `kubectl apply -f kubernetes/example.yaml` with operator credentials.
The first creates will fail until the provider is available.

For this manual lab, obtain the full sandbox ID and verify its pinned
network namespace path with the runtime. Set id and target accordingly.
In a second shell, set runtime to the original socket path and run as root

```sh
owner=$(bin/sandbox-networkd -manager cri -address "$runtime" \
  -namespace sandboxnet -id "$id" identity) || exit 1
ip netns add "$id-build"
ip netns add "$id-data"
bin/sandboxctl -target "$target" -id "$id" -owner "$owner" \
  -socket "/run/snet/$id.sock" serve
```

Check that the init container sees both links. These service namespaces
are for local testing. They do not provide cluster networking. After the
test delete the example Pod and profile, stop the dedicated provider,
remove its two test namespaces and release the namespace pin. Restore
the original kubelet endpoint before stopping the proxy.

## Boundaries and evidence

* The guarantee is at container creation. Sandbox infrastructure and a VM
  may already be running. This cannot inject a device before VM boot or
  guard against changes between creation and start. Direct runtime callers
  can bypass the gate. Keep exclusive network ownership during launch.
* Keep profiles stable during a Pod lifetime. Prepare is additive. This
  prototype does not watch updates, revoke access or manage provider cleanup.
* This proxy adds a runtime dependency for every Pod. It does not relay
  arbitrary gRPC metadata or implement production failover. Use a test node.
* Run `go test -race ./cmd/sandbox-cri-gate` for Unix socket tests using
  simulated CRI, Kubernetes and provider responses. The kubelet path and
  CRD admission still need a live cluster test.

## Future resource design

A namespaced SandboxNetworkAttachment could record a Pod reference with
UID, a profile reference and generation, and the desired network set.
A node agent would bind status to the current sandbox ID and creation
time, report per-interface readiness and errors, and reconcile replacement
sandboxes. Use Pod ownership for garbage collection and confirm provider
release before removing any cleanup finalizer. Keep attachment status
separate from the Kubernetes Pod IP. A controller could manage provider
startup and cleanup, while the synchronous gate still enforces ordering.
This resource is a proposal only.

## Sandbox extensions

The [native sandbox example](../../docs/CONTAINERD.md) uses a cooperating launcher
and shim. Stock CRI does not populate this extension from the Pod profile.
