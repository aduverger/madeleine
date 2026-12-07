package repopath

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var ErrOutsideRepository = errors.New("path is outside repository")

func Normalize(worktreeRoot, input string) (string, error) {
	if input == "" {
		return "", wrapError(input, ErrOutsideRepository)
	}

	root, err := filepath.Abs(worktreeRoot)
	if err != nil {
		return "", wrapError(worktreeRoot, err)
	}
	root = filepath.Clean(root)

	candidate := input
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return "", wrapError(input, err)
	}
	candidate = filepath.Clean(candidate)

	relative, err := filepath.Rel(root, candidate)
	if err != nil {
		return "", wrapError(input, errors.Join(ErrOutsideRepository, err))
	}
	if relative == "." || relative == "" {
		return "", wrapError(input, ErrOutsideRepository)
	}
	if isRelativeTraversal(relative) {
		if resolvedRel, ok := relViaCanonicalAncestor(root, candidate); ok {
			return filepath.ToSlash(resolvedRel), nil
		}
		return "", wrapError(input, ErrOutsideRepository)
	}

	return filepath.ToSlash(relative), nil
}

func relViaCanonicalAncestor(root, candidate string) (string, bool) {
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	canonicalRoot = filepath.Clean(canonicalRoot)

	ancestor := filepath.Dir(candidate)
	for {
		if resolved, evalErr := filepath.EvalSymlinks(ancestor); evalErr == nil &&
			filepath.Clean(resolved) == canonicalRoot {
			relative, relErr := filepath.Rel(ancestor, candidate)
			if relErr == nil && relative != "." && relative != "" && !isRelativeTraversal(relative) {
				return relative, true
			}
			return "", false
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", false
		}
		ancestor = parent
	}
}

func isRelativeTraversal(path string) bool {
	return path == ".." || strings.HasPrefix(path, "../") || strings.HasPrefix(path, `..\`)
}

func wrapError(reference string, err error) error {
	if reference == "" {
		return fmt.Errorf("normalize repository path: %w", err)
	}
	return fmt.Errorf("normalize repository path %q: %w", reference, err)
}
