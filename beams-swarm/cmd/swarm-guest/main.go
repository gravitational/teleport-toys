package main

import (
	"os"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/swarm"
)

func main() {
	os.Exit(swarm.RunGuest(os.Args[1:]))
}
