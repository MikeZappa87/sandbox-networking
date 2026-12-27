// SPDX-License-Identifier: Apache-2.0
package cri

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	v1 "k8s.io/cri-api/pkg/apis/runtime/v1"

	sn "github.com/MikeZappa87/sandbox-networking"
)

type fake struct {
	v1.RuntimeServiceClient
	status          *v1.PodSandboxStatus
	items           []*v1.PodSandbox
	getErr, listErr error
}

func (f *fake) PodSandboxStatus(context.Context, *v1.PodSandboxStatusRequest, ...grpc.CallOption) (*v1.PodSandboxStatusResponse, error) {
	return &v1.PodSandboxStatusResponse{Status: f.status}, f.getErr
}
func (f *fake) ListPodSandbox(context.Context, *v1.ListPodSandboxRequest, ...grpc.CallOption) (*v1.ListPodSandboxResponse, error) {
	return &v1.ListPodSandboxResponse{Items: f.items}, f.listErr
}

func TestAbsenceRequiresConfirmation(t *testing.T) {
	f := &fake{getErr: status.Error(codes.NotFound, "removed")}
	m := Manager{client: f, namespace: "ns"}
	b := sn.Sandbox{ID: "full"}
	check := func(absent, fail bool) {
		t.Helper()
		s, err := m.Get(t.Context(), b)
		if s.Absent != absent || (err != nil) != fail {
			t.Fatalf("result %+v, err %v", s, err)
		}
	}
	check(true, false)
	f.listErr = status.Error(codes.Unavailable, "offline")
	check(false, true)
	f.listErr = nil
	f.items = []*v1.PodSandbox{{Id: b.ID}}
	check(false, true)
	f.items = nil
	f.getErr = status.Error(codes.Unavailable, "offline")
	check(false, true)
	f.getErr = nil
	f.status = &v1.PodSandboxStatus{Id: b.ID, CreatedAt: 1, Metadata: &v1.PodSandboxMetadata{Namespace: "other", Uid: "uid"}}
	check(false, true)
	f.status.Metadata.Namespace = "ns"
	check(false, false)
	f.status.Id = "full-id"
	check(false, true)
}
