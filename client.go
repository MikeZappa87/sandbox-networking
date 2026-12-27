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

// Package sandboxnet manages the desired network set of one sandbox.
package sandboxnet

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/MikeZappa87/sandbox-networking/api"
)

// Client binds requests to a single sandbox on a trusted local Unix socket.
type Client struct {
	conn *grpc.ClientConn
	rpc  pb.NetworkProviderClient
	id   string
}

// NewClient connects lazily. Callers supply deadlines on each operation.
func NewClient(socket, id string) (*Client, error) {
	if !filepath.IsAbs(socket) || id == "" {
		return nil, errors.New("absolute socket path and sandbox ID required")
	}
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, rpc: pb.NewNetworkProviderClient(conn), id: id}, nil
}

func (c *Client) Close() error { return c.conn.Close() }
func (c *Client) Capabilities(ctx context.Context) (*pb.CapabilitiesResponse, error) {
	return c.rpc.Capabilities(ctx, &pb.Empty{})
}
func (c *Client) List(ctx context.Context) (*pb.Attachments, error) {
	return c.rpc.List(ctx, &pb.Sandbox{SandboxId: c.id})
}
func (c *Client) request(n string) *pb.Request { return &pb.Request{SandboxId: c.id, Network: n} }
func (c *Client) Attach(ctx context.Context, n string) (*pb.Attachment, error) {
	return c.rpc.Attach(ctx, c.request(n))
}
func (c *Client) Detach(ctx context.Context, n string) (*pb.Attachment, error) {
	return c.rpc.Detach(ctx, c.request(n))
}
func (c *Client) Inspect(ctx context.Context, n string) (*pb.Attachment, error) {
	return c.rpc.Inspect(ctx, c.request(n))
}

// Reconcile applies the complete desired set. An empty set disconnects all
// managed networks. Serialize writers per sandbox. Retry after partial failure.
// Removal precedes addition to avoid transiently joining disjoint networks.
func (c *Client) Reconcile(ctx context.Context, desired ...string) error {
	caps, err := c.Capabilities(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, n := range desired {
		if n == "" || !slices.Contains(caps.Networks, n) {
			return fmt.Errorf("unsupported network %q", n)
		}
		want[n] = true
	}
	current, err := c.List(ctx)
	if err != nil {
		return err
	}
	for _, a := range current.Items {
		if !a.Present {
			continue
		}
		if !want[a.Network] {
			detached, err := c.Detach(ctx, a.Network)
			if err != nil {
				return fmt.Errorf("detach %s: %w", a.Network, err)
			}
			if detached.Present || detached.Network != a.Network {
				return fmt.Errorf("detach %s unconfirmed", a.Network)
			}
		} else if a.Ready {
			delete(want, a.Network)
		}
	}
	for _, n := range desired {
		if !want[n] {
			continue
		}
		a, err := c.Attach(ctx, n)
		if err != nil {
			return fmt.Errorf("attach %s: %w", n, err)
		}
		if !a.Present || !a.Ready || a.Network != n {
			return fmt.Errorf("network %s not ready", n)
		}
		delete(want, n)
	}
	return nil
}

// Prepare blocks until every required network passes initial verification.
// Only the caller can enforce ordering. Do not launch on error or timeout.
func (c *Client) Prepare(ctx context.Context, required ...string) (*pb.Attachments, error) {
	if len(required) == 0 {
		return nil, errors.New("at least one required network is needed")
	}
	r, err := c.rpc.Prepare(ctx, &pb.PrepareRequest{SandboxId: c.id, RequiredNetworks: required})
	if err != nil {
		return nil, err
	}
	if len(r.GetItems()) != len(required) {
		return nil, errors.New("incomplete initial attachments")
	}
	seen := map[string]bool{}
	for _, item := range r.Items {
		if !item.GetPresent() || !item.GetReady() || seen[item.Network] || !slices.Contains(required, item.Network) {
			return nil, errors.New("invalid initial attachment response")
		}
		seen[item.Network] = true
	}
	for _, n := range required {
		if !seen[n] {
			return nil, fmt.Errorf("missing initial attachment %s", n)
		}
	}
	return r, ctx.Err()
}
