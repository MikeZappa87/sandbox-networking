// SPDX-License-Identifier: Apache-2.0
package service

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sn "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
)

type allocator struct {
	sn.NetworkProvider
	released bool
}

func (a *allocator) Release(context.Context, sn.Sandbox, string) error { a.released = true; return nil }

type attacher struct {
	sn.RuntimeAttacher
	supported, present bool
}

func (a *attacher) Capabilities(context.Context) (sn.Capabilities, error) {
	return sn.Capabilities{DynamicDetach: a.supported}, nil
}
func (a *attacher) Detach(context.Context, sn.Sandbox, string) error { return nil }
func (a *attacher) List(context.Context, sn.Sandbox) ([]sn.Endpoint, error) {
	if a.present {
		return []sn.Endpoint{{Network: "n"}}, nil
	}
	return nil, nil
}

func TestReleaseRequiresConfirmedRemoval(t *testing.T) {
	a := new(allocator)
	r := &attacher{present: true}
	s := New(sn.Sandbox{ID: "id"}, a, r, "fixture", []string{"n"})
	req := &pb.Request{SandboxId: "id", Network: "n"}
	check := func(code codes.Code, released bool) {
		t.Helper()
		_, err := s.Detach(t.Context(), req)
		if status.Code(err) != code || a.released != released {
			t.Fatalf("released=%v err=%v", a.released, err)
		}
	}
	check(codes.Unimplemented, false)
	r.supported = true
	check(codes.FailedPrecondition, false)
	r.present = false
	check(codes.OK, true)
}
