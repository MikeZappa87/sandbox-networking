// SPDX-License-Identifier: Apache-2.0
// Package static assigns one fixed address per dedicated service namespace.
package static

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"

	sn "github.com/MikeZappa87/sandbox-networking"
)

type Provider struct {
	Kind     string
	Networks map[string]sn.Endpoint
}

// Validate checks both ends of each reference veth pair.
func Validate(networks map[string]sn.Endpoint) error {
	if len(networks) == 0 {
		return errors.New("empty static network set")
	}
	valid := regexp.MustCompile("^[a-z][a-z0-9-]{0,14}$")
	for name, ep := range networks {
		a, e := netip.ParsePrefix(ep.Address)
		g, f := netip.ParsePrefix(ep.Gateway)
		if !valid.MatchString(name) || name == "lo" || e != nil || f != nil || !a.Addr().Is4() || a.Masked() != g.Masked() || a.Addr() == g.Addr() {
			return fmt.Errorf("invalid static network %q", name)
		}
	}
	return nil
}

func (p Provider) Provision(ctx context.Context, _ sn.Sandbox, n string) (sn.Endpoint, error) {
	ep, ok := p.Networks[n]
	if !ok {
		return sn.Endpoint{}, errors.New("unknown network")
	}
	ep.Network = n
	ep.Kind = p.Kind
	return ep, ctx.Err()
}

// Release is a no-op because no shared address pool is used.
func (Provider) Release(ctx context.Context, _ sn.Sandbox, _ string) error { return ctx.Err() }
