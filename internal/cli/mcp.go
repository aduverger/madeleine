package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/aduverger/madeleine/internal/madeleine"
	"github.com/aduverger/madeleine/internal/mcp"
)

func runMCP(
	ctx context.Context,
	args []string,
	input io.Reader,
	output, diagnostics io.Writer,
	home string,
	build BuildInfo,
) int {
	if len(args) != 0 {
		return invalidInvocation(diagnostics, "mcp accepts no arguments")
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		fmt.Fprintf(diagnostics, "open Madeleine service: %v\n", err)
		return exitOperationFailure
	}

	workDir, _ := os.Getwd()
	server := mcp.NewServer(service, formatVersion(build), workDir)
	serveErr := server.Serve(ctx, input, output)
	closeErr := service.Close()
	if serveErr != nil {
		fmt.Fprintf(diagnostics, "serve MCP: %v\n", serveErr)
		return exitOperationFailure
	}
	if closeErr != nil {
		fmt.Fprintf(diagnostics, "close Madeleine service: %v\n", closeErr)
		return exitOperationFailure
	}
	return exitSuccess
}
