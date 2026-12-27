//go:build !nocontainerd

// SPDX-License-Identifier: Apache-2.0
package main

import "github.com/MikeZappa87/sandbox-networking/runtime/containerd"

func init() { managers["containerd"] = containerd.New }
