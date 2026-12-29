#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Run from bin on a disposable Linux node.
set -euo pipefail
source "${COLD_SUITE:-../conformance/cold.sh}"
export PATH="$PWD:$PATH"
work=/run/sandbox-networking
mkdir -m700 "$work"
cri(){ crictl --config "$work/crictl.yaml" --runtime-endpoint "unix://$work/c.sock" "$@"; }
cleanup(){
    if [[ -n ${pod:-} ]]; then cri stopp "$pod" || true; cri rmp "$pod" || true; fi
    for pid in ${provider:-} ${one:-} ${two:-} ${api:-} ${daemon:-}; do kill "$pid" || true; done
    wait || true
    if [[ -e $work/events ]]; then cat "$work/events"; fi
    if [[ $rc != 0 && -e $work/log ]]; then tail -6 "$work/log"; fi
    if ! findmnt -rn -o TARGET | grep "^$work/"; then rm -rf -- "$work"; fi
}
trap 'rc=$?; cleanup' EXIT
echo '{}' > "$work/crictl.yaml"
mkdir -p "$work"/{fs/bin,logs,cni,fixtures}
cp /usr/bin/busybox "$work/fs/bin"
ln -s busybox "$work/fs/bin/sh"
printf '#!/bin/sh\nexec /bin/busybox sleep 600\n' > "$work/fs/pause"
chmod +x "$work/fs/pause"
tar -C "$work/fs" -cf "$work/fs.tar" .
image=localhost/snet:lab
podman_lab(){ podman --storage-driver=vfs --root "$work/images" --runroot "$work/run" "$@"; }
podman_lab import --change 'ENTRYPOINT ["/pause"]' "$work/fs.tar" "$image"
podman_lab save --format docker-archive -o "$work/image.tar" "$image"
endpoint="$work/state/sandbox-providers/sandboxnet.sock"
registry="$work/state/sandbox-registration/registration.sock"
selection='sandbox_provider="sandboxnet"'
if [[ ${STATIC_PROVIDER:-0} == 1 ]]; then
    registry=
    selection="sandbox_provider_socket=\"$endpoint\""
fi
cat > "$work/config" <<CFG
version = 3
[plugins.'io.containerd.cri.v1.images'.pinned_images]
sandbox = "$image"
[plugins.'io.containerd.cri.v1.runtime'.cni]
conf_dir = "$work/cni"
[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.sandboxnet]
runtime_type="io.containerd.runc.v2"
pod_annotations=["networking.sandbox.io/profile"]
runtime_path="$PWD/containerd-shim-sandboxed-runc-v2"
$selection
sandboxer="shim"
disable_pause_image_pull=true
[plugins.'io.containerd.nri.v1.nri']
disable = true
CFG
start_daemon(){
./containerd --config "$work/config" --root "$work/root" --state "$work/state" --address "$work/c.sock" >"$work/log" 2>&1 &
daemon=$!
for _ in {1..100}; do [[ -S $work/c.sock ]] && break; sleep .1; done
}
start_daemon
ctr --address "$work/c.sock" -n k8s.io images import --local "$work/image.tar"
cat > "$work/pod.json" <<JSON
{"metadata":{"name":"agent","namespace":"sandboxnet","uid":"lab-uid"},"annotations":{"networking.sandbox.io/profile":"restricted-agent"},"pod_network":1,"linux":{},"log_directory":"$work/logs"}
JSON
jq '.pod_network=0' "$work/pod.json" > "$work/ordinary.json"
if cri runp --runtime sandboxnet "$work/ordinary.json" >"$work/error" 2>&1; then exit 1; fi
grep -q 'network-isolated pod' "$work/error"
echo "PASS provider handler rejected ordinary Pod before CNI"
runpod(){ cri runp --runtime sandboxnet "$work/pod.json"; }
if runpod >"$work/error" 2>&1; then exit 1; fi

if [[ -n $registry ]]; then
    grep -q 'not registered' "$work/error" || { cat "$work/error"; exit 1; }
else
    grep -q 'sandbox provider prepare' "$work/error"
