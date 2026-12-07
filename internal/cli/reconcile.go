package cli

import (
	"context"
	"flag"
	"io"
	"strings"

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
	defer service.Close()

	_, _ = service.ReconcileRepository(ctx, madeleine.ReconcileRepositoryRequest{
		RepositoryRoot: strings.TrimSpace(*repo),
	})
	return exitSuccess
}
