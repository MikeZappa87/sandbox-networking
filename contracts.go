// SPDX-License-Identifier: Apache-2.0
package sandboxnet

import "context"

// Sandbox identifies an incarnation within a manager's configured scope.
// Absent requires positive evidence. A failed lookup must return an error.
type Sandbox struct {
	ID, Owner, Controller string
	Ready, Absent         bool
}

// SandboxManager owns discovery, never network provisioning. Watch sends
// coalescible hints. Periodic Get remains authoritative.
type SandboxManager interface {
	Get(context.Context, Sandbox) (Sandbox, error)
	List(context.Context) ([]string, error)
	Watch(context.Context, chan<- struct{})
	Close() error
}

type Endpoint struct {
	Ready                           bool
	Network, Address, Gateway, Kind string
}
type Capabilities struct {
	InitialAttachment, DynamicAttach, DynamicDetach, MultipleNetworks bool
	EndpointKinds                                                     []string
}

// NetworkProvider owns allocation. Release must tolerate repeated calls.
type NetworkProvider interface {
	Provision(context.Context, Sandbox, string) (Endpoint, error)
	Release(context.Context, Sandbox, string) error
}

// RuntimeAttacher consumes a provisioned endpoint. Detach must be confirmed
// before releasing an allocation. List reports runtime-local observations.
type RuntimeAttacher interface {
	Capabilities(context.Context) (Capabilities, error)
	Attach(context.Context, Sandbox, Endpoint) error
	Detach(context.Context, Sandbox, string) error
	List(context.Context, Sandbox) ([]Endpoint, error)
}

// InitialAttacher is optional. PrepareEndpoint may wait for dependencies.
// VerifyEndpoint checks the entire endpoint plan without changing it.
// Detach must support startup rollback even when live detach is unsupported.
type InitialAttacher interface {
	PrepareEndpoint(context.Context, Sandbox, Endpoint) error
	VerifyEndpoint(context.Context, Sandbox, Endpoint) error
}
