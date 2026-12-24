package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aduverger/madeleine/internal/format"
	"github.com/aduverger/madeleine/internal/madeleine"
)

func runEpisode(
	ctx context.Context,
	args []string,
	output, diagnostics io.Writer,
	home string,
) int {
	flags := flag.NewFlagSet("episode", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "usage: madeleine episode <episode-id>")
	}
	positionals, err := parseInterspersedFlags(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitSuccess
		}
		return exitInvalidInvocation
	}
	if len(positionals) != 1 || strings.TrimSpace(positionals[0]) == "" {
		return invalidInvocation(diagnostics, "episode requires <episode-id>")
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		fmt.Fprintf(diagnostics, "open Madeleine service: %v\n", err)
		return exitOperationFailure
	}

	episode, queryErr := service.GetEpisode(ctx, madeleine.EpisodeID(strings.TrimSpace(positionals[0])))
	closeErr := service.Close()
	if queryErr != nil {
		fmt.Fprintf(diagnostics, "get episode: %v\n", queryErr)
		return exitOperationFailure
	}
	if closeErr != nil {
		fmt.Fprintf(diagnostics, "close Madeleine service: %v\n", closeErr)
		return exitOperationFailure
	}

	return writeRendered(output, diagnostics, format.RenderEpisode(episode))
}

func runTranscript(
	ctx context.Context,
	args []string,
	output, diagnostics io.Writer,
	home string,
) int {
	flags := flag.NewFlagSet("transcript", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	query := flags.String("query", "", "optional FTS5 search query within the episode transcript")
	offset := flags.Int("offset", 0, "optional non-negative entry offset for sequential paging")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "usage: madeleine transcript <episode-id> [--query <q>] [--offset <n>]")
	}
	positionals, err := parseInterspersedFlags(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitSuccess
		}
		return exitInvalidInvocation
	}
	if len(positionals) != 1 || strings.TrimSpace(positionals[0]) == "" {
		return invalidInvocation(diagnostics, "transcript requires <episode-id>")
	}
	if *offset < 0 {
		return invalidInvocation(diagnostics, "offset must be non-negative")
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		fmt.Fprintf(diagnostics, "open Madeleine service: %v\n", err)
		return exitOperationFailure
	}

	view, queryErr := service.GetTranscript(ctx, madeleine.TranscriptRequest{
		EpisodeID: madeleine.EpisodeID(strings.TrimSpace(positionals[0])),
		Query:     *query,
		Offset:    *offset,
	})
	closeErr := service.Close()
	if queryErr != nil {
		fmt.Fprintf(diagnostics, "get transcript: %v\n", queryErr)
		return exitOperationFailure
	}
	if closeErr != nil {
		fmt.Fprintf(diagnostics, "close Madeleine service: %v\n", closeErr)
		return exitOperationFailure
	}

	rendered, _ := format.RenderTranscript(view)
	return writeRendered(output, diagnostics, rendered)
}

func runSearch(
	ctx context.Context,
	args []string,
	output, diagnostics io.Writer,
	home string,
) int {
	flags := flag.NewFlagSet("search", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	pathFlag := flags.String("path", "", "optional file path to scope search")
	repoFlag := flags.String("repo", "", "optional Git repository root (defaults to current working directory)")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "usage: madeleine search <query> [--path <file>] [--repo <dir>]")
	}
	positionals, err := parseInterspersedFlags(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitSuccess
		}
		return exitInvalidInvocation
	}
	if len(positionals) != 1 || strings.TrimSpace(positionals[0]) == "" {
		return invalidInvocation(diagnostics, "search requires <query>")
	}

	targetPath := strings.TrimSpace(*pathFlag)
	repoRoot := strings.TrimSpace(*repoFlag)
	if targetPath != "" {
		if repoRoot == "" && !filepath.IsAbs(targetPath) {
			wd, wdErr := os.Getwd()
			if wdErr != nil {
				fmt.Fprintf(diagnostics, "resolve working directory: %v\n", wdErr)
				return exitOperationFailure
			}
			targetPath = filepath.Join(wd, targetPath)
		}
	} else if repoRoot == "" {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			fmt.Fprintf(diagnostics, "resolve working directory: %v\n", wdErr)
			return exitOperationFailure
		}
		repoRoot = wd
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		fmt.Fprintf(diagnostics, "open Madeleine service: %v\n", err)
		return exitOperationFailure
	}

	result, queryErr := service.SearchEpisodes(ctx, madeleine.SearchRequest{
		RepositoryRoot: repoRoot,
		Path:           targetPath,
		Query:          positionals[0],
	})
	closeErr := service.Close()
	if queryErr != nil {
		fmt.Fprintf(diagnostics, "search episodes: %v\n", queryErr)
		return exitOperationFailure
	}
	if closeErr != nil {
		fmt.Fprintf(diagnostics, "close Madeleine service: %v\n", closeErr)
		return exitOperationFailure
	}

	return writeRendered(output, diagnostics, format.RenderSearch(result))
}

func writeRendered(output, diagnostics io.Writer, rendered string) int {
	if _, err := fmt.Fprintln(output, rendered); err != nil {
		fmt.Fprintf(diagnostics, "write output: %v\n", err)
		return exitOperationFailure
	}
	return exitSuccess
}

func parseInterspersedFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positionals []string
	remaining := args
	for len(remaining) > 0 {
		if err := fs.Parse(remaining); err != nil {
			return nil, err
		}
		tail := fs.Args()
		if len(tail) == 0 {
			break
		}
		consumed := len(remaining) - len(tail)
		if consumed > 0 && remaining[consumed-1] == "--" {
			positionals = append(positionals, tail...)
			break
		}
		positionals = append(positionals, tail[0])
		remaining = tail[1:]
	}
	return positionals, nil
}
