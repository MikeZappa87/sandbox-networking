// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sn "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
)

// This fixture can prepare endpoints at startup but cannot hotplug them.
type initialFixture struct {
	sn.RuntimeAttacher
	links                     []sn.Endpoint
	added, released, detached []string
	failVerify, failDetach    string
	cancel                    context.CancelFunc
}

func (f *initialFixture) Capabilities(context.Context) (sn.Capabilities, error) {
	return sn.Capabilities{InitialAttachment: true, MultipleNetworks: true, EndpointKinds: []string{"test"}}, nil
}
func (f *initialFixture) Provision(_ context.Context, _ sn.Sandbox, n string) (sn.Endpoint, error) {
	return sn.Endpoint{Network: n, Kind: "test"}, nil
}
func (f *initialFixture) Release(ctx context.Context, _ sn.Sandbox, n string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.released = append(f.released, n)
	return nil
}
func (f *initialFixture) PrepareEndpoint(_ context.Context, _ sn.Sandbox, ep sn.Endpoint) error {
	f.links = append(f.links, ep)
	f.added = append(f.added, ep.Network)
	if f.cancel != nil {
		f.cancel()
	}
	return nil
}
func (f *initialFixture) VerifyEndpoint(_ context.Context, _ sn.Sandbox, ep sn.Endpoint) error {
	if ep.Network == f.failVerify {
		return errors.New("route missing")
	}
	return nil
}
func (f *initialFixture) List(context.Context, sn.Sandbox) ([]sn.Endpoint, error) {
	return slices.Clone(f.links), nil
}
func (f *initialFixture) Detach(ctx context.Context, _ sn.Sandbox, n string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n == f.failDetach {
		return errors.New("still attached")
	}
	f.detached = append(f.detached, n)
	f.links = slices.DeleteFunc(f.links, func(ep sn.Endpoint) bool { return ep.Network == n })
	return nil
}
func (f *initialFixture) service() *Service {
	return New(sn.Sandbox{ID: "id"}, f, f, "fixture", []string{"one", "two"})
}
func plan(names ...string) *pb.PrepareRequest {
	return &pb.PrepareRequest{SandboxId: "id", RequiredNetworks: names}
}

func TestInitialOnly(t *testing.T) {
	f := new(initialFixture)
	s := f.service()
	for _, bad := range []*pb.PrepareRequest{plan(), plan("one", "one"), plan("one", "bad")} {
		if _, err := s.Prepare(t.Context(), bad); status.Code(err) != codes.InvalidArgument {
			t.Fatal(err)
		}
	}
	if len(f.added) != 0 {
		t.Fatal("modified invalid plan")
	}
	if _, err := s.Attach(t.Context(), &pb.Request{SandboxId: "id", Network: "one"}); status.Code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
	for range 2 {
		r, err := s.Prepare(t.Context(), plan("one", "two"))
		if err != nil || len(r.GetItems()) != 2 {
			t.Fatalf("prepare %v %v", r, err)
		}
	}
	if !slices.Equal(f.added, []string{"one", "two"}) {
		t.Fatal(f.added)
	}
}
func TestInitialRollback(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
		stuck    string
		want     []string
	}{
		{"reverse", false, "", []string{"two", "one"}},
		{"preserve", true, "", []string{"two"}},
		{"retain-unconfirmed", false, "two", []string{"one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &initialFixture{failVerify: "one", failDetach: tc.stuck}
			if tc.existing {
				f.links = []sn.Endpoint{{Network: "one"}}
			}
			_, err := f.service().Prepare(t.Context(), plan("one", "two"))
			if err == nil || !slices.Equal(f.released, tc.want) || !slices.Equal(f.detached, tc.want) {
				t.Fatalf("err %v released %v detached %v", err, f.released, f.detached)
			}
		})
	}
}
func TestInitialCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := &initialFixture{cancel: cancel}
	_, err := f.service().Prepare(ctx, plan("one", "two"))
	if !errors.Is(err, context.Canceled) || !slices.Equal(f.released, []string{"one"}) {
		t.Fatalf("err %v released %v", err, f.released)
	}
}
