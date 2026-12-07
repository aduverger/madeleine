package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/aduverger/madeleine/internal/harness/agy"
)

func runSummarize(
	ctx context.Context,
	args []string,
	diagnostics io.Writer,
	home string,
) int {
	fs := flag.NewFlagSet("summarize", flag.ContinueOnError)
	fs.SetOutput(diagnostics)
	harness := fs.String("harness", "", "harness summarizer backend (agy)")
	model := fs.String("model", "", "optional summary model override")
	if err := fs.Parse(args); err != nil {
		return exitInvalidInvocation
	}
	if fs.NArg() != 0 {
		return invalidInvocation(diagnostics, "summarize does not accept positional arguments")
	}

	switch strings.TrimSpace(*harness) {
	case "agy":
		if _, err := agy.RunSummarize(ctx, agy.SummarizeOptions{
			Home:  home,
			Model: *model,
		}); err != nil {
			fmt.Fprintf(diagnostics, "summarize agy: %v\n", err)
			return exitOperationFailure
		}
		return exitSuccess
	case "":
		return invalidInvocation(diagnostics, "summarize requires --harness agy")
	default:
		return invalidInvocation(diagnostics, fmt.Sprintf("unsupported summarize harness %q", *harness))
	}
}
