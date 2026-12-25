package cli

import (
	"context"
	"flag"
	"io"
	"strings"

	"github.com/aduverger/madeleine/internal/harness/agy"
	"github.com/aduverger/madeleine/internal/madeleine"
)

func runReconcileBackground(
	ctx context.Context,
	args []string,
	diagnostics io.Writer,
	home string,
) int {
	fs := flag.NewFlagSet("reconcile-bg", flag.ContinueOnError)
	fs.SetOutput(diagnostics)
	repo := fs.String("repo", "", "repository worktree root path")
	if err := fs.Parse(args); err != nil {
		return exitInvalidInvocation
	}
	if fs.NArg() != 0 || strings.TrimSpace(*repo) == "" {
		return invalidInvocation(diagnostics, "reconcile-bg requires --repo <path>")
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		return exitSuccess
	}

	res, recErr := service.ReconcileRepository(ctx, strings.TrimSpace(*repo), 0)
	_ = service.Close()
	if recErr == nil && res.Landed > 0 {
		_, _ = agy.RunSummarize(ctx, agy.SummarizeOptions{Home: home})
	}
	return exitSuccess
}
