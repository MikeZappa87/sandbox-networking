#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
source "${SUITE:-../conformance/linux.sh}"
work=$(mktemp -d /run/snsolo.XXXXXXXX)
sandbox_id=${work##*/}
address=/run/netns
manager_kind=standalone
daemon_bin=./sandbox-networkd
target="$address/$sandbox_id"
ip netns add "$sandbox_id"
cleanup(){
    cleanup_networks
    if [[ -e $target ]]; then ip netns del "$sandbox_id"; fi
    rm -rf -- "$work"
}
trap cleanup EXIT
ip -n "$sandbox_id" link set lo up
probe(){ ip netns exec "$sandbox_id" busybox timeout 4 /bin/busybox wget -qO- "$1"; }
remove_sandbox(){ ip netns del "$sandbox_id"; }
exercise
