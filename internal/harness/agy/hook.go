package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/format"
	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/madeleine"
)

const commitAuthorSkewTolerance = 5 * time.Second

type HookOptions struct {
	Home          string
	PluginData    string
	Summarizing   bool
	SpawnDetached func(args ...string)
}

type HookPayload struct {
	HookEventName      string        `json:"hookEventName"`
	ConversationID     string        `json:"conversationId"`
	RootConversationID string        `json:"rootConversationId"`
	WorkspacePaths     []string      `json:"workspacePaths"`
	TranscriptPath     string        `json:"transcriptPath"`
	CWD                string        `json:"cwd"`
	ModelName          string        `json:"modelName"`
	StepIdx            int           `json:"stepIdx"`
	InvocationNum      int           `json:"invocationNum"`
	Error              string        `json:"error"`
	TerminationReason  string        `json:"terminationReason"`
	ToolCall           *HookToolCall `json:"toolCall"`
}

type HookToolCall struct {
	ID   string                     `json:"id"`
	Name string                     `json:"name"`
	Args map[string]json.RawMessage `json:"args"`
}

type hookResponse struct {
	InjectSteps []injectedStep `json:"injectSteps,omitempty"`
}

type injectedStep struct {
	SystemMessage *injectedSystemMessage `json:"systemMessage,omitempty"`
}

type injectedSystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

func RunHook(ctx context.Context, input io.Reader, output io.Writer, opts HookOptions) {
	if opts.Summarizing || os.Getenv("MADELEINE_SUMMARIZING") == "1" {
		writeHookResponse(output, hookResponse{})
		return
	}

	raw, err := io.ReadAll(input)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		writeHookResponse(output, hookResponse{})
		return
	}

	var payload HookPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeHookResponse(output, hookResponse{})
		return
	}

	if strings.TrimSpace(payload.ConversationID) == "" {
		writeHookResponse(output, hookResponse{})
		return
	}

	pluginData := opts.PluginData
	if pluginData == "" {
		pluginData = os.Getenv("PLUGIN_DATA")
	}
	stateDir, err := resolveStateDir(pluginData, opts.Home)
	if err != nil {
		writeHookResponse(output, hookResponse{})
		return
	}

	spawner := opts.SpawnDetached
	if spawner == nil {
		spawner = defaultDetachedSpawner(opts.Home)
	}

	resp := handleHookEvent(ctx, payload, opts.Home, stateDir, spawner)
	writeHookResponse(output, resp)
}

func handleHookEvent(
	ctx context.Context,
	payload HookPayload,
	home, stateDir string,
	spawn func(args ...string),
) hookResponse {
	var resp hookResponse
	_ = withConversationState(stateDir, payload.ConversationID, func(state *ConversationState) error {
		if state.NeedsHydration && strings.TrimSpace(payload.TranscriptPath) != "" {
			hydrateResumedState(ctx, payload, home, state)
			state.NeedsHydration = false
		}
		switch payload.HookEventName {
		case "SessionStart":
			handleSessionStart(ctx, payload, state, spawn)
		case "PreInvocation":
			handlePreInvocation(ctx, payload, home, state, spawn)
		case "PostToolUse":
			handlePostToolUse(ctx, payload, home, state, spawn)
		case "PostInvocation":
			resp = handlePostInvocation(state)
		case "Stop":
			handleStop(ctx, payload, home, state, spawn)
		}
		return nil
	})
	return resp
}

func handleSessionStart(
	ctx context.Context,
	payload HookPayload,
	state *ConversationState,
	spawn func(args ...string),
) {
	for _, root := range discoverPayloadWorktrees(payload) {
		state.addKnownWorktree(root)
		snapshotWorktreeHead(ctx, state, root, false)
		reconcileWorktreeOnce(state, root, spawn)
	}

	spawn("summarize", "--harness", "agy")
}

