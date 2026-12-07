package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/aduverger/madeleine/internal/harness/agy"
)

func runHook(
	ctx context.Context,
	args []string,
	input io.Reader,
	output, diagnostics io.Writer,
	home string,
) int {
	if len(args) != 1 {
		return invalidInvocation(diagnostics, "hook requires a harness name (supported: agy)")
	}
	switch args[0] {
	case "agy":
		agy.RunHook(ctx, input, output, agy.HookOptions{Home: home})
		return exitSuccess
	default:
		return invalidInvocation(diagnostics, fmt.Sprintf("unsupported hook harness %q", args[0]))
	}
}
