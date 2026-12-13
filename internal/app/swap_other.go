//go:build linux || freebsd || windows

package app

import (
	"fmt"
	"github.com/spf13/cobra"
)

func runSwap(*cobra.Command) error {
	return withExitCode(ExitInvalidInput, fmt.Errorf("--swap requires macOS"))
}
