/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

// Package linux consumes veth endpoint plans in caller-owned namespaces.
package linux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"

	nl "github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sn "github.com/MikeZappa87/sandbox-networking"
)

// Attacher borrows Target. The caller owns the handle and serializes mutations.
type Attacher struct {
	Target       netns.NsHandle
	Bridge, Peer string
}

func (p *Attacher) Capabilities(context.Context) (sn.Capabilities, error) {
	return sn.Capabilities{InitialAttachment: true, DynamicAttach: true, DynamicDetach: true, MultipleNetworks: true, EndpointKinds: []string{"bridge", "direct"}}, nil
}

func alias(s sn.Sandbox, n string) string { return "sandboxnet:" + s.ID + ":" + n }

func validate(s sn.Sandbox, n string) error {
	if s.ID == "" || filepath.Base(s.ID) != s.ID || s.ID == "." || s.ID == ".." || strings.Contains(s.ID, ":") || n == "" || len(n) > 15 || strings.ContainsAny(n, "/:") || n == "." || n == ".." {
		return errors.New("invalid sandbox or link name")
	}
	return nil
}

func (p *Attacher) Attach(ctx context.Context, s sn.Sandbox, ep sn.Endpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(s, ep.Network); err != nil {
		return err
	}
	if ep.Kind != "bridge" && ep.Kind != "direct" {
		return status.Error(codes.Unimplemented, "unsupported endpoint kind")
	}
	h, e := nl.NewHandleAt(p.Target)
	if e != nil {
		return e
	}
	defer h.Close()
	tag := alias(s, ep.Network)
	l, e := find(h, ep.Network, tag)
	if e != nil {
		return e
	}
	return p.connect(h, l, s.ID, ep.Network, tag, ep)
}

func (p *Attacher) Detach(ctx context.Context, s sn.Sandbox, n string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(s, n); err != nil {
		return err
	}
	h, e := nl.NewHandleAt(p.Target)
	if e != nil {
		return e
	}
	defer h.Close()
	l, e := find(h, n, alias(s, n))
	if e != nil || l == nil {
		return e
	}
	return h.LinkDel(l)
}

func (p *Attacher) List(ctx context.Context, s sn.Sandbox) ([]sn.Endpoint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, e := nl.NewHandleAt(p.Target)
	if e != nil {
		return nil, e
	}
	defer h.Close()
	links, e := h.LinkList()
	if e != nil {
		return nil, e
	}
	var result []sn.Endpoint
	for _, l := range links {
		n := l.Attrs().Name
		if l.Type() != "veth" || l.Attrs().Alias != alias(s, n) {
			continue
		}
		a, e := h.AddrList(l, nl.FAMILY_V4)
		if e != nil {
			return nil, e
		}
		ep := sn.Endpoint{Network: n}
		if len(a) > 0 {
			ep.Address = a[0].IP.String()
			ep.Ready = l.Attrs().Flags&net.FlagUp != 0
		}
		result = append(result, ep)
	}
	return result, nil
}

func find(h *nl.Handle, name, alias string) (nl.Link, error) {
	l, e := h.LinkByName(name)
	var absent nl.LinkNotFoundError
	if errors.As(e, &absent) {
		return nil, nil
	}
	if e == nil && (l.Type() != "veth" || l.Attrs().Alias != alias) {
		return nil, status.Errorf(codes.AlreadyExists, "foreign link %q %q wanted %q", l.Type(), l.Attrs().Alias, alias)
	}
	return l, e
}

func configure(h *nl.Handle, l nl.Link, cidr string) error {
	addr, e := nl.ParseAddr(cidr)
	if e != nil {
		return e
	}
	if e = h.AddrReplace(l, addr); e != nil {
		return e
	}
	return h.LinkSetUp(l)
}

func (p *Attacher) connect(h *nl.Handle, l nl.Link, id, n, alias string, ep sn.Endpoint) (err error) {
	bridge, portName := p.Bridge, p.Peer
	if bridge == "" {
		bridge = "br0"
	}
	if portName == "" {
		portName = "port0"
	}
	ns, e := netns.GetFromName(id + "-" + n)
	if e != nil {
		return e
	}
	defer ns.Close()
	if ns.Equal(p.Target) {
		return errors.New("identical network namespaces")
	}
	peer, e := nl.NewHandleAt(ns)
	if e != nil {
		return e
	}
	defer peer.Close()
	// The bridge keeps its service address across detaches. Putting that
	// address on a direct port too would leave conflicting connected routes.
	if ep.Kind != "bridge" {
		_, err := peer.LinkByName(bridge)
		var missing nl.LinkNotFoundError
		if err == nil {
			return status.Error(codes.FailedPrecondition, "direct backend requires a service namespace without a service bridge")
		}
		if !errors.As(err, &missing) {
			return err
		}
	}
	if l == nil {
		v := nl.NewVeth(nl.LinkAttrs{Name: n, Alias: alias})
		v.PeerName = portName
		v.PeerNamespace = nl.NsFd(ns)
		if e = h.LinkAdd(v); e != nil {
			return e
		}
		created, lookupErr := h.LinkByName(n)
		if lookupErr != nil {
			return lookupErr
		}
		if e = h.LinkSetAlias(created, alias); e != nil {
			return errors.Join(e, h.LinkDel(created))
		}
		defer func() {
			if err != nil {
				if link, _ := find(h, n, alias); link != nil {
					err = errors.Join(err, h.LinkDel(link))
				}
			}
		}()
		l, e = find(h, n, alias)
		if e != nil {
			return e
		}
		if l == nil {
			return fmt.Errorf("missing %s", n)
		}
	}
	port, e := peer.LinkByName(portName)
	if e != nil {
		return e
	}
	endpoint := port
	if ep.Kind == "bridge" {
		br, e := peer.LinkByName(bridge)
		var missing nl.LinkNotFoundError
		if errors.As(e, &missing) {
			if e = peer.LinkAdd(&nl.Bridge{LinkAttrs: nl.LinkAttrs{Name: bridge}}); e != nil {
				return e
			}
			br, e = peer.LinkByName(bridge)
		}
		if e != nil {
			return e
		}
		if br.Type() != "bridge" {
			return errors.New("unexpected bridge")
		}
		if e = peer.LinkSetMaster(port, br); e != nil {
			return e
		}
		if e = peer.LinkSetUp(port); e != nil {
			return e
		}
		endpoint = br
	}
	if e = configure(peer, endpoint, ep.Gateway); e != nil {
		return e
	}
	return configure(h, l, ep.Address)
}
