// SPDX-License-Identifier: Apache-2.0
package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	sn "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
	"github.com/MikeZappa87/sandbox-networking/provider/static"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"google.golang.org/protobuf/proto"
)

func sameAttachments(a, b []*pb.ResolvedAttachment) bool {
	return slices.EqualFunc(a, b, func(x, y *pb.ResolvedAttachment) bool { return proto.Equal(x, y) })
}

func validLink(name, role string, seen map[string]bool, primary *bool) bool {
	if !linkPattern.MatchString(name) || name == "lo" || seen[name] {
		return false
	}
	switch role {
	case "primary":
		if *primary {
			return false
		}
		*primary = true
	case "secondary":
	default:
		return false
	}
	seen[name] = true
	return true
}

func (p *provider) endpoints(q *pb.NodeRequest) (map[string]sn.Endpoint, error) {
	if len(q.RequiredNetworks) > 0 {
		return nil, errors.New("mixed attachment formats")
	}
	out := map[string]sn.Endpoint{}
	links := map[string]bool{}
	primary := false
	for _, a := range q.Attachments {
		if a == nil || !slices.Contains(p.NetworkRefs, q.Namespace+"/"+a.NetworkRef) || !validLink(a.InterfaceName, a.Role, links, &primary) {
			return nil, errors.New("unsupported network or interface")
		}
		var cfg struct{ Address, Gateway string }
		d := json.NewDecoder(bytes.NewReader(a.ConfigJson))
		d.DisallowUnknownFields()
		if !json.Valid(a.ConfigJson) || d.Decode(&cfg) != nil {
			return nil, fmt.Errorf("invalid static config for %s", a.NetworkRef)
		}
		out[a.InterfaceName] = sn.Endpoint{Address: cfg.Address, Gateway: cfg.Gateway}
	}
	return out, static.Validate(out)
}

func defaultRoute(ns netns.NsHandle, name, gateway string) error {
	h, err := netlink.NewHandleAt(ns)
	if err != nil {
		return err
	}
	defer h.Close()
	link, err := h.LinkByName(name)
	if err != nil {
		return err
	}
	gw, err := netlink.ParseAddr(gateway)
	if err != nil {
		return err
	}
	routes, err := h.RouteList(nil, netlink.FAMILY_V4)
	if err != nil {
		return err
	}
	found := false
	for _, r := range routes {
		if r.Dst != nil {
			if ones, _ := r.Dst.Mask.Size(); ones != 0 {
				continue
			}
		}
		if r.LinkIndex != link.Attrs().Index || !r.Gw.Equal(gw.IP) {
			return errors.New("conflicting IPv4 default route")
		}
		found = true
	}
	if found {
		return nil
	}
	return h.RouteAdd(&netlink.Route{LinkIndex: link.Attrs().Index, Gw: gw.IP})
}
