// SPDX-License-Identifier: Apache-2.0
package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/vishvananda/netns"
	"google.golang.org/protobuf/proto"

	sn "github.com/MikeZappa87/sandbox-networking"
	pb "github.com/MikeZappa87/sandbox-networking/api"
	"github.com/MikeZappa87/sandbox-networking/attacher/linux"
	"github.com/MikeZappa87/sandbox-networking/provider/static"
	"github.com/MikeZappa87/sandbox-networking/service"
)

type provider struct {
	pb.UnimplementedNodeProviderServer
	mu sync.Mutex
	config
	rollback time.Duration
	lookup   func(context.Context, string, any) error
}

type meta struct {
	Name, Namespace, UID string
	Annotations          map[string]string
	DeletionTimestamp    *string
}

type group struct {
	Socket      string
	Networks    []string
	Attachments []*pb.ResolvedAttachment
}

func (p *provider) resolve(ctx context.Context, q *pb.NodeRequest) ([]group, error) {
	if !slices.Contains(p.Profiles, q.Namespace+"/"+q.Profile) || !namePattern.MatchString(q.Namespace) || !namePattern.MatchString(q.Profile) || !namePattern.MatchString(q.Pod) || q.Uid == "" {
		return nil, errors.New("profile denied")
	}
	var pod struct {
		Metadata meta
		Spec     struct {
			PodNetwork, RuntimeClassName string
			HostNetwork                  bool
		}
	}
	if err := p.lookup(ctx, "/api/v1/namespaces/"+q.Namespace+"/pods/"+q.Pod, &pod); err != nil {
		return nil, err
	}
	m := pod.Metadata
	allowedNetwork := pod.Spec.PodNetwork == "Isolated" || (p.PrimaryNetwork && (pod.Spec.PodNetwork == "" || pod.Spec.PodNetwork == "Default"))
	if m.UID != q.Uid || m.Name != q.Pod || m.Namespace != q.Namespace || m.DeletionTimestamp != nil || m.Annotations[annotation] != q.Profile || pod.Spec.HostNetwork || !allowedNetwork || !slices.Contains(p.RuntimeClasses, pod.Spec.RuntimeClassName) {
		return nil, errors.New("pod mismatch")
	}
	var profile struct {
		Metadata meta
		Spec     struct {
			Attachments []struct{ Name, Provider, NetworkRef, InterfaceName, Role string }
		}
	}
	if err := p.lookup(ctx, "/apis/networking.sandbox.io/v1alpha1/namespaces/"+q.Namespace+"/networkprofiles/"+q.Profile, &profile); err != nil {
		return nil, err
	}
	if profile.Metadata.Name != q.Profile || profile.Metadata.Namespace != q.Namespace || profile.Metadata.DeletionTimestamp != nil || len(profile.Spec.Attachments) == 0 {
		return nil, errors.New("invalid profile")
	}
	var groups []group
	index := map[string]int{}
	seen := map[string]bool{}
	links := map[string]bool{}
	referenced := profile.Spec.Attachments[0].NetworkRef != ""
	primary := false
	for _, a := range profile.Spec.Attachments {
		if !linkPattern.MatchString(a.Name) || seen[a.Name] {
			return nil, errors.New("invalid or duplicate network")
		}
		seen[a.Name] = true
		name := a.Provider
		var resolved *pb.ResolvedAttachment
		if referenced {
			if name != "" || !namePattern.MatchString(a.NetworkRef) || !validLink(a.InterfaceName, a.Role, links, &primary) {
				return nil, errors.New("invalid network reference, interface or role")
			}
			var network struct {
				Metadata meta
				Spec     struct {
					Provider string
					Config   json.RawMessage
				}
			}
			if err := p.lookup(ctx, "/apis/networking.sandbox.io/v1alpha1/namespaces/"+q.Namespace+"/networks/"+a.NetworkRef, &network); err != nil {
				return nil, err
			}
			m := network.Metadata
			if m.Namespace != q.Namespace || m.Name != a.NetworkRef || m.DeletionTimestamp != nil || network.Spec.Provider == "" {
				return nil, errors.New("invalid Network")
			}
			name = network.Spec.Provider
			resolved = &pb.ResolvedAttachment{Name: a.Name, NetworkRef: a.NetworkRef, InterfaceName: a.InterfaceName, Role: a.Role, ConfigJson: network.Spec.Config}
		} else if a.NetworkRef != "" || a.InterfaceName != "" || a.Role != "" {
			return nil, errors.New("mixed attachment formats")
		}
		if name == "" {
			name = p.DefaultProvider
		}
		socket, ok := p.Providers[name]
		if !ok {
			return nil, fmt.Errorf("unregistered provider %q", name)
		}
		i, found := index[name]
		if !found {
			i = len(groups)
			index[name] = i
			groups = append(groups, group{Socket: socket})
		}
		if resolved != nil {
			groups[i].Attachments = append(groups[i].Attachments, resolved)
			continue
		}
		groups[i].Networks = append(groups[i].Networks, a.Name)
	}
	return groups, nil
}

