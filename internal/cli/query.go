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
	episodeID := madeleine.EpisodeID(strings.TrimSpace(positionals[0]))

	return runQuery(ctx, home, output, diagnostics, "get episode", func(service *madeleine.Service) (string, error) {
		episode, err := service.GetEpisode(ctx, episodeID)
		if err != nil {
			return "", err
		}
		return format.RenderEpisode(episode), nil
	})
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

	req := madeleine.TranscriptRequest{
		EpisodeID: madeleine.EpisodeID(strings.TrimSpace(positionals[0])),
		Query:     *query,
		Offset:    *offset,
	}
	return runQuery(ctx, home, output, diagnostics, "get transcript", func(service *madeleine.Service) (string, error) {
		view, err := service.GetTranscript(ctx, req)
		if err != nil {
			return "", err
		}
		rendered, _ := format.RenderTranscript(view)
		return rendered, nil
	})
}

func runHistory(
	ctx context.Context,
	args []string,
	output, diagnostics io.Writer,
	home string,
) int {
	flags := flag.NewFlagSet("history", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	pathFlag := flags.String("path", "", "optional file path to scope history")
	repoFlag := flags.String("repo", "", "optional Git repository root (defaults to current working directory)")
	offset := flags.Int("offset", 0, "optional non-negative episode offset for paging")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "usage: madeleine history [--path <file>] [--repo <dir>] [--offset <n>]")
	}
	positionals, err := parseInterspersedFlags(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitSuccess
		}
		return exitInvalidInvocation
	}
	if len(positionals) != 0 {
		return invalidInvocation(diagnostics, "history accepts no positional arguments")
	}
	if *offset < 0 {
		return invalidInvocation(diagnostics, "offset must be non-negative")
	}

	repoRoot, targetPath, err := resolveScopeArgs(*repoFlag, *pathFlag)
	if err != nil {
		fmt.Fprintf(diagnostics, "resolve working directory: %v\n", err)
		return exitOperationFailure
	}

	req := madeleine.HistoryRequest{
		RepositoryRoot: repoRoot,
		Path:           targetPath,
		Offset:         *offset,
	}
	return runQuery(ctx, home, output, diagnostics, "list history", func(service *madeleine.Service) (string, error) {
		result, err := service.HistoryEpisodes(ctx, req)
		if err != nil {
			return "", err
		}
		return format.RenderHistory(result), nil
	})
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

	repoRoot, targetPath, err := resolveScopeArgs(*repoFlag, *pathFlag)
	if err != nil {
		fmt.Fprintf(diagnostics, "resolve working directory: %v\n", err)
		return exitOperationFailure
	}

	req := madeleine.SearchRequest{
		RepositoryRoot: repoRoot,
		Path:           targetPath,
		Query:          positionals[0],
	}
	return runQuery(ctx, home, output, diagnostics, "search episodes", func(service *madeleine.Service) (string, error) {
		result, err := service.SearchEpisodes(ctx, req)
		if err != nil {
			return "", err
		}
		return format.RenderSearch(result), nil
	})
}

func resolveScopeArgs(rawRepo, rawPath string) (string, string, error) {
	targetPath := strings.TrimSpace(rawPath)
	repoRoot := strings.TrimSpace(rawRepo)
	if targetPath != "" {
		if repoRoot == "" && !filepath.IsAbs(targetPath) {
			wd, err := os.Getwd()
			if err != nil {
				return "", "", err
			}
			targetPath = filepath.Join(wd, targetPath)
		}
		return repoRoot, targetPath, nil
	}
	if repoRoot == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", "", err
		}
		repoRoot = wd
	}
	return repoRoot, "", nil
}

func runQuery(
	ctx context.Context,
	home string,
	output, diagnostics io.Writer,
	action string,
	execute func(*madeleine.Service) (string, error),
) int {
	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		fmt.Fprintf(diagnostics, "open Madeleine service: %v\n", err)
		return exitOperationFailure
	}
	rendered, queryErr := execute(service)
	closeErr := service.Close()
	if queryErr != nil {
		fmt.Fprintf(diagnostics, "%s: %v\n", action, queryErr)
		return exitOperationFailure
	}
	if closeErr != nil {
		fmt.Fprintf(diagnostics, "close Madeleine service: %v\n", closeErr)
		return exitOperationFailure
	}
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
