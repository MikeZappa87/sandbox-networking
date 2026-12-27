// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/MikeZappa87/sandbox-networking/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	v1 "k8s.io/cri-api/pkg/apis/runtime/v1"
)

type runtimeStub struct {
	v1.UnimplementedRuntimeServiceServer
	creates atomic.Int32
}

func (r *runtimeStub) PodSandboxStatus(_ context.Context, q *v1.PodSandboxStatusRequest) (*v1.PodSandboxStatusResponse, error) {
	m := &v1.PodSandboxMetadata{Namespace: "ns", Name: "agent", Uid: "uid"}
	var a map[string]string
	if q.PodSandboxId != "normal" {
		a = map[string]string{annotation: "test"}
	}
	return &v1.PodSandboxStatusResponse{Status: &v1.PodSandboxStatus{Id: q.PodSandboxId, CreatedAt: 1, Metadata: m, Annotations: a}}, nil
}
func (r *runtimeStub) CreateContainer(context.Context, *v1.CreateContainerRequest) (*v1.CreateContainerResponse, error) {
	r.creates.Add(1)
	return &v1.CreateContainerResponse{ContainerId: "created"}, nil
}

type provider struct {
	pb.UnimplementedNetworkProviderServer
	entered, release chan struct{}
	fail             atomic.Bool
}

func (p *provider) Prepare(ctx context.Context, q *pb.PrepareRequest) (*pb.Attachments, error) {
	owner := metadata.ValueFromIncomingContext(ctx, "sandboxnet-owner")
	if len(owner) != 1 || owner[0] != "uid@1970-01-01T00:00:00.000000001Z" || q.SandboxId != "id" || strings.Join(q.RequiredNetworks, ",") != "build,data" {
		return nil, status.Error(codes.InvalidArgument, "unexpected plan")
	}
	if p.fail.Load() {
		return nil, status.Error(codes.Unavailable, "missing network")
	}
	select {
	case p.entered <- struct{}{}:
	default:
	}
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &pb.Attachments{Items: []*pb.Attachment{{Network: "build", Ready: true, Present: true}, {Network: "data", Ready: true, Present: true}}}, nil
}
func serve(t *testing.T, path string, s *grpc.Server) *grpc.ClientConn {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(l)
	t.Cleanup(s.Stop)
	c, err := grpc.NewClient("unix://"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func TestGate(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sn-gate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rt := new(runtimeStub)
	server := grpc.NewServer()
	v1.RegisterRuntimeServiceServer(server, rt)
	upstream := serve(t, filepath.Join(dir, "runtime"), server)
	p := &provider{entered: make(chan struct{}, 1), release: make(chan struct{})}
	ps := grpc.NewServer()
	pb.RegisterNetworkProviderServer(ps, p)
	serve(t, filepath.Join(dir, "id.sock"), ps)
	var invalid atomic.Bool
	g := gate{upstream, dir, "ns/test", func(_ context.Context, path string, out any) error {
		switch path {
		case "/api/v1/namespaces/ns/pods/agent":
			mode := "Isolated"
			if invalid.Load() {
				mode = "Default"
			}
			return json.Unmarshal([]byte(`{"metadata":{"namespace":"ns","name":"agent","uid":"uid","annotations":{"networking.sandbox.io/profile":"test"}},"spec":{"podNetwork":"`+mode+`"}}`), out)
		case "/apis/networking.sandbox.io/v1alpha1/namespaces/ns/networkprofiles/test":
			return json.Unmarshal([]byte(`{"metadata":{"namespace":"ns","name":"test"},"spec":{"attachments":[{"name":"build"},{"name":"data"}]}}`), out)
		}
		return status.Error(codes.NotFound, path)
	}}
	c := v1.NewRuntimeServiceClient(serve(t, filepath.Join(dir, "proxy"), grpc.NewServer(grpc.UnknownServiceHandler(g.forward))))
	req := &v1.CreateContainerRequest{PodSandboxId: "id", SandboxConfig: &v1.PodSandboxConfig{Metadata: &v1.PodSandboxMetadata{Uid: "uid"}, Annotations: map[string]string{annotation: "test"}}}
	blocked := func() {
		t.Helper()
		if _, err := c.CreateContainer(ctx, req); status.Code(err) != codes.FailedPrecondition || rt.creates.Load() != 0 {
			t.Fatalf("gate failed: %v", err)
		}
	}
	invalid.Store(true)
	blocked()
	invalid.Store(false)
	p.fail.Store(true)
	blocked()
	p.fail.Store(false)
	done := make(chan error, 1)
	go func() { _, err := c.CreateContainer(ctx, req); done <- err }()
	select {
	case <-p.entered:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if rt.creates.Load() != 0 {
		t.Fatal("created before preparation")
	}
	close(p.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, q := range []*v1.CreateContainerRequest{req, {PodSandboxId: "normal"}} {
		resp, err := c.CreateContainer(ctx, q)
		if err != nil || resp.GetContainerId() != "created" {
			t.Fatalf("create %v %v", resp, err)
		}
	}
	if rt.creates.Load() != 3 {
		t.Fatal("unexpected number of creates")
	}

	// The snapshot check itself never issues a recursive runtime request.
	g.upstream = nil
	snapshot, _ := rt.PodSandboxStatus(ctx, &v1.PodSandboxStatusRequest{PodSandboxId: "id"})
	if err := g.check(ctx, req, snapshot.Status); err != nil {
		t.Fatal(err)
	}
	p.fail.Store(true)
	if err := g.check(ctx, req, snapshot.Status); err == nil {
		t.Fatal("failed provider accepted")
	}
	if rt.creates.Load() != 3 {
		t.Fatal("snapshot check forwarded a create")
	}
}