func (p *provider) target(q *pb.NodeRequest) (netns.NsHandle, error) {
	root, ok := p.Pins[filepath.Dir(q.NetnsPath)]
	if !ok || filepath.Clean(q.NetnsPath) != q.NetnsPath {
		return netns.None(), errors.New("unexpected namespace directory")
	}
	return netns.GetFromPath(filepath.Join(root, filepath.Base(q.NetnsPath)))
}

// Keep ownership independent of Pod/profile availability during teardown.
// Use a persistent state directory so the router can recover after reboot.
type lease struct {
	BootID                  string
	Path                    string
	UID                     string
	Networks                []string
	Attachments             []*pb.ResolvedAttachment
	Groups                  []group
	Attempted               int
	Namespace, Pod, Profile string
}

func (p *provider) leasePath(id string) string { return filepath.Join(p.StateDir, id+".json") }
func (p *provider) save(id string, r lease) error {
	path := p.leasePath(id)
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(path+".tmp", path); err != nil {
		return err
	}
	dir, err := os.Open(p.StateDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (p *provider) claim(q *pb.NodeRequest, r *lease) error {
	data, err := os.ReadFile(p.leasePath(q.SandboxId))
	if err == nil {
		var prev lease
		if json.Unmarshal(data, &prev) != nil || prev.BootID != r.BootID || prev.Path != r.Path || prev.UID != r.UID || prev.Profile != r.Profile || prev.Namespace != r.Namespace || prev.Pod != r.Pod || !sameAttachments(prev.Attachments, r.Attachments) || !slices.Equal(prev.Networks, r.Networks) || !slices.EqualFunc(prev.Groups, r.Groups, func(a, b group) bool {
			return sameAttachments(a.Attachments, b.Attachments) && a.Socket == b.Socket && slices.Equal(a.Networks, b.Networks)
		}) {
			return errors.New("conflicting sandbox lease")
		}
		r.Attempted = prev.Attempted
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, n := range r.Networks {
		if _, e := os.Lstat("/run/netns/" + q.SandboxId + "-" + n); !errors.Is(e, os.ErrNotExist) {
			return errors.New("peer namespace already exists")
		}
	}
	return p.save(q.SandboxId, *r)
}

func (p *provider) PrepareSandbox(ctx context.Context, q *pb.NodeRequest) (_ *pb.Empty, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !idPattern.MatchString(q.SandboxId) {
		return nil, errors.New("invalid sandbox ID")
	}
	r := lease{Path: q.NetnsPath, UID: q.Uid, Namespace: q.Namespace, Pod: q.Pod, Profile: q.Profile}
	networks := p.Networks
	if p.Providers != nil {
		if len(q.Attachments)+len(q.RequiredNetworks) != 0 {
			return nil, errors.New("caller cannot select networks")
		}
		if len(p.Pins) > 0 {
			if _, ok := p.Pins[filepath.Dir(q.NetnsPath)]; !ok || filepath.Clean(q.NetnsPath) != q.NetnsPath {
				return nil, errors.New("unmapped namespace pin")
			}
			boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
			if err != nil {
				return nil, err
			}
			r.BootID = string(boot)
		}
		r.Groups, err = p.resolve(ctx, q)
		if err != nil {
			return nil, err
		}
	} else if len(q.Attachments) > 0 {
		networks, err = p.endpoints(q)
		if err != nil {
			return nil, err
		}
		r.Attachments = q.Attachments
		for _, a := range q.Attachments {
			r.Networks = append(r.Networks, a.InterfaceName)
		}
	} else {
		r.Networks = q.RequiredNetworks
		if len(r.Networks) == 0 {
			return nil, errors.New("empty network set")
		}
		seen := map[string]bool{}
		for _, n := range r.Networks {
			if _, ok := p.Networks[n]; !ok || seen[n] {
				return nil, fmt.Errorf("unsupported or repeated network %q", n)
			}
			seen[n] = true
		}
	}
	if err = p.claim(q, &r); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.rollback)
			defer cancel()
			err = errors.Join(err, p.release(cleanup, q))
		}
	}()
	if len(r.Groups) > 0 {
		for i, g := range r.Groups {
			// Record intent before each call so timeout cleanup includes the in-flight
			// provider and never releases a provider that we have not contacted.
			if i >= r.Attempted {
				r.Attempted = i + 1
				if err = p.save(q.SandboxId, r); err != nil {
					return nil, err
				}
			}
			sub := proto.Clone(q).(*pb.NodeRequest)
			sub.RequiredNetworks = g.Networks
			sub.Attachments = g.Attachments
			if err = call(ctx, g.Socket, sub, false); err != nil {
				return nil, err
			}
		}
		log.Printf("prepared %s via %d providers", q.SandboxId, len(r.Groups))
		return &pb.Empty{}, nil
	}
	ns, err := p.target(q)
	if err != nil {
		return nil, err
	}
	defer ns.Close()
	names := r.Networks
	for _, n := range names {
		peer := q.SandboxId + "-" + n
		if _, e := os.Stat("/run/netns/" + peer); errors.Is(e, os.ErrNotExist) {
			if err = exec.CommandContext(ctx, "ip", "netns", "add", peer).Run(); err != nil {
				return nil, err
			}
		} else if e != nil {
			return nil, e
		}
	}
	svc := service.New(sn.Sandbox{ID: q.SandboxId}, static.Provider{Kind: p.Backend, Networks: networks}, &linux.Attacher{Target: ns, Bridge: p.Bridge, Peer: p.Peer}, p.Backend, names)
	if _, err = svc.Prepare(ctx, &pb.PrepareRequest{SandboxId: q.SandboxId, RequiredNetworks: names}); err != nil {
		return nil, err
	}
	for _, a := range r.Attachments {
		if a.Role == "primary" {
			if err = defaultRoute(ns, a.InterfaceName, networks[a.InterfaceName].Gateway); err != nil {
				return nil, err
			}
		}
	}
	log.Printf("prepared %s %v", q.SandboxId, names)
	return &pb.Empty{}, nil
}

