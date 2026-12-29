#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
work=$(mktemp -d /run/sngv.XXXXXXXX)
id=${work##*/}
runsc=${RUNSC:-$PWD/runsc}
provider=(./sandboxctl -id "$id" -target "/run/netns/$id" -backend bridge)
runtime(){ "$runsc" --root="$work/state" --platform=systrap --network=sandbox "$@"; }
guest(){ runtime exec "$id" /bin/busybox "$@"; }
created=()
pids=()
cleanup(){
    runtime delete -force "$id" || true
    if mountpoint -q "$work/state/null-netns"; then umount "$work/state/null-netns"; fi
    for pid in "${pids[@]}"; do kill "$pid" || true; done
    for ns in "${created[@]}"; do ip netns del "$ns"; done
    rm -rf -- "$work"
}
trap cleanup EXIT
for ns in "$id" "$id-build" "$id-data"; do
    ip netns add "$ns"
    created+=("$ns")
    ip -n "$ns" link set lo up
done
for n in build data; do
    mkdir "$work/$n"
    echo "$n" > "$work/$n/index.html"
    ip netns exec "$id-$n" busybox httpd -f -p 8080 -h "$work/$n" &
    pids+=("$!")
done
mkdir -p "$work/rootfs/bin"
cp /usr/bin/busybox "$work/rootfs/bin"
cat > "$work/config.json" <<JSON
{"ociVersion":"1.1.0","root":{"path":"rootfs"},"process":{"terminal":false,"user":{"uid":0,"gid":0},"args":["/bin/busybox","sleep","120"],"cwd":"/"},"mounts":[{"destination":"/proc","type":"proc","source":"proc"}],"linux":{"namespaces":[{"type":"pid"},{"type":"mount"},{"type":"ipc"},{"type":"uts"},{"type":"network","path":"/run/netns/$id"}]}}
JSON
"${provider[@]}" prepare build
runtime run -detach -bundle "$work" "$id"
guest ip addr
fetch(){ guest timeout 5 /bin/busybox wget -T 3 -qO- "http://$1:8080/"; }
[[ $(fetch 192.0.2.1) == build ]]
echo "initial build reachable"
"${provider[@]}" attach data
sleep 1
guest ip addr
if fetch 198.51.100.1; then echo "late data reachable"; else guest true; echo "late data unreachable"; fi
"${provider[@]}" detach data
ip -n "$id-build" link set port0 nomaster
if fetch 192.0.2.1; then exit 1; fi
guest true
ip -n "$id-build" link set port0 master br0
[[ $(fetch 192.0.2.1) == build ]]
echo "bridge switch passed"
"${provider[@]}" detach build
guest ip addr
if fetch 192.0.2.1; then exit 1; fi
guest true
echo "host detach blocked build"
