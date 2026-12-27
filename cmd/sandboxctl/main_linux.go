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

package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"time"

	"github.com/vishvananda/netns"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	sandboxnet "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
	"github.com/MikeZappa87/sandbox-networking/attacher/linux"
	"github.com/MikeZappa87/sandbox-networking/provider/static"
	"github.com/MikeZappa87/sandbox-networking/service"
)

//go:embed lab.json
var labNetworks []byte

func run() error {
	networksFile := flag.String("networks", "", "static network JSON file (defaults to lab fixture)")
	bridge := flag.String("bridge", "br0", "service bridge name")
	peer := flag.String("peer", "port0", "service peer name")
	sock := flag.String("socket", "", "absolute provider Unix socket")
	id := flag.String("id", "", "sandbox ID")
	target := flag.String("target", "", "sandbox netns path for local calls or serve")
	backend := flag.String("backend", "direct", "direct or bridge")
	owner := flag.String("owner", "", "require this sandbox incarnation on every RPC")
	timeout := flag.Duration("timeout", 20*time.Second, "operation deadline, including startup preparation")
	flag.Parse()
	if *timeout <= 0 {
		return errors.New("positive timeout required")
	}
	op, n := flag.Arg(0), flag.Arg(1)
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if op == "pack-extension" {
		raw, err := sandboxnet.PackNetworkConfig(&pb.NetworkConfig{RequestId: n, RequiredNetworks: flag.Args()[min(2, flag.NArg()):]})
		if err != nil {
			return err
		}
		data, err := proto.Marshal(raw)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	}
	if *id == "" {
		return errors.New("id required")
	}
	if *sock != "" && op != "serve" {
		c, e := sandboxnet.NewClient(*sock, *id)
		if e != nil {
			return e
		}
		defer c.Close()
		if *owner != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, "sandboxnet-owner", *owner)
		}
		switch op {
		case "prepare":
			return show(c.Prepare(ctx, flag.Args()[1:]...))
		case "attach":
			return show(c.Attach(ctx, n))
		case "detach":
			return show(c.Detach(ctx, n))
		case "inspect":
			return show(c.Inspect(ctx, n))
		case "list":
			return show(c.List(ctx))
		case "capabilities":
			return show(c.Capabilities(ctx))
		case "reconcile":
			if flag.NArg() < 2 {
				return errors.New("specify desired networks or --none")
			}
			desired := flag.Args()[1:]
			if len(desired) == 1 && desired[0] == "--none" {
				desired = nil
			}
			return c.Reconcile(ctx, desired...)
		default:
			return errors.New("unknown RPC")
		}
	}
	if *backend != "direct" && *backend != "bridge" {
		return errors.New("unknown backend")
	}
	req := &pb.Request{SandboxId: *id, Network: n}
	path := *target
	ns, e := netns.GetFromPath(path)
	if e != nil {
		return e
	}
	defer ns.Close()
	rawNetworks := labNetworks
	if *networksFile != "" {
		rawNetworks, e = os.ReadFile(*networksFile)
		if e != nil {
			return e
		}
	}
	var networks map[string]sandboxnet.Endpoint
	if e = json.Unmarshal(rawNetworks, &networks); e != nil {
		return e
	}
	if e = static.Validate(networks); e != nil {
		return e
	}
	p := service.New(sandboxnet.Sandbox{ID: *id, Owner: *owner}, static.Provider{Kind: *backend, Networks: networks}, &linux.Attacher{Target: ns, Bridge: *bridge, Peer: *peer}, *backend, slices.Sorted(maps.Keys(networks)))
	switch op {
	case "apply-extension":
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
		if err != nil {
			return err
		}
		if len(data) > 65536 {
			return errors.New("oversized extension")
		}
		raw := new(anypb.Any)
		if err = proto.Unmarshal(data, raw); err != nil {
			return err
		}
		plan, err := sandboxnet.UnpackNetworkConfig(raw)
		if err != nil {
			return err
		}
		if _, err = p.Prepare(ctx, &pb.PrepareRequest{SandboxId: *id, RequiredNetworks: plan.RequiredNetworks}); err != nil {
			return err
		}
		_, err = fmt.Print(plan.RequestId)
		return err
	case "prepare":
		return show(p.Prepare(ctx, &pb.PrepareRequest{SandboxId: *id, RequiredNetworks: flag.Args()[1:]}))
	case "serve":
		if *sock == "" {
			return errors.New("socket required")
		}
		l, e := net.Listen("unix", *sock)
		if e != nil {
			return e
		}
		defer l.Close()
		if e = os.Chmod(*sock, 0600); e != nil {
			return e
		}
		g := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			values := metadata.ValueFromIncomingContext(ctx, "sandboxnet-owner")
			if (*owner != "" || len(values) > 0) && (len(values) != 1 || values[0] != *owner) {
				return nil, status.Error(codes.FailedPrecondition, "sandbox incarnation mismatch")
			}
			return next(ctx, req)
		}))
		pb.RegisterNetworkProviderServer(g, p)
		return g.Serve(l)
	case "attach":
		return show(p.Attach(ctx, req))
	case "detach":
		return show(p.Detach(ctx, req))
	case "inspect":
		return show(p.Inspect(ctx, req))
	case "list":
		return show(p.List(ctx, &pb.Sandbox{SandboxId: *id}))
	case "capabilities":
		return show(p.Capabilities(ctx, &pb.Empty{}))
	}
	return errors.New("unknown command")
}

func show(v proto.Message, e error) error {
	if e == nil {
		fmt.Println(protojson.Format(v))
	}
	return e
}

func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
