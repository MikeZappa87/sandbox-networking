// SPDX-License-Identifier: Apache-2.0
// Package kube reads authorized Kubernetes resources with client-go credentials.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Reader uses client-go to manage the service account CA and rotating bearer token.
func Reader() (func(context.Context, string, any) error, error) {
	var cfg *rest.Config
	var err error
	if path := os.Getenv("KUBECONFIG"); path != "" {
		cfg, err = clientcmd.BuildConfigFromFlags("", path)
	} else {
		cfg, err = rest.InClusterConfig()
	}
	if err != nil {
		return nil, err
	}
	return reader(cfg)
}
func reader(cfg *rest.Config) (func(context.Context, string, any) error, error) {
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, path string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.Host, "/")+path, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("read %s: %s", path, resp.Status)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}, nil
}
