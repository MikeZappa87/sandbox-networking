#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Run as root in a disposable Linux VM. KATA_ROOT points at the static Go bundle.
set -euo pipefail
kata=${KATA_ROOT:?set KATA_ROOT to the absolute path to opt/kata}
work=$(mktemp -d /run/snk.XXXXXXXX)
id=${work##*/}
export PATH="$PWD:$kata/bin:$PATH"
export KATA_CONF_FILE="$work/configuration.toml"
# The relocated ARM bundle needs an explicit firmware search path.
cat > "$work/qemu-system-aarch64" <<WRAPPER
#!/bin/sh
exec "$kata/bin/qemu-system-aarch64" -L "$kata/share/kata-qemu/qemu" "\$@"
WRAPPER
chmod 700 "$work/qemu-system-aarch64"
sed -e 's/^cpu_features = "pmu=off"/cpu_features = ""/' -e "s|/opt/kata/bin/qemu-system-aarch64|$work/qemu-system-aarch64|g" -e "s|/opt/kata|$kata|g" "$kata/share/defaults/kata-containers/configuration-qemu.toml" > "$KATA_CONF_FILE"
pids=()
created=()
ctl(){ ./ctr --address "$work/c.sock" --namespace sandboxnet "$@"; }
cleanup(){
    if [[ -S $work/c.sock ]]; then
        ctl tasks kill -s SIGKILL "$id" || true
        ctl tasks rm -f "$id" || true
        ctl containers rm "$id" || true
    fi
    for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
    wait || true
    for ns in "${created[@]}"; do ip netns del "$ns"; done
    if [[ -f $work/log ]]; then tail -5 "$work/log"; fi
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
provider=(./sandboxctl -id "$id" -target "/run/netns/$id" -backend bridge)
if [[ ${1:-} != late ]]; then "${provider[@]}" prepare build; fi
echo 'version = 3
disabled_plugins = ["io.containerd.grpc.v1.cri", "io.containerd.cri.v1.images", "io.containerd.cri.v1.runtime"]' > "$work/config"
./containerd --config "$work/config" --root "$work/root" --state "$work/state" --address "$work/c.sock" > "$work/log" 2>&1 &
pids+=("$!")
for _ in {1..100}; do [[ -S $work/c.sock ]] && break; sleep .05; done
mkdir -p "$work/fs/bin"
cp "$(command -v busybox)" "$work/fs/bin"
ctl run --runtime io.containerd.kata.v2 --runtime-config-path "$KATA_CONF_FILE" --rootfs --detach --with-ns "network:/run/netns/$id" "$work/fs" "$id" /bin/busybox sleep 180
guest(){ timeout 20 ./ctr --address "$work/c.sock" --namespace sandboxnet tasks exec --exec-id "probe-$RANDOM" "$id" /bin/busybox "$@"; }
if [[ ${1:-} == late ]]; then
    echo "task started without a configured endpoint"
    "${provider[@]}" attach build
    for _ in {1..40}; do
        if guest ip addr | grep -q '192.0.2.2/30'; then break; fi
        sleep .2
    done
fi
guest uname -r
guest ip addr
fetch(){ guest timeout 6 /bin/busybox wget -T 3 -qO- "http://192.0.2.1:8080/"; }
[[ $(fetch) == build ]]
echo "initial network reachable"
"${provider[@]}" attach data
ip -n "$id" addr show data
sleep 1
guest ip addr
if guest timeout 6 /bin/busybox wget -T 3 -qO- "http://198.51.100.1:8080/"; then
    echo "data reached guest"
else
    guest true
    echo "data unreachable from guest"
fi
"${provider[@]}" detach data
ip -n "$id-build" link set port0 nomaster
guest true
if fetch; then exit 1; fi
guest true
ip -n "$id-build" link set port0 master br0
[[ $(fetch) == build ]]
echo "live bridge disconnect and reconnect passed"
# Distinguish losing connectivity from removal of guest hardware.
"${provider[@]}" detach build
sleep 2
guest true
if fetch; then exit 1; fi
guest true
if guest ip addr show build; then
    echo "guest interface retained after host detach"
else
    guest ip addr
    echo "guest interface no longer visible"
fi
