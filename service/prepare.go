// SPDX-License-Identifier: Apache-2.0
package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sn "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
)

// Prepare serializes startup with live operations. The caller must remain the
// exclusive writer until the runtime has consumed the prepared resources.
func (p *Service) Prepare(ctx context.Context, r *pb.PrepareRequest) (result *pb.Attachments, err error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if r.GetSandboxId() != p.sandbox.ID {
		return nil, status.Error(codes.NotFound, "unknown sandbox")
	}
	names := r.GetRequiredNetworks()
	if len(names) == 0 {
		return nil, status.Error(codes.InvalidArgument, "empty startup plan")
	}
	requested := make(map[string]bool)
	for _, n := range names {
		if n == "" || requested[n] || !slices.Contains(p.networks, n) {
			return nil, status.Errorf(codes.InvalidArgument, "invalid or repeated network %q", n)
		}
		requested[n] = true
	}
	caps, e := p.attacher.Capabilities(ctx)
	if e != nil {
		return nil, e
	}
	initial, ok := p.attacher.(sn.InitialAttacher)
	if !ok || !caps.InitialAttachment {
		return nil, status.Error(codes.Unimplemented, "initial attachment unsupported")
	}
	before, e := p.attacher.List(ctx, p.sandbox)
	if e != nil {
		return nil, e
	}
	existing := make(map[string]bool)
	for _, l := range before {
		existing[l.Network] = true
		requested[l.Network] = true
	}
	if len(requested) > 1 && !caps.MultipleNetworks {
		return nil, status.Error(codes.Unimplemented, "multiple networks unsupported")
	}
	var added []string
	defer func() {
		if err == nil || len(added) == 0 {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for i := len(added) - 1; i >= 0; i-- {
			if rollback := p.undo(cleanup, added[i]); rollback != nil {
				err = errors.Join(err, fmt.Errorf("rollback %s: %w", added[i], rollback))
			}
		}
	}()
	var plans []sn.Endpoint
	for _, n := range names {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		ep, e := p.allocator.Provision(ctx, p.sandbox, n)
		if e != nil {
			return nil, fmt.Errorf("provision %s: %w", n, e)
		}
		if !existing[n] {
			added = append(added, n)
		}
		if ep.Network != n || !slices.Contains(caps.EndpointKinds, ep.Kind) {
			return nil, status.Errorf(codes.FailedPrecondition, "incompatible endpoint for %s", n)
		}
		if !existing[n] {
			if e = initial.PrepareEndpoint(ctx, p.sandbox, ep); e != nil {
				return nil, fmt.Errorf("prepare %s: %w", n, e)
			}
		}
		plans = append(plans, ep)
	}
	// Check all endpoints again after waiting for the last one. An earlier
	// endpoint may have drifted while another dependency was unavailable.
	result = new(pb.Attachments)
	for _, ep := range plans {
		if e = initial.VerifyEndpoint(ctx, p.sandbox, ep); e != nil {
			return nil, fmt.Errorf("verify %s: %w", ep.Network, e)
		}
		result.Items = append(result.Items, &pb.Attachment{Network: ep.Network, Address: ep.Address, Present: true, Ready: true})
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	return result, nil
}

func (p *Service) undo(ctx context.Context, n string) error {
	links, err := p.attacher.List(ctx, p.sandbox)
	if err != nil {
		return err
	}
	has := func(l sn.Endpoint) bool { return l.Network == n }
	if slices.ContainsFunc(links, has) {
		if err = p.attacher.Detach(ctx, p.sandbox, n); err != nil {
			return err
		}
		links, err = p.attacher.List(ctx, p.sandbox)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(links, has) {
			return errors.New("runtime still reports endpoint")
		}
	}
	return p.allocator.Release(ctx, p.sandbox, n)
}
