#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Source in a disposable lab. probe URL executes HTTP inside the workload.
# remove_sandbox deletes the workload through its owner, never through the provider.
exercise(){
    local owner socket n caps field
    local -a manager client
    manager=("$daemon_bin" -manager "$manager_kind" -namespace sandboxnet -address "$address" -id "$sandbox_id")
    "${manager[@]}" list |grep -Fx "$sandbox_id"
    owner=$("${manager[@]}" identity)
    socket="$work/provider.sock"
    for n in build data; do
        ip netns add "$sandbox_id-$n"
        net_names+=("$sandbox_id-$n")
        ip -n "$sandbox_id-$n" link set lo up
        mkdir "$work/http-$n"
        echo "$n" > "$work/http-$n/index.html"
        ip netns exec "$sandbox_id-$n" busybox httpd -f -p 8080 -h "$work/http-$n" &
        net_pids+=("$!")
    done
    ./sandboxctl -id "$sandbox_id" -target "$target" -owner "$owner" -socket "$socket" serve &
    net_pids+=("$!")
    for _ in {1..100}; do [[ -S $socket ]] && break; sleep .05; done
    client=(./sandboxctl -socket "$socket" -owner "$owner" -id "$sandbox_id")
    caps=$("${client[@]}" capabilities)
    for field in dynamicAttach dynamicDetach multipleNetworks; do
        if ! grep -q "\"$field\": *true" <<<"$caps"; then
            echo "UNSUPPORTED $field" >&2
            exit 77
        fi
    done
    [[ $("${client[@]}" list) == '{}' ]]
    "${client[@]}" attach build
    "${client[@]}" attach build
    [[ $(probe http://192.0.2.1:8080/) == build ]]
    "${client[@]}" attach data
    [[ $(probe http://198.51.100.1:8080/) == data ]]
    "${client[@]}" detach build
    "${client[@]}" detach build
    if probe http://192.0.2.1:8080/; then return 1; fi
    [[ $(probe http://198.51.100.1:8080/) == data ]]
    [[ $("${manager[@]}" identity) == "$owner" ]]
    "${manager[@]}" -socket "$socket" -state "$work/intent.db" -owner "$owner" -interval 200ms -grace 1s manage build data &
    watcher=$!
    net_pids+=("$watcher")
    for _ in {1..100}; do
        if "${client[@]}" inspect build | grep -q '"ready": *true'; then break; fi
        sleep .1
    done
    [[ $(probe http://192.0.2.1:8080/) == build ]]
    remove_sandbox
    for _ in {1..100}; do kill -0 "$watcher" 2>/dev/null || break; sleep .1; done
    if kill -0 "$watcher" 2>/dev/null; then return 1; fi
    wait "$watcher"
    unset 'net_pids[-1]'
    [[ $("${client[@]}" list) == '{}' ]]
    for n in build data; do
        ip -n "$sandbox_id-$n" link show lo >/dev/null
        if ip -n "$sandbox_id-$n" link show port0 &>/dev/null; then return 1; fi
    done
    echo "PASS $manager_kind discovery, independent networks, HTTP, repair and cleanup"
}
net_pids=()
net_names=()
cleanup_networks(){
    local pid ns
    for pid in "${net_pids[@]}"; do kill "$pid" 2>/dev/null || true; wait "$pid" || true; done
    for ns in "${net_names[@]}"; do ip netns del "$ns"; done
}
