// SPDX-License-Identifier: Apache-2.0
// Command sandboxnet-node runs the reference router and static backend.
package main

import (
	"log"
	"os"

	"github.com/MikeZappa87/sandbox-networking/demo/node"
)

func main() {
	if err := node.Run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
