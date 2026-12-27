#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
work=$(mktemp -d /run/sncri.XXXXXXXX)
export PATH="${CRIO_BIN:?path to CRI-O bin directory}:$PATH"
cri(){ crictl --config "$work/crictl.yaml" --runtime-endpoint "unix://$work/crio.sock" "$@"; }
source "${SUITE:-../conformance/linux.sh}"
cleanup(){
    if declare -F cold_cleanup >/dev/null; then cold_cleanup; fi
    cleanup_networks
    if [[ -n ${cold_data:-} && -e /run/netns/$cold_data ]]; then ip netns del "$cold_data"; fi
    if [[ -n ${pod:-} ]]; then cri stopp "$pod" || true; cri rmp "$pod" || true; fi
    if [[ -n ${server:-} ]]; then kill "$server" || true; wait "$server" || true; fi
    if [[ -f $work/log ]]; then tail -6 "$work/log"; fi
    rm -rf -- "$work"
}
trap cleanup EXIT
echo '{}' > "$work/crictl.yaml"
mkdir -p "$work"/{root,run,fs/bin,cni,hooks,ns,pods}
cp /usr/bin/busybox "$work/fs/bin"
ln -s busybox "$work/fs/bin/sh"
printf '#!/bin/sh\nexec /bin/busybox sleep 600\n' > "$work/fs/pause"
chmod +x "$work/fs/pause"
tar -C "$work/fs" -cf "$work/fs.tar" .
podman --storage-driver=vfs --root "$work/root" --runroot "$work/run" import "$work/fs.tar" localhost/snet:lab
cat > "$work/crio.conf" <<CFG
[crio]
root="$work/root"
runroot="$work/run"
storage_driver="vfs"
log_dir="$work/pods"
version_file="$work/version"
clean_shutdown_file="$work/clean"
internal_wipe=false
[crio.api]
listen="$work/crio.sock"
[crio.runtime]
default_runtime="crun"
cgroup_manager="cgroupfs"
pinns_path="$CRIO_BIN/pinns"
namespaces_dir="$work/ns"
container_exits_dir="$work/exits"
hooks_dir=["$work/hooks"]
[crio.runtime.runtimes.crun]
runtime_path="/usr/bin/crun"
runtime_root="$work/crun"
[crio.image]
pause_image="localhost/snet:lab"
pause_command="/pause"
[crio.network]
network_dir="$work/cni"
plugin_dirs=["/opt/cni/bin"]
[crio.nri]
enable_nri=false
CFG
echo '{"cniVersion":"1.0.0","name":"snet","plugins":[{"type":"ptp","ipam":{"type":"host-local","dataDir":"'"$work"'/ipam","subnet":"10.203.241.0/30"}}]}' > "$work/cni/10-test.conflist"
crio --config "$work/crio.conf" --config-dir '' >"$work/log" 2>&1 &
server=$!
for _ in {1..100}; do [[ -S $work/crio.sock ]] && break; kill -0 "$server"; sleep .1; done
echo '{"metadata":{"name":"snet","uid":"'"$RANDOM-$RANDOM"'","namespace":"sandboxnet","attempt":1},"linux":{}}' > "$work/pod.json"
pod=$(cri runp "$work/pod.json")
cri inspectp "$pod" | jq '{state:.status.state, pid:.info.pid,namespace:.status.metadata.namespace}'
echo "$pod"
pid=$(cri inspectp "$pod" |jq -er '.info.pid |select(.>1)')
target=/proc/$pid/ns/net
[[ ! "$target" -ef /proc/self/ns/net ]]
echo '{"metadata":{"name":"worker"},"image":{"image":"localhost/snet:lab"},"command":["/bin/busybox","sleep","300"],"log_path":"worker.log","linux":{}}' > "$work/task.json"
if [[ ${1:-} == cold ]]; then
    source "${COLD_SUITE:-../conformance/cold.sh}"
    sandbox_id=$pod
    ip netns add "$pod-build"
    net_names+=("$pod-build")
    cold_data="$pod-data"
    assert_no_workload(){ [[ -z $(cri ps -a -q --pod "$pod") ]]; }
    cold_prepare
    jq --arg script "$first_process" '.command=["/bin/busybox","sh","-c",$script]' "$work/task.json" > "$work/first.json"
    mv "$work/first.json" "$work/task.json"
fi
task=$(cri create "$pod" "$work/task.json" "$work/pod.json")
cri start "$task"
if [[ ${1:-} == cold ]]; then
    for _ in {1..40}; do
        if cri exec --sync "$task" /bin/busybox grep -qx ready /cold-ready; then
            echo "PASS CRI-O first process verified both addresses and routes"
            exit 0
        fi
        sleep .1
    done
    cri logs "$task"
    exit 1
fi
sandbox_id=$pod
manager_kind=cri
daemon_bin=./cri-networkd
address="$work/crio.sock"
probe(){ cri exec --sync "$task" /bin/busybox timeout 4 /bin/busybox wget -qO- "$1"; }
primary=$(nsenter -t "$pid" -n ip -o -4 addr show eth0)
[[ -n $primary ]]
remove_sandbox(){
    [[ $(nsenter -t "$pid" -n ip -o -4 addr show eth0) == "$primary" ]]
    echo "CRI primary address preserved"
    cri stop -t 1 "$task"
    cri rm "$task"
    cri stopp "$pod"
    cri rmp "$pod"
    pod=
}
exercise
