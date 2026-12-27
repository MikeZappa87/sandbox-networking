#!/usr/bin/env bash
# Copyright The containerd Authors
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
work=$(mktemp -d /run/snet.XXXXXXXX)
id=${work##*/}
export PATH="$PWD:$PATH"
dst=$id-dst
base=(./sandboxlab -address "$work/c.sock" -id "$id")
started=false
created=()
pids=()
tasks=()
ctr_lab() { ctr --address "$work/c.sock" --namespace sandboxnet "$@"; }
cleanup() {
    if declare -F cold_cleanup >/dev/null; then cold_cleanup; fi
    if declare -F cleanup_networks >/dev/null; then cleanup_networks; fi
    if [[ -n ${paused:-} ]]; then kill -CONT "$paused" || true; fi
    for task in "${tasks[@]}"; do
        ctr_lab tasks kill -s SIGKILL "$task" || true
        ctr_lab tasks rm -f "$task" || true
        ctr_lab containers rm "$task" || true
    done
    if $started; then "${base[@]}" delete || true; fi
    for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
    wait || true
    for ns in "${created[@]}"; do if [[ -e /run/netns/$ns ]]; then ip netns del "$ns"; fi; done
    rm -rf -- "$work"
}
trap cleanup EXIT
for ns in "$dst" "$id-build" "$id-data"; do
    ip netns add "$ns"
    created+=("$ns")
    ip -n "$ns" link set lo up
done
echo 'version = 3
disabled_plugins = ["io.containerd.grpc.v1.cri", "io.containerd.cri.v1.images", "io.containerd.cri.v1.runtime"]' > "$work/config"
./containerd --config "$work/config" --root "$work/root" --state "$work/state" --address "$work/c.sock" > "$work/log" 2>&1 &
pids+=("$!")
ready() {
    for _ in {1..100}; do
        if [[ -S $1 ]]; then return; fi
        sleep .05
    done
    tail "$work/log"
    return 1
}
ready "$work/c.sock"
startup=(sleep 120)
if [[ ${1:-} == cold || ${1:-} == extension ]]; then
    source "${COLD_SUITE:-../conformance/cold.sh}"
    sandbox_id=$id
    target="/run/netns/$dst"
    assert_no_workload(){ [[ -z $(ctr_lab containers list -q) ]]; }
    if [[ $1 == cold ]]; then
        ip netns del "$id-data"
        cold_prepare
    else
        for mode in stock missing; do
            probe=(./sandboxlab -address "$work/c.sock" -id "$id-$mode")
            if "${probe[@]}" -target "$target" -extension-probe "$mode" create >"$work/error" 2>&1; then exit 1; fi
            if [[ $mode == stock ]]; then
                grep -Fxq 'initial network plan unacknowledged ""' "$work/error" || { cat "$work/error"; exit 1; }
            else
                grep -q 'required network rejected' "$work/error" || { cat "$work/error"; exit 1; }
            fi
            "${probe[@]}" absent || { cat "$work/error"; exit 1; }
            assert_no_workload
            echo "PASS $mode blocked before StartSandbox"
        done
        [[ $(ip -n "$dst" -o link | wc -l) == 1 ]]
        echo "PASS only loopback before extension-driven create"
        base+=(-extension-probe supported)
    fi
    startup=(sh -c "$first_process")
fi
"${base[@]}" -target "/run/netns/$dst" create || { tail "$work/log"; exit 1; }
started=true
path=$("${base[@]}" path)
if [[ ${1:-} == lifecycle ]]; then
    # A pre-fix client is optional for the comparison run.
    if [[ -x ./sandboxlab-before ]]; then
        if ./sandboxlab-before "${base[@]:1}" probe-update >"$work/before" 2>&1; then exit 1; fi
        cat "$work/before"
        grep -q 'controller name can not be empty' "$work/before"
    fi
    if "${base[@]}" probe-update >"$work/after" 2>&1; then
        echo "shim accepted update"
    else
        cat "$work/after"
        grep -q 'does not implement UpdateSandbox' "$work/after"
    fi
fi
provider=(./sandboxctl -id "$id" -target "$path")
for name in one two; do
    root="$work/$name"
    mkdir -p "$root/bin"
    cp "$(command -v busybox)" "$root/bin"
    ctr_lab run --detach --rootfs --sandbox "$id" --with-ns "network:$path" "$root" "$id-$name" /bin/busybox "${startup[@]}"
    tasks+=("$id-$name")
    [[ $(cat "$work/state/io.containerd.runtime.v2.task/sandboxnet/$id-$name/sandbox") == "$id" ]]
done
if [[ ${1:-} == cold || ${1:-} == extension ]]; then
    for name in one two; do
        for _ in {1..100}; do [[ -e $work/$name/cold-ready ]] && break; sleep .05; done
        grep -qx ready "$work/$name/cold-ready"
    done
    echo "PASS containerd first processes verified both addresses and routes"
    exit 0
fi
running() { ctr_lab tasks list | awk '$3 == "RUNNING" {print $2}' | sort; }
before=$(running)
[[ $(wc -w <<<"$before") == 2 ]]
if [[ ${1:-} == conformance ]]; then
    source "${SUITE:-../conformance/linux.sh}"
    # Give the shared suite ownership of its service namespaces.
    ip netns del "$id-build"
    ip netns del "$id-data"
    created=("$dst")
    sandbox_id=$id
    address="$work/c.sock"
    manager_kind=containerd
    target=$path
    daemon_bin=./sandbox-networkd
    probe(){ ctr_lab tasks exec --exec-id "probe-$RANDOM" "${tasks[0]}" /bin/busybox timeout 4 /bin/busybox wget -qO- "$1"; }
    remove_sandbox(){
        [[ $(running) == "$before" ]]
        for task in "${tasks[@]}"; do
            ctr_lab tasks kill -s SIGKILL "$task"
            ctr_lab tasks rm -f "$task"
            ctr_lab containers rm "$task"
        done
        tasks=()
        "${base[@]}" delete
        started=false
    }
    exercise
    exit 0
fi
for n in build data; do
    mkdir "$work/$n"
    echo "$n" > "$work/$n/index.html"
    ip netns exec "$id-$n" busybox httpd -f -p 8080 -h "$work/$n" &
    pids+=("$!")
done
check() {
    local n=$1 expected=$2 addr=192.0.2.1 result task
    if [[ $n == data ]]; then addr=198.51.100.1; fi
    for task in "${tasks[@]}"; do
        # A broken exec path must not count as isolation.
        ctr_lab tasks exec --exec-id "alive-$RANDOM" "$task" /bin/busybox true
        if result=$(ctr_lab tasks exec --exec-id "probe-$RANDOM" "$task" /bin/busybox wget -T 2 -qO- "http://$addr:8080/"); then
            [[ $expected == up && $result == "$n" ]]
        else
            [[ $expected == down ]]
            ip -n "$dst" link show lo >/dev/null
            if ip -n "$dst" link show "$n" >/dev/null 2>&1; then return 1; fi
        fi
    done
    echo "$n $expected"
}
start_provider() {
    socket="$work/provider.sock"
    "${provider[@]}" -backend "$backend" -socket "$socket" serve &
    server=$!
    pids+=("$server")
    ready "$socket"
    cmd=(./sandboxctl -id "$id" -socket "$socket")
}
for scenario in local-direct grpc-direct local-bridge grpc-bridge; do
    mode=${scenario%-*}
    backend=${scenario#*-}
    cmd=("${provider[@]}" -backend "$backend")
    if [[ $mode == grpc ]]; then start_provider; fi
    "${cmd[@]}" capabilities
    # Simulate a name collision with an interface owned by another process.
    ip -n "$dst" link add build type dummy
    for action in attach detach; do
        if "${cmd[@]}" "$action" build 2>"$work/error"; then exit 1; fi
        grep -q 'foreign link' "$work/error"
        ip -n "$dst" link show build >/dev/null
    done
    ip -n "$dst" link del build
    check build down
    check data down
    "${cmd[@]}" attach build
    "${cmd[@]}" attach build
    check build up
    check data down
    "${cmd[@]}" attach data
    if [[ $mode == grpc ]]; then
        kill -KILL "$server"
        wait "$server" || true
        unset 'pids[-1]'
        rm -f "$socket"
        start_provider
    fi
    state=$("${cmd[@]}" list)
    echo "$state"
    [[ $(grep -c '"ready": *true' <<<"$state") == 2 ]]
    if "${cmd[@]}" attach unknown 2>/dev/null; then exit 1; fi
    check build up
    check data up
    if [[ $mode == grpc ]]; then
        ip -n "$dst" link del build
        check build down
        "${cmd[@]}" reconcile build data
        check build up
        check data up
    fi
    "${cmd[@]}" detach build
    "${cmd[@]}" detach build
    check build down
    check data up
    "${cmd[@]}" detach data
    check data down
    [[ $("${cmd[@]}" list) == '{}' ]]
    [[ $(running) == "$before" ]]
    if [[ $mode == grpc ]]; then
        kill "$server"
        wait "$server" || true
        unset 'pids[-1]'
        rm -f "$socket"
    fi
    echo "$scenario passed with PIDs $before"
done

if [[ ${1:-} == lifecycle ]]; then
    if "${provider[@]}" -backend direct attach build 2>"$work/error"; then exit 1; fi
    grep -q 'FailedPrecondition' "$work/error"
    # Preserve the existing service bridge and its address.
    backend=bridge
    start_provider
    "${cmd[@]}" reconcile build data
    check build up
    check data up
    if "${base[@]}" absent; then exit 1; fi
fi
if [[ ${1:-} == managed ]]; then
    daemon=(./sandbox-networkd -address "$work/c.sock" -namespace sandboxnet -id "$id")
    owner=$("${daemon[@]}" identity)
    socket="$work/managed.sock"
    start_managed(){
        "${provider[@]}" -backend bridge -owner "$owner" -socket "$socket" serve &
        server=$!
        pids+=("$server")
        ready "$socket"
    }
    start_managed
    cmd=(./sandboxctl -owner "$owner" -id "$id" -socket "$socket")
    if ./sandboxctl -owner stale -id "$id" -socket "$socket" attach data; then exit 1; fi
    flags=(-state "$work/controller.db" -interval 200ms -grace 800ms)
    monitor(){
        "${daemon[@]}" "${flags[@]}" -socket "$socket" -owner "$owner" "$@" &
        watcher=$!
        pids+=("$watcher")
    }
    wait_links(){
        for _ in {1..100}; do
            if ip -n "$dst" link show build &>/dev/null && ip -n "$dst" link show data &>/dev/null; then return; fi
            kill -0 "$watcher"
            sleep .1
        done
        return 1
    }
    monitor manage build data
    wait_links
    check build up
    check data up
    kill -KILL "$watcher"
    wait "$watcher" || true
    unset 'pids[-1]'
    ip -n "$dst" link del build
    monitor resume
    wait_links
    check build up
    kill -KILL "$server"
    wait "$server" || true
    unset 'pids[-2]'
    rm -f "$socket"
    ip -n "$dst" link del data
    start_managed
    wait_links
    check data up
    # Make the private daemon unreachable for longer than the deletion grace.
    kill -TERM "${pids[0]}"
    wait "${pids[0]}"
    unset 'pids[0]'
    sleep 2
    [[ $( "${cmd[@]}" list | grep -c '"ready": *true') == 2 ]]
    ./containerd --config "$work/config" --root "$work/root" --state "$work/state" --address "$work/c.sock" >> "$work/log" 2>&1 &
    pids[0]=$!
    ready "$work/c.sock"
    ctr_lab version
    ip -n "$dst" link del data
    wait_links
    [[ $(running) == "$before" ]]
    echo "containerd restart preserved tasks and reconciliation"
    check build up
    check data up
fi
for task in "${tasks[@]}"; do
    ctr_lab tasks kill -s SIGTERM "$task"
    ctr_lab tasks rm -f "$task"
    ctr_lab containers rm "$task"
done
tasks=()
if [[ ${1:-} == managed && ${2:-} == reuse ]]; then
    paused=$watcher
    kill -STOP "$watcher"
fi
"${base[@]}" delete
started=false
echo "sandbox deleted"
if [[ ${1:-} == managed && ${2:-} == reuse ]]; then
    ip netns add "$id-next"
    created+=("$id-next")
    "${base[@]}" -target "/run/netns/$id-next" create
    started=true
    [[ $("${daemon[@]}" identity) != "$owner" ]]
    ip -n "$dst" link del data
    kill -CONT "$watcher"
    paused=
    sleep 2
    kill -0 "$watcher"
    ip -n "$dst" link show build >/dev/null
    if ip -n "$dst" link show data &>/dev/null; then exit 1; fi
    if ip -n "$id-next" link show build &>/dev/null; then exit 1; fi
    echo "replacement sandbox preserved"
    "${base[@]}" delete
    started=false
fi
if [[ ${1:-} == managed ]]; then
    for _ in {1..100}; do
        kill -0 "$watcher" 2>/dev/null || break
        sleep .1
    done
    if kill -0 "$watcher" 2>/dev/null; then exit 1; fi
    wait "$watcher"
    [[ $("${cmd[@]}" list) == '{}' ]]
    echo "automatic cleanup passed"
fi

if [[ ${1:-} == lifecycle ]]; then
    # Only act on confirmed absence. The lab retains exclusive ownership
    # of its random ID, pinned namespace and provider until cleanup finishes.
    "${base[@]}" absent
    state=$("${cmd[@]}" list)
    [[ $(grep -c '"ready": *true' <<<"$state") == 2 ]]
    for network in build data; do
        ip -n "$dst" link show "$network" >/dev/null
        ip -n "$id-$network" link show port0 >/dev/null
    done
    echo "both veth pairs survived sandbox deletion"
    if [[ ${2:-} == release ]]; then
        ip netns del "$dst"
        created=("$id-build" "$id-data")
        state=$("${cmd[@]}" list)
        [[ $(grep -c '"ready": *true' <<<"$state") == 2 ]]
        echo "provider still pins the namespace after unmount"
        kill "$server"
        wait "$server" || true
        unset 'pids[-1]'
        for network in build data; do
            for _ in {1..100}; do
                if ! ip -n "$id-$network" link show port0 >/dev/null 2>&1; then break; fi
                sleep .05
            done
            ip -n "$id-$network" link show br0 >/dev/null
            if ip -n "$id-$network" link show port0 >/dev/null 2>&1; then exit 1; fi
        done
        echo "kernel removed both peer links after last namespace reference closed"
        exit 0
    fi
    "${cmd[@]}" reconcile --none
    [[ $("${cmd[@]}" list) == '{}' ]]
    for network in build data; do
        ip -n "$dst" link show lo >/dev/null
        ip -n "$id-$network" link show lo >/dev/null
        if ip -n "$dst" link show "$network" >/dev/null 2>&1; then exit 1; fi
        if ip -n "$id-$network" link show port0 >/dev/null 2>&1; then exit 1; fi
    done
    echo "external reconciliation removed both veth pairs"
fi
