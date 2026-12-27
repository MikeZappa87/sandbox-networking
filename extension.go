// SPDX-License-Identifier: Apache-2.0
package sandboxnet

import (
	"errors"
	"github.com/MikeZappa87/sandbox-networking/api"
	"google.golang.org/protobuf/types/known/anypb"
)

const NetworkExtension = "sandboxnet.v1.NetworkConfig"

func PackNetworkConfig(plan *api.NetworkConfig) (*anypb.Any, error) {
	if err := validatePlan(plan); err != nil {
		return nil, err
	}
	return anypb.New(plan)
}

func UnpackNetworkConfig(value *anypb.Any) (*api.NetworkConfig, error) {
	plan := new(api.NetworkConfig)
	if value == nil {
		return nil, errors.New("missing network extension")
	}
	if err := value.UnmarshalTo(plan); err != nil {
		return nil, err
	}
	if err := validatePlan(plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func validatePlan(plan *api.NetworkConfig) error {
	if plan.GetRequestId() == "" || len(plan.GetRequiredNetworks()) == 0 {
		return errors.New("request ID and networks required")
	}
	seen := map[string]bool{}
	for _, name := range plan.RequiredNetworks {
		if name == "" || seen[name] {
			return errors.New("empty or duplicate network")
		}
		seen[name] = true
	}
	return nil
}