func (p *provider) release(ctx context.Context, q *pb.NodeRequest) error {
	if !idPattern.MatchString(q.SandboxId) {
		return errors.New("invalid sandbox ID")
	}
	path := p.leasePath(q.SandboxId)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var record lease
	if json.Unmarshal(data, &record) != nil || record.Path != q.NetnsPath {
		return errors.New("invalid sandbox lease")
	}
	if len(record.Groups) > 0 {
		var errs error
		if record.Attempted < 0 || record.Attempted > len(record.Groups) {
			return errors.New("invalid provider count")
		}
		for i := record.Attempted - 1; i >= 0; i-- {
			g := record.Groups[i]
			sub := proto.Clone(q).(*pb.NodeRequest)
			sub.RequiredNetworks = g.Networks
			sub.Attachments = g.Attachments
			sub.Uid, sub.Namespace, sub.Pod, sub.Profile = record.UID, record.Namespace, record.Pod, record.Profile
			errs = errors.Join(errs, call(ctx, g.Socket, sub, true))
		}
		if errs != nil {
			return errs
		}
		return os.Remove(path)
	}
	ns, err := p.target(q)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		defer ns.Close()
		a := linux.Attacher{Target: ns}
		s := sn.Sandbox{ID: q.SandboxId}
		owned, e := a.List(ctx, s)
		if e != nil {
			return e
		}
		for _, ep := range owned {
			if !slices.Contains(record.Networks, ep.Network) {
				continue
			}
			if e = a.Detach(ctx, s, ep.Network); e != nil {
				return e
			}
		}
	}
	for _, n := range record.Networks {
		if !linkPattern.MatchString(n) {
			return errors.New("unknown peer")
		}
		peer := q.SandboxId + "-" + n
		if _, e := os.Stat("/run/netns/" + peer); errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e := exec.CommandContext(ctx, "ip", "netns", "del", peer).Run(); e != nil {
			return fmt.Errorf("delete peer: %w", e)
		}
	}
	return os.Remove(path)
}
func (p *provider) ReleaseSandbox(ctx context.Context, q *pb.NodeRequest) (*pb.Empty, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.release(ctx, q); err != nil {
		return nil, err
	}
	log.Printf("released %s", q.SandboxId)
	return &pb.Empty{}, nil
}
