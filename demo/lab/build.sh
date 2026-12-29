#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
checkout=$(cd "${1:?provide a containerd checkout}" && pwd)
export GOOS=linux CGO_ENABLED=0
cd "$root"
mkdir -p bin
go build -o bin/sandboxnet-node ./cmd/sandboxnet-node
go build -o bin/sandboxctl ./cmd/sandboxctl
go build -o bin/sandbox-networkd ./cmd/sandbox-networkd
go build -tags nocontainerd -o bin/cri-networkd ./cmd/sandbox-networkd
cd "$checkout"
for binary in containerd containerd-sandbox-init ctr containerd-shim-runc-v2 containerd-shim-sandboxed-runc-v2; do
    go build -o "$root/bin/$binary" "./cmd/$binary"
done
go build -o "$root/bin/sandboxlab" "$root/demo/lab/main_linux.go"