func handlePreInvocation(
	ctx context.Context,
	payload HookPayload,
	home string,
	state *ConversationState,
	spawn func(args ...string),
) {
	syncCompactions(ctx, payload, home, state, spawn)

	if payload.InvocationNum == 0 || state.TurnStartedAt == "" {
		state.TurnStartedAt = time.Now().UTC().Format(time.RFC3339Nano)
		state.TurnTouchedRepos = nil
		for _, root := range discoverPayloadWorktrees(payload) {
			state.addKnownWorktree(root)
			reconcileWorktreeOnce(state, root, spawn)
		}
		for _, root := range state.KnownWorktrees {
			snapshotWorktreeHead(ctx, state, root, true)
		}
	}
}

func handlePostToolUse(
	ctx context.Context,
	payload HookPayload,
	home string,
	state *ConversationState,
	spawn func(args ...string),
) {
	if payload.Error != "" || payload.ToolCall == nil {
		return
	}

	toolName := payload.ToolCall.Name
	switch {
	case isReadTool(toolName):
		handleReadToolUse(ctx, payload, home, state, spawn)
	case toolName == "run_command":
		for _, root := range discoverPayloadWorktrees(payload) {
			state.addTouchedRepo(root)
			snapshotWorktreeHead(ctx, state, root, false)
		}
		for _, root := range state.KnownWorktrees {
			state.addTouchedRepo(root)
			snapshotWorktreeHead(ctx, state, root, false)
		}
	default:
		if _, isMutation := mutationOperation(toolName); !isMutation {
			return
		}
		absPath := resolveToolTargetPath(extractPathArg(payload.ToolCall.Args), payload.CWD)
		root := gitcmd.FindWorktreeRoot(absPath)
		if root == "" {
			return
		}
		state.addTouchedRepo(root)
		snapshotWorktreeHead(ctx, state, root, false)
		reconcileWorktreeOnce(state, root, spawn)
	}
}

func handleReadToolUse(
	ctx context.Context,
	payload HookPayload,
	home string,
	state *ConversationState,
	spawn func(args ...string),
) {
	absPath := resolveToolTargetPath(extractPathArg(payload.ToolCall.Args), payload.CWD)
	if absPath == "" {
		return
	}
	root := gitcmd.FindWorktreeRoot(absPath)
	if root == "" {
		return
	}

	state.addKnownWorktree(root)
	snapshotWorktreeHead(ctx, state, root, false)
	reconcileWorktreeOnce(state, root, spawn)

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		return
	}
	defer service.Close()

	convKey := madeleine.ConversationKey{
		Harness:    madeleine.HarnessAGY,
		ExternalID: payload.ConversationID,
	}
	contexts, err := service.ContextForPaths(ctx, madeleine.ContextRequest{
		RepositoryRoot:  root,
		Paths:           []string{absPath},
		ConversationKey: &convKey,
	})
	if err != nil || len(contexts) == 0 {
		return
	}

	fc := contexts[0]
	unseen := make([]madeleine.EpisodeSummary, 0, len(fc.Episodes))
	for _, ep := range fc.Episodes {
		id := string(ep.EpisodeID)
		if state.InjectedEpisodeIDs[id] {
			continue
		}
		state.InjectedEpisodeIDs[id] = true
		unseen = append(unseen, ep)
	}
	if len(unseen) == 0 {
		return
	}

	state.PendingInjections = append(state.PendingInjections, madeleine.FileContext{
		Path:     fc.Path,
		Episodes: unseen,
	})
}

func handlePostInvocation(state *ConversationState) hookResponse {
	if len(state.PendingInjections) == 0 {
		return hookResponse{}
	}
	rendered := format.RenderContext(state.PendingInjections)
	state.PendingInjections = nil
	if rendered == "" {
		return hookResponse{}
	}
	return hookResponse{
		InjectSteps: []injectedStep{
			{
				SystemMessage: &injectedSystemMessage{
					SystemMessage: rendered,
				},
			},
		},
	}
}

