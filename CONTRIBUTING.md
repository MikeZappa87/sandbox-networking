# Contributing to sandbox-networking

Read [the problem statement](docs/PROBLEM.md) and [the contracts](spec/README.md)
to see how the launcher, provider and runtime share responsibility for a
sandbox. Keep runtime-specific behavior in adapters. Document any change to
startup ordering, ownership, retry behavior or teardown.

## Build and test

Use the Go version in [go.mod](go.mod) or newer. From the repository root run

```sh
go test -race ./...
GOOS=linux CGO_ENABLED=0 go vet ./...
GOOS=linux CGO_ENABLED=0 go build -o bin/ ./cmd/...
```

Run the tests on Linux to include Linux-only packages. Cross-compilation
checks the build but does not execute those tests. Format changed Go files
with gofmt and check the staged diff with `git diff --cached --check`.

Keep protocol sources and CRD schemas in [spec/](spec/). The shim files
mirror the proposed containerd API. Keep deployment examples and the
reference node implementation in [demo/](demo/). Generated Go files
stay in [api/](api/) to preserve SDK import paths.

For protocol changes, install Buf,
protoc-gen-go and protoc-gen-go-grpc on PATH, then regenerate from the root.

```sh
buf format -w spec/network.proto
buf generate spec/network.proto --template spec/buf.gen.yaml
buf generate spec/shim --template spec/buf.shim.gen.yaml
```

Include the generated Go files with the schema change. Keep local binaries
and runtime state out of commits.

## Integration tests

Use a disposable Linux node for privileged tests. The labs create network
namespaces and run local binaries as root. Review the scripts first.

- Follow [the conformance guide](conformance/README.md) for startup,
  attachment, repair and cleanup tests.
- Follow [the RuntimeClass guide](demo/kubernetes/NODE.md) for the dedicated
  containerd shim and external node provider. The local CRI lab uses
  Kubernetes API fixtures. Report live cluster results separately.
- Check [the containerd proposal](docs/CONTAINERD.md) for the matching upstream
  base and shim patch before changing the integration.

## Pull requests

Describe the workload problem, the behavior that changed and how you
verified it. Add regression coverage for the failure path. For example,
if a required network is unavailable, check whether the workload started
and which resources remained after cleanup.

Include the commands you ran, runtime versions, skipped tests and known
limitations. For VM-backed runtimes distinguish host-side link checks from
guest-visible connectivity. Share relevant logs with credentials removed.
