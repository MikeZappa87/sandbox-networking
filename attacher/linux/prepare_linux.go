// SPDX-License-Identifier: Apache-2.0
package linux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	sn "github.com/MikeZappa87/sandbox-networking"
	nl "github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

// PrepareEndpoint waits for a late service namespace only during startup.
func (p *Attacher) PrepareEndpoint(ctx context.Context, s sn.Sandbox, ep sn.Endpoint) error {
	if err := validate(s, ep.Network); err != nil {
		return err
	}
	for {
		ns, err := netns.GetFromName(s.ID + "-" + ep.Network)
		if err == nil {
			ns.Close()
			return p.Attach(ctx, s, ep)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// VerifyEndpoint checks the owned link, exact prefix and selected connected route.
// This verifies namespace configuration only, never guest or application readiness.
func (p *Attacher) VerifyEndpoint(ctx context.Context, s sn.Sandbox, ep sn.Endpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(s, ep.Network); err != nil {
		return err
	}
	h, err := nl.NewHandleAt(p.Target)
	if err != nil {
		return err
	}
	defer h.Close()
	l, err := find(h, ep.Network, alias(s, ep.Network))
	if err != nil {
		return err
	}
	if l == nil || l.Attrs().Flags&net.FlagUp == 0 {
		return errors.New("required link absent or down")
	}
	want, err := nl.ParseAddr(ep.Address)
	if err != nil {
		return err
	}
	addresses, err := h.AddrList(l, nl.FAMILY_V4)
	if err != nil {
		return err
	}
	found := false
	for _, a := range addresses {
		if a.Equal(*want) {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("missing address %s", ep.Address)
	}
	peer, err := nl.ParseAddr(ep.Gateway)
	if err != nil {
		return err
	}
	routes, err := h.RouteGet(peer.IP)
	if err != nil {
		return err
	}
	for _, route := range routes {
		if route.LinkIndex == l.Attrs().Index && route.Src.Equal(want.IP) && len(route.Gw) == 0 {
			return nil
		}
	}
	return fmt.Errorf("no direct route to %s through %s", ep.Gateway, ep.Network)
}