func handleStop(
	ctx context.Context,
	payload HookPayload,
	home string,
	state *ConversationState,
	spawn func(args ...string),
) {
	syncCompactions(ctx, payload, home, state, spawn)

	defer func() {
		state.TurnTouchedRepos = nil
		state.TurnStartedAt = ""
	}()

	candidateRepos := collectStopCandidateRepos(payload, state)
	if len(candidateRepos) == 0 {
		return
	}

	turnStart := parseStepTime(state.TurnStartedAt)
	var (
		newCommits      []observedCommit
		rebaseOnlyRepos []string
		baseSHAByRepo   = make(map[string]string)
	)

	for _, root := range candidateRepos {
		prevHEAD := state.TurnHeadByWorktree[root]
		newHEAD, err := gitcmd.HeadSHA(ctx, root)
		if err != nil || newHEAD == "" {
			continue
		}
		if prevHEAD == "" {
			state.TurnHeadByWorktree[root] = newHEAD
			continue
		}
		if newHEAD == prevHEAD {
			continue
		}

		commits, logErr := gitcmd.CommitsBetween(ctx, root, prevHEAD, newHEAD, 50)
		state.TurnHeadByWorktree[root] = newHEAD
		if logErr != nil || len(commits) == 0 {
			rebaseOnlyRepos = append(rebaseOnlyRepos, root)
			continue
		}

		branch, _ := gitcmd.CurrentBranch(ctx, root)
		fresh := filterFreshCommits(commits, turnStart)
		if len(fresh) == 0 {
			rebaseOnlyRepos = append(rebaseOnlyRepos, root)
			continue
		}

		baseSHAByRepo[root] = prevHEAD
		for _, c := range fresh {
			newCommits = append(newCommits, observedCommit{
				repoRoot: root,
				branch:   branch,
				info:     c,
			})
		}
	}

	if len(newCommits) == 0 && len(rebaseOnlyRepos) == 0 {
		return
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		return
	}
	defer service.Close()

	for _, root := range rebaseOnlyRepos {
		_, _ = service.SyncRebases(ctx, madeleine.SyncRebasesRequest{
			RepositoryRoot: root,
		})
	}

	if len(newCommits) == 0 {
		return
	}

	convKey := madeleine.ConversationKey{
		Harness:    madeleine.HarnessAGY,
		ExternalID: payload.ConversationID,
	}

	slice, sliceErr := ExtractSlice(payload.TranscriptPath, state.LastStepIndex, -1)
	if sliceErr == nil {
		files := buildEpisodeFiles(slice.MutatedPaths, payload.CWD, baseSHAByRepo, state.TurnHeadByWorktree)
		if len(files) > 0 && len(slice.Entries) > 0 {
			entries := appendCommitEntries(slice.Entries, newCommits)
			commitInputs := make([]madeleine.EpisodeCommitInput, len(newCommits))
			for i, c := range newCommits {
				commitInputs[i] = madeleine.EpisodeCommitInput{
					RepositoryRoot: c.repoRoot,
					SHA:            c.info.SHA,
					Branch:         c.branch,
				}
			}

			now := time.Now().UTC()
			startedAt, endedAt := sliceBounds(slice, now)
			_, createErr := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
				ConversationKey: convKey,
				BoundaryCursor:  fmt.Sprintf("step:%d", slice.LastStepIndex),
				StartedAt:       startedAt,
				EndedAt:         endedAt,
				Entries:         entries,
				Files:           files,
				Commits:         commitInputs,
			})
			if createErr == nil {
				state.LastStepIndex = slice.LastStepIndex
				spawn("summarize", "--harness", "agy")
				return
			}
		}
	}

	shasByRepo := make(map[string][]string)
	for _, c := range newCommits {
		shasByRepo[c.repoRoot] = append(shasByRepo[c.repoRoot], c.info.SHA)
	}
	for root, shas := range shasByRepo {
		_, _ = service.SyncRebases(ctx, madeleine.SyncRebasesRequest{
			RepositoryRoot:  root,
			ConversationKey: &convKey,
			CommitSHAs:      shas,
		})
	}
}

