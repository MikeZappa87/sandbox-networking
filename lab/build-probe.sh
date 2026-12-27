#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
cd -P "${1:?containerd checkout required}"
grep -q 'type sandboxLifecycle interface' cmd/containerd-shim-sandboxed-runc-v2/sandbox/service.go || {
    echo 'Apply the matching containerd-shim.patch before building the adapter' >&2
    exit 1
}
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
python3 - "$tmp" "$root" <<'PY'
from pathlib import Path
import sys,json
tmp,root=map(Path,sys.argv[1:])
dest=Path("cmd/containerd-shim-sandboxed-runc-v2/network_adapter_linux.go").resolve()
(tmp/"overlay.json").write_text(json.dumps({"Replace":{str(dest):str(root/"lab/probe.go.txt")}}))
PY
out="$root/bin/containerd-shim-netprobe-v2"
GOOS=linux CGO_ENABLED=0 go build -overlay "$tmp/overlay.json" -o "$out" ./cmd/containerd-shim-sandboxed-runc-v2
cp "$root/kubernetes/shim.json" "$out.json"
