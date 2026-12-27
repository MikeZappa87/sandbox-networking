#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Sourced by launchers. Only the caller controls whether a workload starts.
first_process='set -eu
for pair in build:192.0.2 data:198.51.100; do
    name=${pair%:*}
    subnet=${pair#*:}
    /bin/busybox ip -4 addr show "$name" | /bin/busybox grep -F "inet $subnet.2/30 "
    /bin/busybox ip route get "$subnet.1" | /bin/busybox grep -F "dev $name "
done
echo ready > /cold-ready
exec /bin/busybox sleep 120'

gate(){
    "${cold[@]}" -timeout "$1" prepare build data || return 1
    touch "$work/launch"
}

cold_prepare(){
    local socket="$work/cold.sock" delayed
    ./sandboxctl -target "$target" -id "$sandbox_id" -socket "$socket" serve &
    cold_server=$!
    for _ in {1..100}; do [[ -S $socket ]] && break; sleep .05; done
    cold=(./sandboxctl -socket "$socket" -id "$sandbox_id")
    # The second network is initially missing. The first must roll back.
    if gate 400ms; then echo "unexpected launch on missing network" >&2; return 1; fi
    [[ ! -f $work/launch ]]
    [[ $("${cold[@]}" list) == '{}' ]]
    if ip -n "$sandbox_id-build" link show port0 &>/dev/null; then return 1; fi
    echo "PASS missing network blocked launch and released first pair"
    # A name conflict must fail without deleting the foreign interface.
    nsenter --net="$target" ip link add data type dummy
    ip netns add "$sandbox_id-data"
    if gate 3s; then echo "unexpected launch on foreign interface" >&2; return 1; fi
    [[ ! -f $work/launch ]]
    [[ $("${cold[@]}" list) == '{}' ]]
    nsenter --net="$target" ip link del data
    ip netns del "$sandbox_id-data"
    echo "PASS permanent conflict blocked launch and preserved foreign link"
    # Only provide the second namespace after seeing the first endpoint.
    (
        for _ in {1..100}; do
            if ip -n "$sandbox_id-build" link show port0 &>/dev/null; then break; fi
            sleep .05
        done
        ip -n "$sandbox_id-build" link show port0 >/dev/null
        sleep .3
        [[ ! -f $work/launch ]]
        assert_no_workload
        ip netns add "$sandbox_id-data"
    ) &
    delayed=$!
    gate 10s
    wait "$delayed"
    [[ -f $work/launch ]]
    echo "PASS delayed network gated startup"
    # Retries must leave pre-existing links alone, but reject route drift.
    nsenter --net="$target" ip route del 192.0.2.0/30 dev build
    if "${cold[@]}" prepare build data; then return 1; fi
    nsenter --net="$target" ip link show data >/dev/null
    nsenter --net="$target" ip route add 192.0.2.0/30 dev build src 192.0.2.2
    "${cold[@]}" prepare build data
    echo "PASS route drift blocked startup and retry preserved both links"
}

cold_cleanup(){
    if [[ -n ${cold_server:-} ]]; then
        kill "$cold_server" 2>/dev/null || true
        wait "$cold_server" || true
    fi
}
