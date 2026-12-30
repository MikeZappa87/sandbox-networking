// SPDX-License-Identifier: Apache-2.0
package node

import (
	"context"
	"log"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	shim "github.com/MikeZappa87/sandbox-networking/api/shim"
)

// Keep serving release calls while containerd restarts. Registration only
// determines whether a new sandbox can select this router.
func registerProvider(ctx context.Context, registry, socket string, primary bool) {
	name := strings.TrimSuffix(filepath.Base(socket), ".sock")
	target := url.URL{Scheme: "unix", Path: registry}
	conn, err := grpc.NewClient(target.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Printf("registration client: %v", err)
		return
	}
	defer func() {
		if err := conn.Close(); err != nil {
			log.Printf("registration close: %v", err)
		}
	}()
	client := shim.NewProviderRegistrationClient(conn)
	delay := time.Second
	for ctx.Err() == nil {
		stream, err := client.Register(ctx, &shim.RegisterRequest{Name: name, PrimaryNetwork: primary}, grpc.WaitForReady(true))
		if err == nil {
			if _, err = stream.Recv(); err == nil {
				log.Printf("registered sandbox provider %s", name)
				delay = time.Second
				for err == nil {
					_, err = stream.Recv()
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("registration for %s ended: %v", name, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}
