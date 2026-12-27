# Kata networking experiment

The Linux controller and the VM experiment exercise different runtime paths.
The controller manages native sandbox records. This experiment runs one task
through the Kata Go task shim. It tests the boundary between an external
provider and the VM, without modifying Kata or containerd.

## Test environment

* Linux ARM64 in Lima with nested KVM, QEMU and the tcfilter network model
* [Kata Go static 4.5.0 ARM64](https://github.com/kata-containers/kata-containers/releases/tag/4.5.0)
  at commit 9320643bebdd1a668e3924dca2763521047f418c
* Verified archive SHA-256 c1444cba55d839b5e6d0f1ef497e7b619d1e6d1bc0ee92c3eaaeaebd6a3fd968
* Guest kernel 6.18.62, BusyBox HTTP client and isolated local HTTP services

## Results

| Operation | Observed behavior |
| --- | --- |
| Provision build before starting Kata | Guest received 192.0.2.2/30 and fetched the build response |
| Start without an endpoint and immediately attach build | Kata logged hotplug=true and configured the guest. HTTP succeeded |
| Add data once build is present | Host had 198.51.100.2/30. Guest still showed only loopback and build. HTTP to the data service failed |
| Remove the build peer from its service bridge and rejoin it | HTTP stopped and resumed in the same task |
| Delete the host build veth after hot-add | HTTP failed. The guest still reported build and 192.0.2.2/30 |

One repeated run stalled during an offline request and required termination
of that lab VM process and shim. The final late run passed with explicit
timeouts around guest exec and wget. Kata reported a cleanup warning when
the disconnected shim's state directory had already disappeared. The
lab checked task traffic, not production cleanup guarantees.

The provider's local ready bit cannot establish guest readiness. Use a
guest-side probe. An early endpoint scan is insufficient for a general
runtime API because attachment timing and existing interfaces matter.

## Runtime boundary

The [Go shim start path](https://github.com/kata-containers/kata-containers/blob/9320643bebdd1a668e3924dca2763521047f418c/src/runtime/pkg/containerd-shim-v2/start.go#L49-L60)
starts an asynchronous scan. [RescanNetwork](https://github.com/kata-containers/kata-containers/blob/9320643bebdd1a668e3924dca2763521047f418c/src/runtime/virtcontainers/sandbox.go#L329-L375)
returns if endpoints exist and otherwise polls for up to five seconds.
[AddInterface and RemoveInterface](https://github.com/kata-containers/kata-containers/blob/9320643bebdd1a668e3924dca2763521047f418c/src/runtime/virtcontainers/sandbox.go#L1252-L1308)
operate inside the runtime. AddInterface coordinates device addition and
agent configuration. [VethEndpoint.HotDetach](https://github.com/kata-containers/kata-containers/blob/9320643bebdd1a668e3924dca2763521047f418c/src/runtime/virtcontainers/veth_endpoint.go#L157-L180)
returns early when the runtime did not create the network namespace.
The [task service registration](https://github.com/kata-containers/kata-containers/blob/9320643bebdd1a668e3924dca2763521047f418c/src/runtime/pkg/containerd-shim-v2/service.go#L1235-L1240)
does not expose those methods as sandbox attachment RPCs.

For reversible access to a known service, provision the interface at startup
and manage connectivity on the host. For arbitrary device changes, first
prototype a runtime-side adapter with the Kata project. It needs explicit
device identity, guest configuration acknowledgment, and rollback for partial
operations. A new containerd RPC alone would not supply that implementation.
This experiment does not establish a need for a new containerd API.