fi
echo "PASS no provider blocked RunPodSandbox"
task_config(){
    jq -n --arg name "$1" --arg image "$image" --arg script "$first_process" '{metadata:{name:$name},image:{image:$image},command:["/bin/sh","-c",$script],linux:{},log_path:($name+".log")}' > "$work/task.json"
}
create(){ cri create "$pod" "$work/task.json" "$work/pod.json"; }
# client-go reads real HTTP responses from a loopback-only fixture.
python3 - "$work" <<'PYTHON' &
import http.server, json, sys, pathlib
root=pathlib.Path(sys.argv[1])
class Fixture(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == '/api/v1/namespaces/sandboxnet/pods/agent':
            obj={"metadata":{"name":"agent","namespace":"sandboxnet","uid":"lab-uid","annotations":{"networking.sandbox.io/profile":"restricted-agent"}},"spec":{"podNetwork":"Isolated","runtimeClassName":"workload-lab"}}
        elif self.path == '/apis/networking.sandbox.io/v1alpha1/namespaces/sandboxnet/networkprofiles/restricted-agent':
            obj={"metadata":{"name":"restricted-agent","namespace":"sandboxnet"},"spec":{"attachments":[{"name":"primary","networkRef":"workload-uplink","interfaceName":"eth0","role":"primary"},{"name":"storage","networkRef":"storage-private","interfaceName":"net1","role":"secondary"}]}}
        elif self.path in ['/apis/networking.sandbox.io/v1alpha1/namespaces/sandboxnet/networks/'+n for n in ('workload-uplink','storage-private')]:
            name=self.path.split('/')[-1]
            provider,subnet=('one','192.0.2') if name=='workload-uplink' else ('two','198.51.100')
            obj={"metadata":{"name":name,"namespace":"sandboxnet"},"spec":{"provider":provider,"config":{"address":subnet+".2/30","gateway":subnet+".1/30"}}}
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps(obj).encode())
server=http.server.HTTPServer(('127.0.0.1',0),Fixture)
(root/'port').write_text(str(server.server_port))
server.serve_forever()
PYTHON
api=$!
for _ in {1..100}; do [[ -s $work/port ]] && break; sleep .05; done
cat > "$work/kubeconfig" <<CFG
apiVersion: v1
kind: Config
clusters:
- name: lab
  cluster:
    server: http://127.0.0.1:$(cat "$work/port")
contexts:
- name: lab
  context:
    cluster: lab
    user: lab
current-context: lab
users:
- name: lab
  user: {}
CFG
export KUBECONFIG="$work/kubeconfig"
cat > "$work/router.json" <<CFG
{"socket":"$endpoint","registrationSocket":"$registry","stateDir":"$work/router","rollbackTimeout":"3s",
"pins":{"/var/run/netns":"/run/netns","/run/netns":"/run/netns"},"runtimeClasses":["workload-lab"],"profiles":["sandboxnet/restricted-agent"],
"providers":{"one":"$work/one.sock","two":"$work/two.sock"}}
CFG
backend(){
    cat > "$work/$1.json" <<CFG
{"socket":"$work/$1.sock","stateDir":"$work/$1","rollbackTimeout":"3s",
"pins":{"/var/run/netns":"/run/netns","/run/netns":"/run/netns"},"backend":"direct","peer":"uplink",
"networkRefs":["sandboxnet/$2"]}
CFG
    ./sandboxnet-node serve "$work/$1.json" >>"$work/events" 2>&1 &
    backend_pid=$!
    for _ in {1..100}; do [[ -S $work/$1.sock ]] && break; sleep .05; done
}
registrations(){ grep -c 'registered sandbox provider sandboxnet' "$work/events" || true; }
await_registration(){
    for _ in {1..200}; do
        if (( $(registrations) > $1 )); then return; fi
        sleep .05
    done
    cat "$work/events"; exit 1
}
start_provider(){
    touch "$work/events"
    local count=$(registrations)
    ./sandboxnet-node serve "$work/router.json" >>"$work/events" 2>&1 &
    provider=$!
    if [[ -n $registry ]]; then
        await_registration "$count"
    else
        for _ in {1..100}; do [[ -S $endpoint ]] && break; sleep .05; done
    fi
    sleep .1
}
start_provider
if [[ -n $registry ]]; then
    before=$(registrations)
    kill "$daemon"; wait "$daemon" || true
    start_daemon
    await_registration "$before"
    echo "PASS provider re-registered after containerd restart"
