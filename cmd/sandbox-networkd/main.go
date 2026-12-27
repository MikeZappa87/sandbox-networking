// SPDX-License-Identifier: Apache-2.0

// Command sandbox-networkd reconciles a single exclusively owned sandbox.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	bolt "go.etcd.io/bbolt"
	"google.golang.org/grpc/metadata"

	sandboxnet "github.com/MikeZappa87/sandbox-networking"
	"github.com/MikeZappa87/sandbox-networking/runtime/cri"
	"github.com/MikeZappa87/sandbox-networking/runtime/standalone"
)

type factory func(string, string) (sandboxnet.SandboxManager, error)

var managers = map[string]factory{"cri": cri.New, "standalone": standalone.New}

func observe(ctx context.Context, m sandboxnet.SandboxManager, b binding) (observation, error) {
	s, e := m.Get(ctx, sandboxnet.Sandbox{ID: b.ID, Controller: b.Controller, Owner: b.Owner})
	return observation{owner: s.Owner, controller: s.Controller, ready: s.Ready, absent: s.Absent}, e
}

func run() error {
	var b binding
	defaultManager := "cri"
	if managers["containerd"] != nil {
		defaultManager = "containerd"
	}
	flag.StringVar(&b.Manager, "manager", defaultManager, "containerd, cri or standalone")
	flag.StringVar(&b.Address, "address", "", "runtime socket or namespace directory")
	flag.StringVar(&b.Namespace, "namespace", "", "runtime scope")
	flag.StringVar(&b.ID, "id", "", "sandbox ID")
	flag.StringVar(&b.Owner, "owner", "", "incarnation from identity")
	flag.StringVar(&b.Socket, "socket", "", "provider socket")
	state := flag.String("state", "", "private bbolt file")
	interval := flag.Duration("interval", 5*time.Second, "reconciliation period")
	grace := flag.Duration("grace", 15*time.Second, "minimum confirmed absence")
	flag.Parse()
	op := flag.Arg(0)
	if *interval <= 0 || *grace <= 0 {
		return errors.New("positive interval and grace required")
	}
	var db *bolt.DB
	if op != "identity" && op != "list" {
		if !filepath.IsAbs(*state) {
			return errors.New("absolute state path required")
		}
		var err error
		db, err = bolt.Open(*state, 0600, &bolt.Options{Timeout: time.Second})
		if err != nil {
			return err
		}
		defer db.Close()
		switch op {
		case "resume":
			b, err = load(db)
			if err != nil {
				return err
			}
			if b.Owner == "" || b.Retired {
				return errors.New("no active enrollment")
			}
		case "manage":
			if flag.NArg() < 2 || b.Owner == "" {
				return errors.New("specify owner and desired networks or --none")
			}
			b.Desired = flag.Args()[1:]
			if len(b.Desired) == 1 && b.Desired[0] == "--none" {
				b.Desired = nil
			}
		default:
			return errors.New("expected identity, manage or resume")
		}
	}
	if b.Manager == "" {
		b.Manager = "containerd"
	}
	if !filepath.IsAbs(b.Address) || b.Namespace == "" || (op != "list" && b.ID == "") {
		return errors.New("address, namespace and id required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	newManager := managers[b.Manager]
	if newManager == nil {
		return fmt.Errorf("unsupported manager %q", b.Manager)
	}
	c, err := newManager(b.Address, b.Namespace)
	if err != nil {
		return err
	}
	defer c.Close()
	if op == "list" {
		q, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		ids, e := c.List(q)
		if e != nil {
			return e
		}
		for _, id := range ids {
			fmt.Println(id)
		}
		return nil
	}
	if op == "identity" {
		q, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		o, e := observe(q, c, b)
		if e != nil {
			return e
		}
		if !o.ready {
			return errors.New("sandbox not ready")
		}
		fmt.Println(o.owner)
		return nil
	}
	p, err := sandboxnet.NewClient(b.Socket, b.ID)
	if err != nil {
		return err
	}
	defer p.Close()
	providerCtx := func(q context.Context) context.Context {
		return metadata.NewOutgoingContext(q, metadata.Pairs("sandboxnet-owner", b.Owner))
	}
	if op == "manage" {
		q, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		o, e := observe(q, c, b)
		if e != nil {
			return e
		}
		caps, e := p.Capabilities(providerCtx(q))
		if e != nil {
			return e
		}
		if _, e = p.List(providerCtx(q)); e != nil {
			return e
		}
		if e = enroll(db, b, o, caps.Networks); e != nil {
			return e
		}
		b.Controller = o.controller
	}
	m := monitor{
		db: db, b: b, grace: *grace,
		observe: func(q context.Context) (observation, error) { return observe(q, c, b) },
		apply:   func(q context.Context, n ...string) error { return p.Reconcile(providerCtx(q), n...) },
	}
	wake := make(chan struct{}, 1)
	go c.Watch(ctx, wake)
	timer := time.NewTicker(*interval)
	defer timer.Stop()
	for {
		q, stop := context.WithTimeout(ctx, 5*time.Second)
		done, e := m.step(q, time.Now())
		stop()
		if e != nil {
			log.Printf("reconcile %s: %v", b.ID, e)
		}
		if done {
			log.Printf("retired %s", b.ID)
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		case <-wake:
		}
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
