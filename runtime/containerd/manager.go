// SPDX-License-Identifier: Apache-2.0
package containerd

import (
	"context"
	"errors"
	"time"

	events "github.com/containerd/containerd/api/services/events/v1"
	sb "github.com/containerd/containerd/api/services/sandbox/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	sn "github.com/MikeZappa87/sandbox-networking"
)

type Manager struct {
	c         *grpc.ClientConn
	namespace string
}

func New(path, namespace string) (sn.SandboxManager, error) {
	c, e := grpc.NewClient("unix://"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if e != nil {
		return nil, e
	}
	return &Manager{c, namespace}, nil
}

func (m *Manager) Close() error { return m.c.Close() }

func (m *Manager) scope(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "containerd-namespace", m.namespace)
}

func (m *Manager) List(ctx context.Context) ([]string, error) {
	r, e := sb.NewStoreClient(m.c).List(m.scope(ctx), &sb.StoreListRequest{})
	if e != nil {
		return nil, e
	}
	var ids []string
	for _, s := range r.List {
		ids = append(ids, s.SandboxID)
	}
	return ids, nil
}

func (m *Manager) Get(ctx context.Context, b sn.Sandbox) (sn.Sandbox, error) {
	ctx = m.scope(ctx)
	c := m.c
	store := sb.NewStoreClient(c)
	ctl := sb.NewControllerClient(c)
	r, err := store.Get(ctx, &sb.StoreGetRequest{SandboxID: b.ID})
	if err != nil && status.Code(err) != codes.NotFound {
		return sn.Sandbox{}, err
	}
	controller := b.Controller
	o := sn.Sandbox{ID: b.ID}
	if err == nil {
		s := r.GetSandbox()
		if s.GetSandboxID() != b.ID || s.GetCreatedAt().CheckValid() != nil || s.GetSandboxer() == "" {
			return o, errors.New("incomplete sandbox metadata")
		}
		controller = s.GetSandboxer()
		o.Owner = s.GetCreatedAt().AsTime().UTC().Format(time.RFC3339Nano)
		o.Controller = controller
	} else if controller == "" {
		return o, err
	}
	st, e := ctl.Status(ctx, &sb.ControllerStatusRequest{SandboxID: b.ID, Sandboxer: controller})
	if err != nil && status.Code(e) == codes.NotFound {
		// Recheck the store after runtime lookup. A replacement may have
		// appeared between the first read and the controller call.
		if _, e = store.Get(ctx, &sb.StoreGetRequest{SandboxID: b.ID}); status.Code(e) != codes.NotFound {
			if e == nil {
				return o, errors.New("sandbox appeared during deletion check")
			}
			return o, e
		}
		return sn.Sandbox{ID: b.ID, Absent: true}, nil
	}
	if e != nil {
		return o, e
	}
	if err != nil {
		return o, errors.New("sandbox metadata absent while runtime still present")
	}
	o.Ready = st.GetState() == "SANDBOX_READY"
	return o, nil
}

func (m *Manager) Watch(ctx context.Context, wake chan<- struct{}) {
	ctx = m.scope(ctx)
	c := m.c
	for ctx.Err() == nil {
		stream, err := events.NewEventsClient(c).Subscribe(ctx, &events.SubscribeRequest{Filters: []string{"topic~=^/sandboxes/"}})
		for err == nil {
			_, err = stream.Recv()
			if err == nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
