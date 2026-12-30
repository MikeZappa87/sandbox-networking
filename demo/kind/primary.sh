#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
cd "$(dirname "$0")/../.."
name=${NAME:-sandboxnet}
export KUBECONFIG="${WORK:-$HOME/.local/share/sandboxnet-kind/$name}/kubeconfig"
export PATH="${TOOLS:-$HOME/.local/share/sandboxnet-kind/tools}:$PATH"
[[ $(kubectl config current-context) == "kind-$name" ]]
node(){ docker exec "$name-control-plane" "$@"; }
pod(){ kubectl -n sandboxnet "$@"; }
handler=sandboxnet-primary
policy=/etc/containerd/sandbox-primary.d/$handler
node grep -q sandboxnet-primary /etc/containerd/config.toml
node test ! -e "$policy"
node install -d -m 0755 "${policy%/*}"
kubectl create -f - <<YAML
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: $handler
handler: $handler
YAML
probe=
cleanup(){
    if [[ -n $probe ]]; then pod delete "$probe" --ignore-not-found --wait=false; fi
    node rm -f "$policy"
    kubectl delete runtimeclass "$handler"
}
trap cleanup EXIT
select_provider(){
    node sh -ec 'echo "$1" > "$2.tmp" && mv "$2.tmp" "$2"' -- "$1" "$policy"
}
create_probe(){
    sed -e '/podNetwork:/d' -e 's/name: agent$/generateName: delegated-/' -e "s/runtimeClassName: sandboxnet/runtimeClassName: $handler/" demo/kubernetes/node-pod.yaml | pod create -f - -o name
}
select_provider missing
probe=$(create_probe)
for _ in {1..45}; do
    if pod get events --field-selector "involvedObject.name=${probe#pod/}" -o jsonpath='{.items[*].message}' | grep -q 'not registered'; then break; fi
    sleep 1
done
pod get events --field-selector "involvedObject.name=${probe#pod/}" -o jsonpath='{.items[*].message}' | grep -q 'not registered'
[[ -z $(pod get "$probe" -o jsonpath='{.status.podIP}') ]]
echo "PASS missing owner blocked startup"
select_provider sandboxnet
pod wait --for=condition=Ready "$probe" --timeout=100s
[[ $(pod get "$probe" -o jsonpath='{.status.podIPs[*].ip}') == 192.0.2.2 ]]
pod exec "${probe#pod/}" -c worker -- ip route
id=$(node crictl pods --name "^${probe#pod/}$" -q)
[[ $id =~ ^[a-f0-9]{64}$ ]]
node test -f "/var/lib/sandbox-networking/router/$id.json"
select_provider missing
pod delete "$probe" --timeout=90s
probe=
node test ! -e "/var/lib/sandbox-networking/router/$id.json"
echo "PASS primary Pod IP and release after policy change"
