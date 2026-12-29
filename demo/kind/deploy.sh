#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
cd "$(dirname "$0")/../.."
name=${NAME:-sandboxnet}
export KUBECONFIG="${WORK:-$HOME/.local/share/sandboxnet-kind/$name}/kubeconfig"
export PATH="${TOOLS:-$HOME/.local/share/sandboxnet-kind/tools}:$PATH"
[[ $(kubectl config current-context) == "kind-$name" ]]
kubectl wait --for=condition=Ready "node/$name-control-plane" --timeout=120s
kubectl create namespace sandboxnet --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -f spec/kubernetes/
kubectl wait --for=condition=Established --timeout=60s crd/{networkprofiles,networks}.networking.sandbox.io
kubectl apply -f demo/kubernetes/node-networks.yaml -f demo/kubernetes/node-profile.yaml
kubectl label node "$name-control-plane" sandboxnet.io/handler=enabled --overwrite
kubectl apply -f demo/kubernetes/node.yaml
kubectl rollout status -n kube-system daemonset/sandboxnet-provider --timeout=100s
kubectl -n sandboxnet run ordinary --image=busybox:1.37 --restart=Never --dry-run=client -o yaml --command -- sleep 604800 | kubectl apply -f -
kubectl apply -f demo/kubernetes/node-pod.yaml
kubectl -n sandboxnet wait --for=condition=Ready pod/ordinary pod/agent --timeout=100s