type observedCommit struct {
	repoRoot string
	branch   string
	info     gitcmd.CommitInfo
}

func hydrateResumedState(ctx context.Context, payload HookPayload, home string, state *ConversationState) {
	if checkpoints, err := FindCheckpointsAfter(payload.TranscriptPath, -1); err == nil && len(checkpoints) > 0 {
		state.LastCheckpointStep = checkpoints[len(checkpoints)-1]
		if state.LastCheckpointStep > state.LastStepIndex {
			state.LastStepIndex = state.LastCheckpointStep
		}
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		return
	}
	defer service.Close()

	boundaries, err := service.ListConversationBoundaries(ctx, madeleine.ConversationBoundariesRequest{
		ConversationKey: madeleine.ConversationKey{
			Harness:    madeleine.HarnessAGY,
			ExternalID: payload.ConversationID,
		},
	})
	if err != nil {
		return
	}
	for _, cursor := range boundaries {
		if stepIdx, ok := parseStepCursor(cursor); ok && stepIdx > state.LastStepIndex {
			state.LastStepIndex = stepIdx
		}
	}
}

func syncCompactions(
	ctx context.Context,
	payload HookPayload,
	home string,
	state *ConversationState,
	spawn func(args ...string),
) {
	if strings.TrimSpace(payload.TranscriptPath) == "" {
		return
	}
	checkpoints, err := FindCheckpointsAfter(payload.TranscriptPath, state.LastCheckpointStep)
	if err != nil || len(checkpoints) == 0 {
		return
	}

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		return
	}
	defer service.Close()

	maxCheckpoint := checkpoints[len(checkpoints)-1]
	steps, err := readTranscriptStepsInRange(payload.TranscriptPath, state.LastStepIndex, maxCheckpoint-1)
	if err != nil {
		steps = nil
	}

	convKey := madeleine.ConversationKey{
		Harness:    madeleine.HarnessAGY,
		ExternalID: payload.ConversationID,
	}

	createdAny := false
	for _, cpStep := range checkpoints {
		if cpStep > state.LastStepIndex+1 && len(steps) > 0 {
			slice := extractSliceFromSteps(steps, state.LastStepIndex, cpStep-1)
			if len(slice.Entries) > 0 && len(slice.MutatedPaths) > 0 {
				files := buildEpisodeFiles(slice.MutatedPaths, payload.CWD, nil, state.TurnHeadByWorktree)
				if len(files) > 0 {
					now := time.Now().UTC()
					startedAt, endedAt := sliceBounds(slice, now)
					_, createErr := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
						ConversationKey: convKey,
						BoundaryCursor:  fmt.Sprintf("step:%d", slice.LastStepIndex),
						StartedAt:       startedAt,
						EndedAt:         endedAt,
						Entries:         slice.Entries,
						Files:           files,
					})
					if createErr == nil {
						createdAny = true
					}
				}
			}
		}

		_, _ = service.BumpCompactionEpoch(ctx, madeleine.BumpCompactionRequest{
			ConversationKey: convKey,
		})
		state.LastCheckpointStep = cpStep
		if cpStep > state.LastStepIndex {
			state.LastStepIndex = cpStep
		}
		state.InjectedEpisodeIDs = make(map[string]bool)
		state.PendingInjections = nil
	}

	if createdAny {
		spawn("summarize", "--harness", "agy")
	}
}

func discoverPayloadWorktrees(payload HookPayload) []string {
	seen := make(map[string]bool)
	var roots []string
	add := func(path string) {
		root := gitcmd.FindWorktreeRoot(path)
		if root == "" || seen[root] {
			return
		}
		seen[root] = true
		roots = append(roots, root)
	}
	add(payload.CWD)
	for _, wp := range payload.WorkspacePaths {
		add(wp)
	}
	return roots
}

