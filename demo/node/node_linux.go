// SPDX-License-Identifier: Apache-2.0
// Package node runs the shim client, profile router or static backend.
package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	pb "github.com/MikeZappa87/sandbox-networking/api"
	shim "github.com/MikeZappa87/sandbox-networking/api/shim"
)

const annotation = "networking.sandbox.io/profile"

var idPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$")
var namePattern = regexp.MustCompile("^[a-z0-9][-a-z0-9.]*$")
var linkPattern = regexp.MustCompile("^[a-z][a-z0-9-]{0,14}$")

func decode(r io.Reader, q *pb.NodeRequest) error {
	var a map[string]string
	if err := json.NewDecoder(r).Decode(&a); err != nil {
		return err
	}
	return identity(a, q)
}
func identity(a map[string]string, q *pb.NodeRequest) error {
	if a["io.kubernetes.cri.sandbox-id"] != q.SandboxId || a["io.kubernetes.cri.container-type"] != "sandbox" {
		return errors.New("invalid sandbox identity")
	}
	q.Namespace = a["io.kubernetes.cri.sandbox-namespace"]
	q.Pod = a["io.kubernetes.cri.sandbox-name"]
	q.Uid = a["io.kubernetes.cri.sandbox-uid"]
	q.Profile = a[annotation]
	if !namePattern.MatchString(q.Namespace) || !namePattern.MatchString(q.Pod) || q.Uid == "" || !namePattern.MatchString(q.Profile) {
		return errors.New("missing or invalid Pod identity or profile")
	}
	return nil
}

func serve(path string) error {
	p, err := loadConfig(path)
	if err != nil {
		return err
	}
	socket := p.Socket
	if err = os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		return err
	}
	if err = os.MkdirAll(p.StateDir, 0700); err != nil {
		return err
	}
	lock, err := os.Open(p.StateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	socketLock, err := os.OpenFile(socket+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer socketLock.Close()
	if err = unix.Flock(int(socketLock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	if st, e := os.Lstat(socket); e == nil && st.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(socket); err != nil {
			return err
		}
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer l.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	server := grpc.NewServer()
	pb.RegisterNodeProviderServer(server, p)
	if p.Providers != nil {
		shim.RegisterSandboxProviderServer(server, &shimRouter{p: p})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h := health.NewServer()
		healthpb.RegisterHealthServer(server, h)
		h.SetServingStatus(shim.SandboxProvider_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
		defer h.Shutdown()
		if p.RegistrationSocket != "" {
			go registerProvider(ctx, p.RegistrationSocket, p.Socket, p.PrimaryNetwork)
		}
		if len(p.Pins) > 0 {
			go p.recoverLeases(ctx)
		}
	}
	return server.Serve(l)
}

func call(ctx context.Context, socket string, q *pb.NodeRequest, release bool) error {
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	c := pb.NewNodeProviderClient(conn)
	if release {
		_, err = c.ReleaseSandbox(ctx, q)
	} else {
		_, err = c.PrepareSandbox(ctx, q)
	}
	return err
}

// Run dispatches the reference node command.
func Run(args []string) error {
	if len(args) == 2 && args[0] == "serve" {
		return serve(args[1])
	}
	if len(args) != 5 || !idPattern.MatchString(args[1]) || !filepath.IsAbs(args[2]) || !filepath.IsAbs(args[3]) {
		return errors.New("expected serve CONFIG or prepare|release ID NETNS SOCKET TIMEOUT")
	}
	timeout, err := time.ParseDuration(args[4])
	if err != nil || timeout <= 0 {
		return errors.New("invalid deadline")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	q := &pb.NodeRequest{SandboxId: args[1], NetnsPath: args[2]}
	switch args[0] {
	case "prepare":
		if err = decode(os.Stdin, q); err != nil {
			return err
		}
	case "release":
	default:
		return fmt.Errorf("unknown operation %q", args[0])
	}
	return call(ctx, args[3], q, args[0] == "release")
}
