package gitcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	discoveryTimeout = 15 * time.Second
	maxStderrBytes   = 4096
	commandWaitDelay = 100 * time.Millisecond
)

var (
	urlCredentials = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`)
	urlQuery       = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^?\s'"]+)\?[^\s'"]+`)
	secretValue    = regexp.MustCompile(`(?i)\b(password|passwd|token|secret|api[_-]?key)=([^\s]+)`)
)

type commandError struct {
	Operation  string
	ExitStatus int
	Stderr     string
	Err        error
}

func (e *commandError) Error() string {
	status := "could not start"
	switch {
	case errors.Is(e.Err, context.DeadlineExceeded):
		status = "timed out"
	case errors.Is(e.Err, context.Canceled):
		status = "canceled"
	case e.ExitStatus >= 0:
		status = fmt.Sprintf("exited with status %d", e.ExitStatus)
	}
	if e.Stderr == "" {
		return fmt.Sprintf("git %s %s", e.Operation, status)
	}
	return fmt.Sprintf("git %s %s: %s", e.Operation, status, e.Stderr)
}

func (e *commandError) Unwrap() error {
	return e.Err
}

func run(ctx context.Context, executable, workingDirectory string, args []string, timeout time.Duration) ([]byte, error) {
	if executable == "" {
		return nil, errors.New("git executable is required")
	}
	if len(args) == 0 {
		return nil, errors.New("git argument slice is required")
	}
	if timeout <= 0 {
		return nil, errors.New("git timeout must be positive")
	}

	commandContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	command := exec.CommandContext(commandContext, executable, args...)
	if workingDirectory != "" {
		command.Dir = workingDirectory
	}
	command.Env = environmentWithoutRepositoryOverrides()
	command.WaitDelay = commandWaitDelay
	var stdout bytes.Buffer
	stderr := &limitedBuffer{limit: maxStderrBytes}
	command.Stdout = &stdout
	command.Stderr = stderr

	if err := command.Run(); err != nil {
		cause := err
		if commandContext.Err() != nil {
			cause = commandContext.Err()
		}
		exitStatus := -1
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && commandContext.Err() == nil {
			exitStatus = exitError.ExitCode()
		}
		return nil, &commandError{
			Operation:  sanitizeOperation(args[0]),
			ExitStatus: exitStatus,
			Stderr:     sanitizeStderr(stderr.buffer.Bytes(), stderr.truncated),
			Err:        cause,
		}
	}

	return stdout.Bytes(), nil
}

func environmentWithoutRepositoryOverrides() []string {
	const (
		gitDirectory = "GIT_DIR="
		gitWorktree  = "GIT_WORK_TREE="
		gitIndex     = "GIT_INDEX_FILE="
	)

	environment := os.Environ()
	filtered := make([]string, 0, len(environment))
	for _, value := range environment {
		if strings.HasPrefix(value, gitDirectory) ||
			strings.HasPrefix(value, gitWorktree) ||
			strings.HasPrefix(value, gitIndex) {
			continue
		}
		filtered = append(filtered, value)
	}
	return filtered
}

type limitedBuffer struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	originalLength := len(data)
	remaining := b.limit - b.buffer.Len()
	if remaining <= 0 {
		b.truncated = b.truncated || originalLength > 0
		return originalLength, nil
	}
	if len(data) > remaining {
		_, _ = b.buffer.Write(data[:remaining])
		b.truncated = true
		return originalLength, nil
	}
	_, _ = b.buffer.Write(data)
	return originalLength, nil
}

func sanitizeOperation(operation string) string {
	if operation == "" {
		return "command"
	}
	for _, value := range operation {
		if !unicode.IsLetter(value) && !unicode.IsDigit(value) && value != '-' {
			return "command"
		}
	}
	return operation
}

func sanitizeStderr(data []byte, truncated bool) string {
	text := strings.ToValidUTF8(string(data), "�")
	text = urlCredentials.ReplaceAllString(text, `${1}<redacted>@`)
	text = urlQuery.ReplaceAllString(text, `${1}?<redacted>`)
	text = secretValue.ReplaceAllString(text, `${1}=<redacted>`)
	text = strings.Map(func(value rune) rune {
		if unicode.IsControl(value) {
			return ' '
		}
		return value
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if truncated {
		if text == "" {
			return "…"
		}
		return text + " …"
	}
	return text
}
