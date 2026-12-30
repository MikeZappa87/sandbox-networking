#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
name=${NAME:-sandboxnet}
release=${KUBE_VERSION:-v1.38.0-beta.0}
version="$release-snet"
base=${BASE:-kindest/node:v1.36.4}
tools=${TOOLS:-$HOME/.local/share/sandboxnet-kind/tools}
work=${WORK:-$HOME/.local/share/sandboxnet-kind/$name}
mkdir -p "$work/node" "$work/components"
export PATH="$tools:$PATH" KUBECONFIG="$work/kubeconfig"
if kind get clusters | grep -Fxq "$name"; then echo "$name already exists" >&2; exit 1; fi
cp "$tools"/{kubeadm,kubelet,kubectl} demo/kind/{Dockerfile,kubeadm-wrapper} bin/{containerd,containerd-shim-sandboxed-runc-v2,containerd-sandbox-init} "$work/node/"
printf %s "$version" > "$work/node/version"
image="sandboxnet-kind:$name"
docker build --build-arg BASE="$base" -t "$image" "$work/node"
mkdir -p "$work/provider/bin"
cp bin/sandboxnet-node "$work/provider/bin/"
docker build --build-arg BASE="$base" -f demo/kind/Provider.Dockerfile -t sandboxnet-node:lab "$work/provider"
# The release images provide the filesystem. Use locally built binaries
# throughout so every component recognizes NetworkIsolatedPods.
for n in kube-apiserver kube-controller-manager kube-scheduler kube-proxy; do
    cp "$tools/$n" "$work/components/$n"
    docker build -t "registry.k8s.io/$n:$version" -f - "$work/components" <<DOCKER
FROM registry.k8s.io/$n:$release
COPY $n /usr/local/bin/$n
DOCKER
done
mapfile -t images < <(kubeadm config images list --kubernetes-version "$version")
for i in "${images[@]}" busybox:1.37; do
    docker image inspect "$i" >/dev/null 2>&1 || docker pull "$i"
done
docker save -o "$work/images.tar" "${images[@]}" busybox:1.37 sandboxnet-node:lab
cat > "$work/kind.yaml" <<CFG
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
featureGates:
  NetworkIsolatedPods: true
nodes:
- role: control-plane
  extraMounts:
  - hostPath: "$work/images.tar"
    containerPath: /kind/snet-images.tar
    readOnly: true
containerdConfigPatches:
- |-
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.sandboxnet]
    runtime_type = "io.containerd.runc.v2"
    runtime_path = "/usr/local/bin/containerd-shim-sandboxed-runc-v2"
    sandbox_provider = "sandboxnet"
    sandboxer = "shim"
    pod_annotations = ["networking.sandbox.io/profile"]
    disable_pause_image_pull = true
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.sandboxnet.options]
    SystemdCgroup = true
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.sandboxnet-primary]
    runtime_type = "io.containerd.runc.v2"
    runtime_path = "/usr/local/bin/containerd-shim-sandboxed-runc-v2"
    sandboxer = "shim"
    pod_annotations = ["networking.sandbox.io/profile"]
    disable_pause_image_pull = true
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.sandboxnet-primary.options]
    SystemdCgroup = true
CFG
kind create cluster --retain --name "$name" --kubeconfig "$KUBECONFIG" --config "$work/kind.yaml" --image "$image" --wait 120s
echo "KUBECONFIG=$KUBECONFIG"
