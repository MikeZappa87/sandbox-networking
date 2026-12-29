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

// Command sandboxlab drives the native controller from a containerd checkout.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/containerd/errdefs"
	"github.com/containerd/typeurl/v2"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/containerd/containerd/api/types"
	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/sandbox"
	"github.com/containerd/containerd/v2/pkg/namespaces"
)

func create(ctx context.Context, c *client.Client, id, path, probe string) (err error) {
	if path == "" {
		return errors.New("target required")
	}
	s := c.SandboxStore()
	ctl := c.SandboxController("shim")
	const key = "sandboxnet.v1.NetworkConfig"
	runtimeName := "io.containerd.sandboxed-runc.v2"
	var extensions map[string]typeurl.Any
	var nonce string
	if probe != "" {
		names := []string{"build", "data"}
		switch probe {
		case "stock":
		case "missing", "supported":
			runtimeName = "io.containerd.netprobe.v2"
			if probe == "missing" {
				names = append(names, "absent0")
			}
		default:
			return errors.New("unknown extension probe")
		}
		nonce = rand.Text()
		exe, e := os.Executable()
		if e != nil {
			return e
		}
		args := append([]string{"pack-extension", nonce}, names...)
		data, e := exec.CommandContext(ctx, filepath.Join(filepath.Dir(exe), "sandboxctl"), args...).Output()
		if e != nil {
			return e
		}
		raw := new(anypb.Any)
		if e = proto.Unmarshal(data, raw); e != nil {
			return e
		}
		extensions = map[string]typeurl.Any{key: raw}
	}
	sb, err := s.Create(ctx, sandbox.Sandbox{
		ID: id, Sandboxer: "shim",
		Runtime: sandbox.RuntimeOpts{Name: runtimeName}, Extensions: extensions,
		Config: &types.SandboxConfig{Hostname: "sandboxnet", NetnsPath: path, Linux: &types.LinuxSandboxConfig{}},
	})
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if stopErr := ctl.Shutdown(cleanup, id); stopErr == nil || errdefs.IsNotFound(stopErr) {
				err = errors.Join(err, s.Delete(cleanup, id))
			} else {
				err = errors.Join(err, stopErr)
			}
		}
	}()
	if err = ctl.Create(ctx, sb); err != nil {
		return err
	}
	if probe != "" {
		status, e := ctl.Status(ctx, id, true)
		if e != nil {
			return e
		}
		if status.Info[key] != nonce {
			return fmt.Errorf("initial network plan unacknowledged %q", status.Info[key])
		}
		fmt.Println("PASS shim acknowledged required links before StartSandbox")
	}
	instance, err := ctl.Start(ctx, id)
	if err != nil {
		return err
	}
	for _, ns := range instance.Attachments.GetLinuxNamespaces() {
		if ns.Type == "network" && ns.Path == path {
			return nil
		}
	}
	return fmt.Errorf("missing network in %v", instance.Attachments)
}

func run() error {
	address := flag.String("address", "", "containerd socket")
	id := flag.String("id", "", "sandbox ID")
	target := flag.String("target", "", "sandbox netns path")
	probe := flag.String("extension-probe", "", "lab only: stock, missing or supported")
	flag.Parse()
	op := flag.Arg(0)
	ctx, cancel := context.WithTimeout(namespaces.WithNamespace(context.Background(), "sandboxnet"), 20*time.Second)
	defer cancel()
	if *id == "" {
		return errors.New("id required")
	}
	if *address == "" {
		return errors.New("address required")
	}
	c, e := client.New(*address)
	if e != nil {
		return e
	}
	defer c.Close()
	if op == "create" {
		return create(ctx, c, *id, *target, *probe)
	}
	s := c.SandboxStore()
	sb, e := s.Get(ctx, *id)
	if op == "absent" {
		if errdefs.IsNotFound(e) {
			return nil
		}
		if e != nil {
			return e
		}
		return errors.New("sandbox still exists")
	}
	if e != nil {
		return e
	}
	if sb.Sandboxer != "shim" {
		return errors.New("unexpected sandbox controller")
	}
	if op == "probe-update" {
		probe, err := typeurl.MarshalAny(wrapperspb.String("probe"))
		if err != nil {
			return err
		}
		sb.Extensions = map[string]typeurl.Any{"sandboxnet.lab.probe": probe}
		return c.SandboxController(sb.Sandboxer).Update(ctx, *id, sb, "extensions")
	}
	if op == "delete" {
		ctl := c.SandboxController("shim")
		if e = ctl.Stop(ctx, *id); e != nil {
			return e
		}
		if e = ctl.Shutdown(ctx, *id); e != nil {
			return e
		}
		return s.Delete(ctx, *id)
	}
	path := sb.Config.GetNetnsPath()
	if path == "" {
		return errors.New("missing netns")
	}
	if op == "path" {
		fmt.Println(path)
		return nil
	}
	return errors.New("expected create, path, probe-update, absent or delete")
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