fi
backend one workload-uplink
one=$backend_pid
backend two wrong
two=$backend_pid
if runpod >"$work/error" 2>&1; then exit 1; fi
grep -q 'unsupported network or interface' "$work/error" || { cat "$work/error"; exit 1; }
failed=$(awk '/prepared .*eth0/{print $4;exit}' "$work/events")
[[ -n $failed && ! -e /run/netns/$failed-eth0 && ! -e $work/one/$failed.json ]]
echo "PASS second provider rejection rolled back the first"
kill "$two"; wait "$two" || true
backend two storage-private
two=$backend_pid
first_process=${first_process//build/eth0}
first_process=${first_process//data/net1}
probe='/bin/busybox ip route get 203.0.113.1 | /bin/busybox grep -F "via 192.0.2.1 dev eth0 "'
first_process=${first_process/echo ready/"$probe"$'\n'echo ready}
jq '.metadata.uid="stale"' "$work/pod.json" >"$work/stale.json"
if cri runp --runtime sandboxnet "$work/stale.json" >"$work/error" 2>&1; then exit 1; fi
grep -q 'sandbox provider prepare' "$work/error"
echo "PASS stale Pod UID blocked creation"
pod=$(runpod)
grep -q "prepared $pod" "$work/events"
echo "PASS both links prepared before RunPodSandbox returned"
for name in one two; do
    task_config "$name"
    task=$(create)
    cri start "$task"
    for _ in {1..50}; do
        if cri exec --sync "$task" /bin/busybox grep -qx ready /cold-ready; then break; fi
        sleep .1
    done
    cri exec --sync "$task" /bin/busybox grep -qx ready /cold-ready
    echo "PASS $name verified both networks"
done

kill "$provider"
wait "$provider" || true
provider=
cri stopp "$pod" >"$work/error" 2>&1 || grep -q 'sandbox provider release' "$work/error"
cri inspectp "$pod" | jq -e '.status.state=="SANDBOX_NOTREADY"' >/dev/null
if cri rmp "$pod" >"$work/error" 2>&1; then exit 1; fi
grep -q 'sandbox provider release' "$work/error" || { cat "$work/error"; exit 1; }
echo "PASS sandbox stopped while removal reported unavailable provider"
start_provider
cri stopp "$pod"
cri rmp "$pod"
grep -q "released $pod" "$work/events"
[[ ! -e /run/netns/$pod-eth0 && ! -e /run/netns/$pod-net1 ]]
for dir in one two router; do [[ ! -e $work/$dir/$pod.json ]]; done
pod=
echo "PASS automatic provider cleanup"

# Crash only the lab shim for a fresh sandbox with no running tasks.
for outage in no yes; do
pod=$(runpod)
shim_pid=$(python3 - "$PWD/containerd-shim-sandboxed-runc-v2" "$pod" <<'PY'
import pathlib,sys
matches=[]
for p in pathlib.Path('/proc').glob('[0-9]*'):
    try:
        if (p/'exe').resolve()==pathlib.Path(sys.argv[1]).resolve() and sys.argv[2].encode() in (p/'cmdline').read_bytes().split(b'\0'):
            matches.append(p.name)
    except (FileNotFoundError,PermissionError,ProcessLookupError):
        pass
assert len(matches)==1,matches
print(matches[0])
PY
)
[[ -f $work/router/$pod.json ]]
if [[ $outage == yes ]]; then
    kill "$provider"
    wait "$provider" || true
    provider=
fi
kill -KILL "$shim_pid"
if [[ $outage == yes ]]; then
    for _ in {1..100}; do
        if cri inspectp "$pod" 2>/dev/null | jq -e '.status.state=="SANDBOX_NOTREADY"' >/dev/null; then break; fi
        sleep .1
    done
    [[ -f $work/router/$pod.json ]]
    cri stopp "$pod"
    start_provider
fi
for _ in {1..100}; do [[ ! -e $work/router/$pod.json ]] && break; sleep .1; done
for dir in one two router; do [[ ! -e $work/$dir/$pod.json ]]; done
[[ ! -e /run/netns/$pod-eth0 && ! -e /run/netns/$pod-net1 ]]
echo "PASS shim crash released leases and peers (router outage=$outage)"
cri stopp "$pod"
cri rmp "$pod"
pod=
done
