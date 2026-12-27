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

package sandboxnet

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/MikeZappa87/sandbox-networking/api"
)

type fake struct {
	pb.UnimplementedNetworkProviderServer
	mu        sync.Mutex
	active    string
	lostReply bool
	calls     []string
}

func (f *fake) Capabilities(context.Context, *pb.Empty) (*pb.CapabilitiesResponse, error) {
	return &pb.CapabilitiesResponse{Networks: []string{"a", "b"}}, nil
}
func (f *fake) List(_ context.Context, s *pb.Sandbox) (*pb.Attachments, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.SandboxId != "one" {
		return nil, status.Error(codes.NotFound, "wrong sandbox")
	}
	out := new(pb.Attachments)
	if f.active != "" {
		out.Items = []*pb.Attachment{{Network: f.active, Present: true, Ready: true}}
	}
	return out, nil
}
func (f *fake) Detach(_ context.Context, r *pb.Request) (*pb.Attachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "-"+r.Network)
	f.active = ""
	return &pb.Attachment{Network: r.Network}, nil
}
func (f *fake) Attach(_ context.Context, r *pb.Request) (*pb.Attachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "+"+r.Network)
	f.active = r.Network
	if f.lostReply {
		f.lostReply = false
		return nil, status.Error(codes.Unavailable, "lost reply")
	}
	return &pb.Attachment{Network: r.Network, Present: true, Ready: true}, nil
}

func TestReconcile(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "p.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	f := &fake{active: "a", lostReply: true}
	pb.RegisterNetworkProviderServer(s, f)
	go s.Serve(l)
	defer s.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := NewClient(socket, "one")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.Reconcile(ctx, "b", "unknown"); err == nil {
		t.Fatal("accepted unknown network")
	}
	if err = c.Reconcile(ctx, "b"); status.Code(err) != codes.Unavailable {
		t.Fatalf("lost reply: %v", err)
	}
	if err = c.Reconcile(ctx, "b", "b"); err != nil {
		t.Fatal(err)
	}
	if err = c.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.calls, []string{"-a", "+b", "-b"}) {
		t.Fatalf("unexpected changes: %v", f.calls)
	}
}
func TestClientValidation(t *testing.T) {
	for _, args := range [][2]string{{"relative", "one"}, {"/absolute", ""}} {
		if _, err := NewClient(args[0], args[1]); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}