func collectStopCandidateRepos(payload HookPayload, state *ConversationState) []string {
	seen := make(map[string]bool)
	var roots []string
	add := func(root string) {
		if root == "" || seen[root] {
			return
		}
		seen[root] = true
		roots = append(roots, root)
	}
	for _, root := range state.TurnTouchedRepos {
		add(root)
	}
	for _, root := range discoverPayloadWorktrees(payload) {
		add(root)
	}
	return roots
}

func snapshotWorktreeHead(ctx context.Context, state *ConversationState, root string, force bool) {
	if root == "" {
		return
	}
	if !force && state.TurnHeadByWorktree[root] != "" {
		return
	}
	if head, err := gitcmd.HeadSHA(ctx, root); err == nil && head != "" {
		state.TurnHeadByWorktree[root] = head
	}
}

func reconcileWorktreeOnce(state *ConversationState, root string, spawn func(args ...string)) {
	if root == "" || state.ReconciledWorktrees[root] {
		return
	}
	state.ReconciledWorktrees[root] = true
	spawn("reconcile-bg", "--repo", root)
}

func filterFreshCommits(commits []gitcmd.CommitInfo, turnStart time.Time) []gitcmd.CommitInfo {
	if turnStart.IsZero() {
		return commits
	}
	cutoff := turnStart.Add(-commitAuthorSkewTolerance)
	fresh := make([]gitcmd.CommitInfo, 0, len(commits))
	for _, c := range commits {
		authorTime := parseStepTime(c.AuthorDate)
		committerTime := parseStepTime(c.CommitterDate)
		if (authorTime.IsZero() && committerTime.IsZero()) ||
			(!authorTime.IsZero() && !authorTime.Before(cutoff)) ||
			(!committerTime.IsZero() && !committerTime.Before(cutoff)) {
			fresh = append(fresh, c)
		}
	}
	return fresh
}

func buildEpisodeFiles(
	mutatedPaths []string,
	cwd string,
	baseSHAByRepo map[string]string,
	fallbackHeadByRepo map[string]string,
) []madeleine.EpisodeFileInput {
	files := make([]madeleine.EpisodeFileInput, 0, len(mutatedPaths))
	for _, rawPath := range mutatedPaths {
		absPath := resolveToolTargetPath(rawPath, cwd)
		root := gitcmd.FindWorktreeRoot(absPath)
		if root == "" {
			continue
		}
		baseSHA := baseSHAByRepo[root]
		if baseSHA == "" {
			baseSHA = fallbackHeadByRepo[root]
		}
		files = append(files, madeleine.EpisodeFileInput{
			RepositoryRoot: root,
			Path:           absPath,
			BaseSHA:        baseSHA,
		})
	}
	return files
}

func appendCommitEntries(
	entries []madeleine.TranscriptEntry,
	commits []observedCommit,
) []madeleine.TranscriptEntry {
	out := make([]madeleine.TranscriptEntry, len(entries), len(entries)+len(commits))
	copy(out, entries)
	for _, c := range commits {
		out = append(out, madeleine.TranscriptEntry{
			Kind:      madeleine.TranscriptEntryCommit,
			CommitSHA: c.info.SHA,
			Text:      c.info.Subject,
		})
	}
	return out
}

func sliceBounds(slice TranscriptSlice, fallback time.Time) (time.Time, time.Time) {
	started := slice.StartedAt
	ended := slice.EndedAt
	if started.IsZero() {
		started = ended
	}
	if ended.IsZero() {
		ended = started
	}
	if started.IsZero() {
		started = fallback
		ended = fallback
	}
	return started, ended
}

func parseStepCursor(cursor string) (int, bool) {
	raw, ok := strings.CutPrefix(cursor, "step:")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func writeHookResponse(output io.Writer, resp hookResponse) {
	encoded, err := json.Marshal(resp)
	if err != nil {
		_, _ = io.WriteString(output, "{}\n")
		return
	}
	_, _ = output.Write(append(encoded, '\n'))
}
