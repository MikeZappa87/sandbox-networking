#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
name=${NAME:-sandboxnet}
export KUBECONFIG="${WORK:-$HOME/.local/share/sandboxnet-kind/$name}/kubeconfig"
export PATH="${TOOLS:-$HOME/.local/share/sandboxnet-kind/tools}:$PATH"
[[ $(kubectl config current-context) == "kind-$name" ]]
pod(){ kubectl -n sandboxnet "$@"; }
node(){ docker exec "$name-control-plane" "$@"; }
pod wait --for=condition=Ready pod/ordinary pod/agent --timeout=90s
[[ -n $(pod get pod ordinary -o jsonpath='{.status.podIP}') ]]
[[ -z $(pod get pod agent -o jsonpath='{.status.podIP}') ]]
[[ $(pod get pod agent -o jsonpath='{.status.initContainerStatuses[0].state.terminated.exitCode}') == 0 ]]
pod exec agent -c worker -- ip route | grep 'default via 192.0.2.1 dev eth0'
pod exec agent -c worker -- ip route | grep '198.51.100.0/30 dev net1'
echo "PASS ordinary CNI and isolated cold setup"
if [[ ${1:-} != --lifecycle ]]; then exit 0; fi

# Only delete the generated probe Pods created by this invocation.
probe=
cleanup(){
    if [[ -n $probe ]]; then pod delete "$probe" --wait=true --timeout=45s; fi
}
trap cleanup EXIT
create_probe(){
    pod create -o name -f - <<YAML
apiVersion: v1
kind: Pod
metadata:
  generateName: snet-probe-
  annotations:
    networking.sandbox.io/profile: $1
spec:
  runtimeClassName: sandboxnet
  podNetwork: Isolated
  terminationGracePeriodSeconds: 1
  containers:
  - name: one
    image: busybox:1.37
    command: ["sleep","300"]
  - name: two
    image: busybox:1.37
    command: ["sleep","300"]
YAML
}
probe=$(create_probe denied)
for _ in {1..40}; do
    if pod get events --field-selector "involvedObject.name=${probe#pod/},reason=FailedCreatePodSandBox" -o jsonpath='{.items[*].message}' | grep -q 'profile denied'; then
        break
    fi
    sleep 1
done
pod get events --field-selector "involvedObject.name=${probe#pod/}" -o jsonpath='{.items[*].message}' | grep -q 'profile denied'
[[ -z $(pod get "$probe" -o jsonpath='{.status.containerStatuses[*].containerID}') ]]
echo "PASS denied profile blocked workload startup"
cleanup
probe=
probe=$(create_probe restricted-agent)
pod wait --for=condition=Ready "$probe" --timeout=60s
for pair in one:192.0.2.1 two:198.51.100.1; do
    pod exec "${probe#pod/}" -c "${pair%:*}" -- ping -c1 -W 2 "${pair#*:}"
done
id=$(node crictl pods --name "^${probe#pod/}$" -q)
[[ $id =~ ^[a-f0-9]{64}$ ]]
lease="/var/lib/sandbox-networking/router/$id.json"
node test -f "$lease"
cleanup
probe=
for _ in {1..30}; do
    if node test ! -e "$lease"; then break; fi
    sleep 1
done
node test ! -e "$lease"
node test ! -e "/var/lib/sandbox-networking/lab/$id.json"
echo "PASS two containers shared the sandbox and both leases were released"
