# Sandbox networking on kind

A single node runs ordinary Pods through kind CNI. The isolated agent selects
the sandboxnet RuntimeClass. Its shim calls the registered DaemonSet provider
during sandbox creation. One veth backend serves two networks. The init
container checks routes before the worker starts. Kubernetes reports no Pod
IP for the isolated agent even though both interfaces have addresses.

## Inspect the running Lima lab from macOS

Run from the sandbox-networking checkout. The wrapper uses the dedicated
kubeconfig inside vmo-kind and leaves the host context alone.

```sh
demo/kind/kubectl get nodes
demo/kind/kubectl -n kube-system get ds sandboxnet-provider
demo/kind/kubectl -n sandboxnet get pods -o wide
demo/kind/kubectl -n sandboxnet exec agent -c worker -- ip route
```

Expect a default route via 192.0.2.1 on eth0 and 198.51.100.0/30 on net1.
These are node-local test links. This test covers neither Internet access
nor recovery after a node reboot or provider crash.

## Build a fresh lab

Use Linux with Bash, Docker, Go and registry access. Tested on ARM64 in
Lima. Run inside the VM from the shared checkout if using Lima. Place the
patched containerd checkout and Kubernetes source alongside this repo.
Use Kubernetes revision 4738781fff5 with NetworkIsolatedPods support.
The stock beta binaries rejected the feature gate. The image build uses
release filesystems with locally compiled binaries.

```bash
set -e
lab=$HOME/.local/share/sandboxnet-kind
export PATH="$lab/tools:$PATH"
mkdir -p "$lab/tools"
GOBIN="$lab/tools" go install sigs.k8s.io/kind@v0.33.0
(
  cd ../kubernetes
  CGO_ENABLED=0 go build -p 8 -ldflags '-s -w -X k8s.io/component-base/version.gitVersion=v1.38.0-beta.0 -X k8s.io/component-base/version.gitMajor=1 -X k8s.io/component-base/version.gitMinor=38' -o "$lab/tools/" ./cmd/{kubelet,kubeadm,kube-apiserver,kube-controller-manager,kube-scheduler,kube-proxy,kubectl}
)
bash demo/lab/build.sh ../containerd
bash demo/kind/up.sh
bash demo/kind/deploy.sh
bash demo/kind/verify.sh --lifecycle
```

The default base is kindest/node:v1.36.4. Set BASE to a local tag for a
cached equivalent. The creator refuses an existing sandboxnet cluster and
retains failed nodes for debugging. If multiple clusters exhaust inotify
instances, check the guest limit. On the three-cluster Lima host we used
`sudo sysctl -w fs.inotify.max_user_instances=1024` until reboot.

Run verify.sh without flags for a read-only readiness and route check.
With --lifecycle it also creates disposable probes, checks that an invalid
profile blocks startup, tests both peers from a shared sandbox and checks
lease removal after deletion. The ordinary control Pod sleeps for seven days.

To remove only this lab, run inside Linux or the guest.

```sh
lab=$HOME/.local/share/sandboxnet-kind
"$lab/tools/kind" delete cluster --name sandboxnet --kubeconfig "$lab/sandboxnet/kubeconfig"
```

## Primary network test

On a fresh cluster built with the second handler in up.sh, run
`bash demo/kind/primary.sh` inside Linux. This creates a temporary
RuntimeClass and a Pod with no isolation field. It selects a missing owner,
checks for a failed sandbox, switches to sandboxnet without restarting
containerd and expects exactly one Pod IP (192.0.2.2). It changes the
selection again before deleting the Pod to verify release follows the
original assignment. The script removes its policy and RuntimeClass.
It leaves the ordinary CNI and isolated control Pods running.

The static addresses are reused in separate test namespaces. These links
are suitable for a single-node lifecycle test only. A real primary provider
needs unique addresses and cluster routing.
