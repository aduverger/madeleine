package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/aduverger/madeleine/internal/rpc"
)

const (
	exitSuccess           = 0
	exitOperationFailure  = 1
	exitInvalidInvocation = 2
)

func Main(build BuildInfo) int {
	return run(
		context.Background(),
		os.Args[1:],
		os.Stdin,
		os.Stdout,
		os.Stderr,
		os.Getenv("MADELEINE_HOME"),
		currentBuildInfo(build.Version, build.Commit),
	)
}

func run(
	ctx context.Context,
	args []string,
	input io.Reader,
	output, diagnostics io.Writer,
	home string,
	build BuildInfo,
) int {
	if len(args) == 0 {
		return invalidInvocation(diagnostics, "command is required")
	}

	switch args[0] {
	case "version":
		if len(args) != 1 {
			return invalidInvocation(diagnostics, "version accepts no arguments")
		}
		return runVersion(output, diagnostics, build)
	case "rpc":
		if len(args) != 2 {
			return invalidInvocation(diagnostics, "rpc requires exactly one method")
		}
		outcome := rpc.Run(ctx, args[1], input, output, diagnostics, home)
		return rpcExitCode(outcome)
	case "doctor":
		return runDoctor(ctx, args[1:], output, diagnostics, home, build)
	case "status":
		return runStatus(ctx, args[1:], output, diagnostics, home)
	case "episode":
		return runEpisode(ctx, args[1:], output, diagnostics, home)
	case "transcript":
		return runTranscript(ctx, args[1:], output, diagnostics, home)
	case "history":
		return runHistory(ctx, args[1:], output, diagnostics, home)
	case "search":
		return runSearch(ctx, args[1:], output, diagnostics, home)
	case "mcp":
		return runMCP(ctx, args[1:], input, output, diagnostics, home, build)
	case "hook":
		return runHook(ctx, args[1:], input, output, diagnostics, home)
	case "summarize":
		return runSummarize(ctx, args[1:], diagnostics, home)
	case "reconcile-bg":
		return runReconcileBackground(ctx, args[1:], diagnostics, home)
	default:
		return invalidInvocation(diagnostics, fmt.Sprintf("unknown command %q", args[0]))
	}
}

func rpcExitCode(outcome rpc.Outcome) int {
	switch outcome {
	case rpc.OutcomeSuccess:
		return exitSuccess
	case rpc.OutcomeInvalidRequest:
		return exitInvalidInvocation
	default:
		return exitOperationFailure
	}
}

func invalidInvocation(diagnostics io.Writer, message string) int {
	fmt.Fprintf(diagnostics, "madeleine: %s\n", message)
	return exitInvalidInvocation
}

func writeJSONEnvelope(output io.Writer, result any) error {
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(struct {
		ProtocolVersion int  `json:"protocol_version"`
		OK              bool `json:"ok"`
		Result          any  `json:"result,omitempty"`
	}{
		ProtocolVersion: rpc.ProtocolVersion,
		OK:              true,
		Result:          result,
	})
}
