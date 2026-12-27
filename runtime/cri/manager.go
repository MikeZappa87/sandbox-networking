// SPDX-License-Identifier: Apache-2.0
// Package cri discovers pod sandboxes through the Kubernetes CRI v1 API.
package cri

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	v1 "k8s.io/cri-api/pkg/apis/runtime/v1"

	sn "github.com/MikeZappa87/sandbox-networking"
)

type Manager struct {
	conn      *grpc.ClientConn
	client    v1.RuntimeServiceClient
	namespace string
}

func New(path, namespace string) (sn.SandboxManager, error) {
	c, e := grpc.NewClient("unix://"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if e != nil {
		return nil, e
	}
	return &Manager{c, v1.NewRuntimeServiceClient(c), namespace}, nil
}

func (m *Manager) Close() error { return m.conn.Close() }

func (m *Manager) List(ctx context.Context) ([]string, error) {
	r, e := m.client.ListPodSandbox(ctx, &v1.ListPodSandboxRequest{})
	if e != nil {
		return nil, e
	}
	var ids []string
	for _, s := range r.Items {
		if s.Metadata.GetNamespace() == m.namespace {
			ids = append(ids, s.Id)
		}
	}
	return ids, nil
}

func (m *Manager) Get(ctx context.Context, b sn.Sandbox) (sn.Sandbox, error) {
	r, e := m.client.PodSandboxStatus(ctx, &v1.PodSandboxStatusRequest{PodSandboxId: b.ID})
	if status.Code(e) == codes.NotFound {
		// CRI runtimes may still have an entry while the pod is stopping.
		all, err := m.client.ListPodSandbox(ctx, &v1.ListPodSandboxRequest{})
		if err != nil {
			return sn.Sandbox{}, err
		}
		for _, s := range all.Items {
			if s.Id == b.ID {
				return sn.Sandbox{}, errors.New("CRI still lists sandbox")
			}
		}
		return sn.Sandbox{ID: b.ID, Absent: true}, nil
	}
	if e != nil {
		return sn.Sandbox{}, e
	}
	s := r.GetStatus()
	if s == nil || s.Id != b.ID || s.CreatedAt <= 0 || s.Metadata.GetNamespace() != m.namespace || s.Metadata.GetUid() == "" {
		return sn.Sandbox{}, errors.New("incomplete or mismatched CRI identity")
	}
	return sn.Sandbox{ID: b.ID, Owner: s.Metadata.Uid + "@" + time.Unix(0, s.CreatedAt).UTC().Format(time.RFC3339Nano), Controller: "cri", Ready: s.State == v1.PodSandboxState_SANDBOX_READY}, nil
}

func (m *Manager) Watch(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		stream, e := m.client.GetContainerEvents(ctx, &v1.GetEventsRequest{})
		for e == nil {
			var event *v1.ContainerEventResponse
			event, e = stream.Recv()
			if e == nil && event.GetPodSandboxStatus().GetMetadata().GetNamespace() == m.namespace {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
		if status.Code(e) == codes.Unimplemented {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
