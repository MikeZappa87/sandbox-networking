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

// Package service binds one provisioner and runtime attacher to a sandbox.
package service

import (
	"context"
	"slices"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sn "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
)

type Service struct {
	pb.UnimplementedNetworkProviderServer
	mu        sync.Mutex
	sandbox   sn.Sandbox
	allocator sn.NetworkProvider
	attacher  sn.RuntimeAttacher
	backend   string
	networks  []string
}

func New(sb sn.Sandbox, allocator sn.NetworkProvider, attacher sn.RuntimeAttacher, backend string, networks []string) *Service {
	return &Service{sandbox: sb, allocator: allocator, attacher: attacher, backend: backend, networks: slices.Clone(networks)}
}

func (p *Service) Capabilities(ctx context.Context, _ *pb.Empty) (*pb.CapabilitiesResponse, error) {
	c, err := p.attacher.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	_, initial := p.attacher.(sn.InitialAttacher)
	return &pb.CapabilitiesResponse{
		InitialAttachment: initial && c.InitialAttachment,
		Networks:          slices.Clone(p.networks), Backend: p.backend, DynamicAttach: c.DynamicAttach,
		DynamicDetach: c.DynamicDetach, MultipleNetworks: c.MultipleNetworks, EndpointKinds: c.EndpointKinds,
	}, nil
}

func (p *Service) List(ctx context.Context, sb *pb.Sandbox) (*pb.Attachments, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if sb.GetSandboxId() != p.sandbox.ID {
		return nil, status.Error(codes.NotFound, "unknown sandbox")
	}
	links, err := p.attacher.List(ctx, p.sandbox)
	if err != nil {
		return nil, err
	}
	out := new(pb.Attachments)
	for _, l := range links {
		if slices.Contains(p.networks, l.Network) {
			out.Items = append(out.Items, &pb.Attachment{Network: l.Network, Present: true, Address: l.Address, Ready: l.Ready})
		}
	}
	return out, nil
}

func (p *Service) Attach(ctx context.Context, r *pb.Request) (*pb.Attachment, error) {
	return p.apply(ctx, r, "attach")
}

func (p *Service) Detach(ctx context.Context, r *pb.Request) (*pb.Attachment, error) {
	return p.apply(ctx, r, "detach")
}

func (p *Service) Inspect(ctx context.Context, r *pb.Request) (*pb.Attachment, error) {
	return p.apply(ctx, r, "inspect")
}

func (p *Service) apply(ctx context.Context, r *pb.Request, op string) (*pb.Attachment, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.GetSandboxId() != p.sandbox.ID {
		return nil, status.Error(codes.NotFound, "unknown sandbox")
	}
	s := p.sandbox
	n := r.Network
	if !slices.Contains(p.networks, n) {
		return nil, status.Error(codes.InvalidArgument, "unknown network")
	}
	caps, err := p.attacher.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	switch op {
	case "attach":
		if !caps.DynamicAttach {
			return nil, status.Error(codes.Unimplemented, "dynamic attach unsupported")
		}
		if !caps.MultipleNetworks {
			links, err := p.attacher.List(ctx, s)
			if err != nil {
				return nil, err
			}
			for _, l := range links {
				if l.Network != n {
					return nil, status.Error(codes.Unimplemented, "multiple networks unsupported")
				}
			}
		}
		ep, err := p.allocator.Provision(ctx, s, n)
		if err != nil {
			return nil, err
		}
		if ep.Network != n {
			return nil, status.Error(codes.FailedPrecondition, "provisioned network mismatch")
		}
		if !slices.Contains(caps.EndpointKinds, ep.Kind) {
			return nil, status.Error(codes.Unimplemented, "endpoint kind unsupported")
		}
		if err = p.attacher.Attach(ctx, s, ep); err != nil {
			return nil, err
		}
	case "detach":
		if !caps.DynamicDetach {
			return nil, status.Error(codes.Unimplemented, "dynamic detach unsupported")
		}
		if err := p.attacher.Detach(ctx, s, n); err != nil {
			return nil, err
		}

	}
	links, err := p.attacher.List(ctx, s)
	if err != nil {
		return nil, err
	}
	out := &pb.Attachment{Network: n}
	for _, l := range links {
		if l.Network == n {
			out.Present = true
			out.Address = l.Address
			out.Ready = l.Ready
		}
	}
	if op == "detach" {
		if out.Present {
			return nil, status.Error(codes.FailedPrecondition, "runtime still reports attachment")
		}
		if err := p.allocator.Release(ctx, s, n); err != nil {
			return nil, err
		}
	}
	return out, nil
}
