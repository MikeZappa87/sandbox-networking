#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
cd -P "${1:?containerd checkout required}"
grep -q 'prepareProvider(ctx,' cmd/containerd-shim-sandboxed-runc-v2/sandbox/service.go || {
    echo 'Apply the matching demo/containerd-shim.patch before building the adapter' >&2
    exit 1
}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
python3 - "$tmp" "$root" <<'PY'
from pathlib import Path
import sys,json
tmp,root=map(Path,sys.argv[1:])
dest=Path("cmd/containerd-shim-sandboxed-runc-v2/network_adapter_linux.go").resolve()
# Preserve the original native experiment outside the stock shim.
service=dest.parent/"sandbox/service.go"
stock=service.read_text()
needle="return NewService(ss.(shutdown.Service)), nil"
if needle not in stock:
    raise SystemExit("unexpected sandbox service version")
native=stock.replace(needle, """
            svc := NewService(ss.(shutdown.Service))
            hook, err := ic.GetByID(plugins.InternalPlugin, "sandbox-lifecycle")
            if err != nil { return nil, err }
            svc.native = hook.(nativeProbe)
            return svc, nil""")
# The old native experiment acknowledges its opaque request ID through
# status. Keep that behavior confined to the overlay.
def inject(marker, text):
    global native
    if native.count(marker) != 1:
        raise SystemExit("unexpected sandbox service marker: " + marker)
    native=native.replace(marker,text+marker)

inject("type Service struct {", """type nativeProbe interface {
    PrepareSandbox(context.Context, *api.CreateSandboxRequest) (map[string]string, error)
}
""")
native=native.replace("type Service struct {","type Service struct {\n native nativeProbe")
native=native.replace("type instance struct {","type instance struct {\n nativeInfo map[string]string")
inject("s.sandbox = inst", """if r.GetSandbox().GetExtensions()[providerKey] == nil {
    s.mu.Unlock()
    inst.nativeInfo, err = s.native.PrepareSandbox(ctx,r)
    s.mu.Lock()
    if err != nil { return nil, errgrpc.ToGRPC(err) }
}
""")
inject("for _, kv := range [][2]string{", """for k,v := range inst.nativeInfo {resp.Info[k]=v}
""")
(tmp/"service.go").write_text(native)
(tmp/"overlay.json").write_text(json.dumps({"Replace":{str(service):str(tmp/"service.go"),str(dest):str(root/"demo/lab/probe.go.txt")}}))
PY
out="$root/bin/containerd-shim-netprobe-v2"
GOOS=linux CGO_ENABLED=0 go build -overlay "$tmp/overlay.json" -o "$out" ./cmd/containerd-shim-sandboxed-runc-v2
cp "$root/demo/kubernetes/shim.json" "$out.json"
