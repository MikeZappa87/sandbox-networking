// SPDX-License-Identifier: Apache-2.0
package sandboxnet

import (
	"testing"

	"github.com/MikeZappa87/sandbox-networking/api"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

func TestNetworkExtension(t *testing.T) {
	plan := &api.NetworkConfig{RequestId: "request", RequiredNetworks: []string{"build", "data"}}
	raw, err := PackNetworkConfig(plan)
	if err != nil || raw.GetTypeUrl() != "type.googleapis.com/"+NetworkExtension {
		t.Fatalf("pack %v %v", raw, err)
	}
	got, err := UnpackNetworkConfig(raw)
	if err != nil || !proto.Equal(plan, got) {
		t.Fatalf("unpack %v %v", got, err)
	}
	for _, bad := range []proto.Message{
		&api.PrepareRequest{}, &api.NetworkConfig{RequestId: "missing"},
		&api.NetworkConfig{RequiredNetworks: []string{"build"}},
		&api.NetworkConfig{RequestId: "duplicate", RequiredNetworks: []string{"build", "build"}},
		&api.NetworkConfig{RequestId: "empty", RequiredNetworks: []string{""}},
	} {
		value, err := anypb.New(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = UnpackNetworkConfig(value); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}
