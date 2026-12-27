// SPDX-License-Identifier: Apache-2.0
// Command sandbox-cri-gate is a lab-only CRI v1 proxy for a trusted node.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	v1 "k8s.io/cri-api/pkg/apis/runtime/v1"

	sn "github.com/MikeZappa87/sandbox-networking"
	"github.com/MikeZappa87/sandbox-networking/internal/kube"
)

const annotation = "networking.sandbox.io/profile"

type gate struct {
	upstream     *grpc.ClientConn
	dir, allowed string
	get          func(context.Context, string, any) error
}

type meta struct {
	UID, Name, Namespace string
	Annotations          map[string]string
	DeletionTimestamp    *string
}

var valid = regexp.MustCompile("^[a-z0-9][-a-z0-9.]*$")
var link = regexp.MustCompile("^[a-z][a-z0-9-]{0,14}$")

func (g gate) prepare(ctx context.Context, r *v1.CreateContainerRequest) error {
	id := r.GetPodSandboxId()
	resp, err := v1.NewRuntimeServiceClient(g.upstream).PodSandboxStatus(ctx, &v1.PodSandboxStatusRequest{PodSandboxId: id})
	if err != nil {
		return err
	}
	return g.check(ctx, r, resp.GetStatus())
}

// check uses the runtime's snapshot, avoiding a recursive call into CRI.
func (g gate) check(ctx context.Context, r *v1.CreateContainerRequest, s *v1.PodSandboxStatus) error {
	id := r.GetPodSandboxId()
	requested, has := r.GetSandboxConfig().GetAnnotations()[annotation]
	profile, selected := s.GetAnnotations()[annotation]
	if s == nil || id == "" || s.Id != id {
		return errors.New("sandbox identity unavailable")
	}
	if !has && !selected {
		return nil
	}
	m := s.Metadata
	if !has || !selected || requested != profile || !valid.MatchString(profile) || m == nil || !valid.MatchString(m.Namespace) || !valid.MatchString(m.Name) || m.Namespace+"/"+profile != g.allowed || m.Uid == "" || m.Uid != r.GetSandboxConfig().GetMetadata().GetUid() || s.CreatedAt <= 0 || s.State != v1.PodSandboxState_SANDBOX_READY || filepath.Base(id) != id || id == "." || id == ".." {
		return errors.New("unapproved profile or inconsistent sandbox")
	}
	var pod struct {
		Metadata meta
		Spec     struct {
			PodNetwork  string
			HostNetwork bool
		}
	}
	if err := g.get(ctx, "/api/v1/namespaces/"+m.Namespace+"/pods/"+m.Name, &pod); err != nil {
		return err
	}
	p := pod.Metadata
	if p.UID != m.Uid || p.Namespace != m.Namespace || p.Name != m.Name || p.DeletionTimestamp != nil || p.Annotations[annotation] != profile || pod.Spec.PodNetwork != "Isolated" || pod.Spec.HostNetwork {
		return errors.New("live Pod must match isolated sandbox")
	}
	var plan struct {
		Metadata meta
		Spec     struct{ Attachments []struct{ Name string } }
	}
	if err := g.get(ctx, "/apis/networking.sandbox.io/v1alpha1/namespaces/"+m.Namespace+"/networkprofiles/"+profile, &plan); err != nil {
		return err
	}
	if plan.Metadata.Name != profile || plan.Metadata.Namespace != m.Namespace || plan.Metadata.DeletionTimestamp != nil || len(plan.Spec.Attachments) == 0 || len(plan.Spec.Attachments) > 16 {
		return errors.New("invalid network profile")
	}
	var names []string
	seen := map[string]bool{}
	for _, a := range plan.Spec.Attachments {
		if seen[a.Name] || !link.MatchString(a.Name) {
			return errors.New("invalid or duplicate attachment")
		}
		seen[a.Name] = true
		names = append(names, a.Name)
	}
	c, err := sn.NewClient(filepath.Join(g.dir, id+".sock"), id)
	if err != nil {
		return err
	}
	defer c.Close()
	owner := m.Uid + "@" + time.Unix(0, s.CreatedAt).UTC().Format(time.RFC3339Nano)
	_, err = c.Prepare(metadata.AppendToOutgoingContext(ctx, "sandboxnet-owner", owner), names...)
	return err
}

// CRI v1 calls have one request and either one or a stream of replies.
// Empty preserves unknown protobuf fields for methods we do not interpret.
func (g gate) forward(_ any, down grpc.ServerStream) error {
	method, _ := grpc.MethodFromServerStream(down)
	if !strings.HasPrefix(method, "/runtime.v1.RuntimeService/") && !strings.HasPrefix(method, "/runtime.v1.ImageService/") {
		return status.Error(codes.Unimplemented, "CRI v1 only")
	}
	ctx := down.Context()
	var req any = &emptypb.Empty{}
	create := method == "/runtime.v1.RuntimeService/CreateContainer"
	if create {
		req = &v1.CreateContainerRequest{}
	}
	if err := down.RecvMsg(req); err != nil {
		return err
	}
	if create {
		q, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := g.prepare(q, req.(*v1.CreateContainerRequest))
		cancel()
		if err != nil {
			return status.Errorf(codes.FailedPrecondition, "sandbox networking: %v", err)
		}
	}
	stream, err := g.upstream.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, method)
	if err != nil {
		return err
	}
	if err = stream.SendMsg(req); err != nil && err != io.EOF {
		return err
	}
	if err = stream.CloseSend(); err != nil {
		return err
	}
	for {
		reply := new(emptypb.Empty)
		err = stream.RecvMsg(reply)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err = down.SendMsg(reply); err != nil {
			return err
		}
	}
}

func main() {

	listen := flag.String("listen", "", "private absolute Unix socket")
	runtime := flag.String("runtime", "", "upstream CRI socket")
	dir := flag.String("providers", "", "trusted directory of <sandbox-id>.sock providers")
	allowed := flag.String("allow", "", "approved namespace/profile")
	flag.Parse()
	if !filepath.IsAbs(*listen) || !filepath.IsAbs(*runtime) || !filepath.IsAbs(*dir) || *allowed == "" || *listen == *runtime {
		log.Fatal("require distinct absolute sockets, provider directory and allowed namespace/profile")
	}
	lookup, err := kube.Reader()
	if err != nil {
		log.Fatal(err)
	}
	g := gate{dir: *dir, allowed: *allowed, get: lookup}

	conn, err := grpc.NewClient("unix://"+*runtime, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	g.upstream = conn

	l, err := net.Listen("unix", *listen)
	if err != nil {
		log.Fatal(err)
	}
	defer l.Close()
	if err = os.Chmod(*listen, 0600); err != nil {
		log.Fatal(err)
	}

	log.Fatal(grpc.NewServer(grpc.UnknownServiceHandler(g.forward)).Serve(l))
}
