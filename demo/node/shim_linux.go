// SPDX-License-Identifier: Apache-2.0
package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	pb "github.com/MikeZappa87/sandbox-networking/api"
	shim "github.com/MikeZappa87/sandbox-networking/api/shim"
	"github.com/MikeZappa87/sandbox-networking/api/shim/types"
)

type shimRouter struct {
	shim.UnimplementedSandboxProviderServer
	p *provider
}

func (s *shimRouter) PrepareSandbox(ctx context.Context, in *shim.PrepareSandboxRequest) (*shim.PrepareSandboxResponse, error) {
	q := &pb.NodeRequest{SandboxId: in.SandboxId, NetnsPath: in.NetnsPath}
	if !idPattern.MatchString(q.SandboxId) || q.NetnsPath == "" {
		return nil, errors.New("missing sandbox ID or namespace")
	}
	if err := identity(in.Annotations, q); err != nil {
		return nil, err
	}
	_, err := s.p.PrepareSandbox(ctx, q)
	if err != nil {
		return nil, err
	}
	network := &types.SandboxNetwork{}
	if s.p.PrimaryNetwork {
		data, err := os.ReadFile(s.p.leasePath(q.SandboxId))
		if err != nil {
			return nil, err
		}
		var record lease
		if err := json.Unmarshal(data, &record); err != nil {
			return nil, err
		}
		network.PrimaryIp, err = primaryAddress(record.Groups)
		if err != nil {
			return nil, err
		}
	}
	return &shim.PrepareSandboxResponse{Network: network}, nil
}

// Only a verified primary link can supply a Pod address in the static demo.
func primaryAddress(groups []group) (string, error) {
	for _, g := range groups {
		for _, a := range g.Attachments {
			if a.Role != "primary" {
				continue
			}
			var cfg struct{ Address string }
			if err := json.Unmarshal(a.ConfigJson, &cfg); err != nil {
				return "", err
			}
			prefix, err := netip.ParsePrefix(cfg.Address)
			if err != nil {
				return "", err
			}
			return prefix.Addr().String(), nil
		}
	}
	return "", nil
}

func (s *shimRouter) ReleaseSandbox(ctx context.Context, in *shim.ReleaseSandboxRequest) (*shim.ReleaseSandboxResponse, error) {
	id := in.SandboxId
	if !idPattern.MatchString(id) {
		return nil, errors.New("invalid sandbox ID")
	}
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	data, err := os.ReadFile(s.p.leasePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return &shim.ReleaseSandboxResponse{}, nil
	}
	if err != nil {
		return nil, err
	}
	var r lease
	if err = json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	err = s.p.release(ctx, &pb.NodeRequest{SandboxId: id, NetnsPath: r.Path})
	return &shim.ReleaseSandboxResponse{}, err
}

// recoverLeases retries cleanup even when shim delete had no reachable
// router. A missing mount root is inconclusive and must never trigger GC.
func (p *provider) recoverLeases(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err == nil {
			err = p.sweep(ctx, string(boot))
		}
		if err != nil {
			log.Printf("recover leases: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *provider) sweep(ctx context.Context, boot string) error {
	entries, err := os.ReadDir(p.StateDir)
	if err != nil {
		return err
	}
	var failures []error
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idPattern.MatchString(id) {
			continue
		}
		if err := p.recoverOne(ctx, id, boot); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (p *provider) recoverOne(ctx context.Context, id, boot string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, err := os.ReadFile(p.leasePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var r lease
	if err = json.Unmarshal(data, &r); err != nil {
		return err
	}
	if r.BootID == "" || len(r.Groups) == 0 {
		return nil
	}
	if r.BootID == boot {
		root, ok := p.Pins[filepath.Dir(r.Path)]
		if !ok {
			return errors.New("unknown pin directory")
		}
		if _, err = os.Stat(root); err != nil {
			return err
		}
		if _, err = os.Stat(filepath.Join(root, filepath.Base(r.Path))); !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	cleanup, cancel := context.WithTimeout(ctx, p.rollback)
	defer cancel()
	return p.release(cleanup, &pb.NodeRequest{SandboxId: id, NetnsPath: r.Path})
}
