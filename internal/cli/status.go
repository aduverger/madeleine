package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/aduverger/madeleine/internal/madeleine"
	"github.com/aduverger/madeleine/internal/rpc"
)

func runStatus(
	ctx context.Context,
	args []string,
	output, diagnostics io.Writer,
	home string,
) int {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	jsonOutput := flags.Bool("json", false, "emit structured JSON")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "usage: madeleine status [--json]")
	}
	if err := flags.Parse(args); err != nil {
		return exitInvalidInvocation
	}
	if flags.NArg() != 0 {
		return invalidInvocation(diagnostics, "status accepts no positional arguments")
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		fmt.Fprintf(diagnostics, "open Madeleine service: %v\n", err)
		return exitOperationFailure
	}

	summary, statusErr := service.Status(ctx)
	closeErr := service.Close()
	if statusErr != nil {
		fmt.Fprintf(diagnostics, "read Madeleine status: %v\n", statusErr)
		return exitOperationFailure
	}
	if closeErr != nil {
		fmt.Fprintf(diagnostics, "close Madeleine service: %v\n", closeErr)
		return exitOperationFailure
	}

	var writeErr error
	if *jsonOutput {
		writeErr = rpc.WriteSuccessResponse(output, summary)
	} else {
		_, writeErr = fmt.Fprintf(
			output,
			"repositories: %d\nconversations: %d\nepisodes: %d published, %d pending\ncommits: %d landed, %d unlanded\n",
			summary.Repositories,
			summary.Conversations,
			summary.PublishedEpisodes,
			summary.PendingEpisodes,
			summary.LandedCommits,
			summary.UnlandedCommits,
		)
	}
	if writeErr != nil {
		fmt.Fprintf(diagnostics, "write status: %v\n", writeErr)
		return exitOperationFailure
	}
	return exitSuccess
}
