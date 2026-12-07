package agy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/aduverger/madeleine/internal/madeleine"
)

type PendingInjection struct {
	Path     string                     `json:"path"`
	Episodes []madeleine.EpisodeSummary `json:"episodes"`
}

type ConversationState struct {
	ConversationID      string             `json:"conversation_id"`
	LastStepIndex       int                `json:"last_step_index"`
	LastCheckpointStep  int                `json:"last_checkpoint_step"`
	TurnStartedAt       string             `json:"turn_started_at,omitempty"`
	TurnHeadByWorktree  map[string]string  `json:"turn_head_by_worktree,omitempty"`
	TurnTouchedRepos    []string           `json:"turn_touched_repos,omitempty"`
	KnownWorktrees      []string           `json:"known_worktrees,omitempty"`
	RepoIDByWorktree    map[string]string  `json:"repo_id_by_worktree,omitempty"`
	ReconciledWorktrees map[string]bool    `json:"reconciled_worktrees,omitempty"`
	PendingInjections   []PendingInjection `json:"pending_injections,omitempty"`
	InjectedEpisodeIDs  map[string]bool    `json:"injected_episode_ids,omitempty"`
}

func newConversationState(conversationID string) ConversationState {
	return ConversationState{
		ConversationID:      conversationID,
		LastStepIndex:       -1,
		LastCheckpointStep:  -1,
		TurnHeadByWorktree:  make(map[string]string),
		RepoIDByWorktree:    make(map[string]string),
		ReconciledWorktrees: make(map[string]bool),
		InjectedEpisodeIDs:  make(map[string]bool),
	}
}

func (s *ConversationState) ensureMaps() {
	if s.TurnHeadByWorktree == nil {
		s.TurnHeadByWorktree = make(map[string]string)
	}
	if s.RepoIDByWorktree == nil {
		s.RepoIDByWorktree = make(map[string]string)
	}
	if s.ReconciledWorktrees == nil {
		s.ReconciledWorktrees = make(map[string]bool)
	}
	if s.InjectedEpisodeIDs == nil {
		s.InjectedEpisodeIDs = make(map[string]bool)
	}
}

func (s *ConversationState) addKnownWorktree(root string) {
	if root == "" || slices.Contains(s.KnownWorktrees, root) {
		return
	}
	s.KnownWorktrees = append(s.KnownWorktrees, root)
}

func (s *ConversationState) addTouchedRepo(root string) {
	if root == "" {
		return
	}
	s.addKnownWorktree(root)
	if !slices.Contains(s.TurnTouchedRepos, root) {
		s.TurnTouchedRepos = append(s.TurnTouchedRepos, root)
	}
}

func resolveStateDir(pluginData, home string) (string, error) {
	if trimmed := strings.TrimSpace(pluginData); trimmed != "" {
		return filepath.Abs(trimmed)
	}
	resolvedHome, err := madeleine.ResolveHome(home)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedHome, "agy-state"), nil
}

func withConversationState(
	stateDir, conversationID string,
	operation func(state *ConversationState, existed bool) error,
) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create agy state dir: %w", err)
	}

	baseName := safeStateFilename(conversationID)
	statePath := filepath.Join(stateDir, baseName+".json")
	lockPath := filepath.Join(stateDir, baseName+".lock")

	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open agy state lock: %w", err)
	}
	defer lockFile.Close()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock agy state: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	}()

	state := newConversationState(conversationID)
	existed := false
	if raw, readErr := os.ReadFile(statePath); readErr == nil && len(raw) > 0 {
		var loaded ConversationState
		if json.Unmarshal(raw, &loaded) == nil {
			state = loaded
			state.ConversationID = conversationID
			existed = true
		}
	} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read agy state: %w", readErr)
	}
	state.ensureMaps()

	if err := operation(&state, existed); err != nil {
		return err
	}

	encoded, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode agy state: %w", err)
	}
	return writeFileAtomic(statePath, encoded)
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agy-state-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func safeStateFilename(conversationID string) string {
	trimmed := strings.TrimSpace(conversationID)
	if trimmed != "" && len(trimmed) <= 96 {
		valid := true
		for _, r := range trimmed {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
				valid = false
				break
			}
		}
		if valid {
			return trimmed
		}
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:16])
}

func findWorktreeRoot(targetPath string) string {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return ""
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return ""
	}
	dir := absPath
	if info, statErr := os.Stat(dir); statErr == nil {
		if !info.IsDir() {
			dir = filepath.Dir(dir)
		}
	} else {
		dir = filepath.Dir(dir)
	}
	if resolved, evalErr := filepath.EvalSymlinks(dir); evalErr == nil {
		dir = resolved
	}
	dir = filepath.Clean(dir)

	for {
		if _, statErr := os.Stat(filepath.Join(dir, ".git")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func resolveToolTargetPath(targetPath, cwd string) string {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return ""
	}
	if filepath.IsAbs(trimmed) {
		return filepath.Clean(trimmed)
	}
	if strings.TrimSpace(cwd) != "" {
		return filepath.Clean(filepath.Join(cwd, trimmed))
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return abs
	}
	return filepath.Clean(trimmed)
}
