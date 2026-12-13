package main

import (
	"fmt"
	"os"

	"github.com/emersonbusson/civm/internal/civm"
)

const (
	civmGenerationCleanBoundaryCapability = civm.GenerationCleanBoundaryCapability
	civmGenerationCleanBoundaryMarker     = civm.GenerationCleanBoundaryMarker
)

func runCapability(args []string) int {
	if len(args) != 1 || args[0] != civmGenerationCleanBoundaryCapability {
		fmt.Fprintln(os.Stderr, "usage: civmctl capability generation-clean-boundary")
		return exitUsage
	}
	fmt.Println(civmGenerationCleanBoundaryMarker)
	return 0
}
