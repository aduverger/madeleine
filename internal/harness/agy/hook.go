package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/format"
	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/madeleine"
)

type HookOptions struct {
	Home          string
	PluginData    string
	Summarizing   bool
	SpawnDetached func(args ...string)
}

type hookPayload struct {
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
	ToolCall           *hookToolCall `json:"toolCall"`
}

type hookToolCall struct {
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

	var payload hookPayload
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

type lazyService struct {
	home    string
	service *madeleine.Service
}

func (l *lazyService) open(ctx context.Context) (*madeleine.Service, error) {
	if l.service != nil {
		return l.service, nil
	}
	svc, err := madeleine.Open(ctx, madeleine.Options{Home: l.home})
	if err != nil {
		return nil, err
	}
	l.service = svc
	return svc, nil
}

func (l *lazyService) close() {
	if l.service != nil {
		_ = l.service.Close()
		l.service = nil
	}
}

func handleHookEvent(
	ctx context.Context,
	payload hookPayload,
	home, stateDir string,
	spawn func(args ...string),
) hookResponse {
	var resp hookResponse
	_ = withConversationState(stateDir, payload.ConversationID, func(state *conversationState) error {
		services := &lazyService{home: home}
		defer services.close()

		if state.NeedsHydration && strings.TrimSpace(payload.TranscriptPath) != "" {
			hydrateResumedState(ctx, payload, services, state)
			state.NeedsHydration = false
		}
		switch payload.HookEventName {
		case "SessionStart":
			handleSessionStart(ctx, payload, state, spawn)
		case "PreInvocation":
			handlePreInvocation(ctx, payload, services, state, spawn)
		case "PostToolUse":
			handlePostToolUse(ctx, payload, services, state, spawn)
		case "PostInvocation":
			resp = handlePostInvocation(state)
		case "Stop":
			handleStop(ctx, payload, services, state, spawn)
		}
		return nil
	})
	return resp
}

func handleSessionStart(
	ctx context.Context,
	payload hookPayload,
	state *conversationState,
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
	payload hookPayload,
	services *lazyService,
	state *conversationState,
	spawn func(args ...string),
) {
	syncCompactions(ctx, payload, services, state, spawn)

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
	payload hookPayload,
	services *lazyService,
	state *conversationState,
	spawn func(args ...string),
) {
	if payload.Error != "" || payload.ToolCall == nil {
		return
	}

	toolName := payload.ToolCall.Name
	switch {
	case isReadTool(toolName):
		handleReadToolUse(ctx, payload, services, state, spawn)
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
	payload hookPayload,
	services *lazyService,
	state *conversationState,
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

	service, err := services.open(ctx)
	if err != nil {
		return
	}

	convKey := madeleine.ConversationKey{
		Harness:    madeleine.HarnessAGY,
		ExternalID: payload.ConversationID,
	}
	fc, err := service.ContextForPath(ctx, madeleine.ContextRequest{
		RepositoryRoot:    root,
		Path:              absPath,
		ConversationKey:   &convKey,
		ExcludeEpisodeIDs: excludedEpisodeIDs(state.InjectedEpisodeIDs),
	})
	if err != nil || len(fc.Episodes) == 0 {
		return
	}

	for _, ep := range fc.Episodes {
		state.InjectedEpisodeIDs[string(ep.EpisodeID)] = true
	}
	state.PendingInjections = append(state.PendingInjections, fc)
}

func handlePostInvocation(state *conversationState) hookResponse {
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
	payload hookPayload,
	services *lazyService,
	state *conversationState,
	spawn func(args ...string),
) {
	syncCompactions(ctx, payload, services, state, spawn)

	defer func() {
		state.TurnTouchedRepos = nil
		state.TurnStartedAt = ""
	}()

	candidateRepos := collectStopCandidateRepos(payload, state)
	if len(candidateRepos) == 0 {
		return
	}

	var changedWorktrees []madeleine.TurnWorktree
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
		changedWorktrees = append(changedWorktrees, madeleine.TurnWorktree{
			RepositoryRoot: root,
			PreviousHead:   prevHEAD,
		})
	}
	if len(changedWorktrees) == 0 {
		return
	}

	service, err := services.open(ctx)
	if err != nil {
		return
	}

	var (
		turnSlice     *madeleine.TurnSlice
		sliceLastStep int
	)
	if slice, sliceErr := extractSlice(payload.TranscriptPath, state.LastStepIndex, -1); sliceErr == nil {
		if ts := buildTurnSlice(slice, payload.CWD, time.Now().UTC()); ts != nil {
			sliceLastStep = slice.LastStepIndex
			turnSlice = ts
		}
	}

	res, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{
			Harness:    madeleine.HarnessAGY,
			ExternalID: payload.ConversationID,
		},
		TurnStartedAt: parseStepTime(state.TurnStartedAt),
		Worktrees:     changedWorktrees,
		Slice:         turnSlice,
	})
	if err != nil {
		return
	}
	maps.Copy(state.TurnHeadByWorktree, res.CurrentHeadByWorktree)
	if res.Episode != nil && turnSlice != nil {
		state.LastStepIndex = sliceLastStep
		if res.Created {
			spawn("summarize", "--harness", "agy")
		}
	}
}

func hydrateResumedState(ctx context.Context, payload hookPayload, services *lazyService, state *conversationState) {
	if checkpoints, err := findCheckpointsAfter(payload.TranscriptPath, -1); err == nil && len(checkpoints) > 0 {
		state.LastCheckpointStep = checkpoints[len(checkpoints)-1]
		if state.LastCheckpointStep > state.LastStepIndex {
			state.LastStepIndex = state.LastCheckpointStep
		}
	}

	service, err := services.open(ctx)
	if err != nil {
		return
	}

	boundaries, err := service.ListConversationBoundaries(ctx, madeleine.ConversationKey{
		Harness:    madeleine.HarnessAGY,
		ExternalID: payload.ConversationID,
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
	payload hookPayload,
	services *lazyService,
	state *conversationState,
	spawn func(args ...string),
) {
	if strings.TrimSpace(payload.TranscriptPath) == "" {
		return
	}
	checkpoints, err := findCheckpointsAfter(payload.TranscriptPath, state.LastCheckpointStep)
	if err != nil || len(checkpoints) == 0 {
		return
	}

	service, err := services.open(ctx)
	if err != nil {
		return
	}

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
		var turnSlice *madeleine.TurnSlice
		if cpStep > state.LastStepIndex+1 && len(steps) > 0 {
			slice := extractSliceFromSteps(steps, state.LastStepIndex, cpStep-1)
			turnSlice = buildTurnSlice(slice, payload.CWD, time.Now().UTC())
		}

		res, cpErr := service.RecordCheckpoint(ctx, madeleine.RecordCheckpointRequest{
			ConversationKey: convKey,
			Slice:           turnSlice,
		})
		if cpErr == nil && res.Created {
			createdAny = true
		}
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

func buildTurnSlice(slice transcriptSlice, cwd string, fallback time.Time) *madeleine.TurnSlice {
	if len(slice.Entries) == 0 || len(slice.MutatedPaths) == 0 {
		return nil
	}
	files := buildEpisodeFiles(slice.MutatedPaths, cwd)
	if len(files) == 0 {
		return nil
	}
	startedAt, endedAt := sliceBounds(slice, fallback)
	return &madeleine.TurnSlice{
		BoundaryCursor: fmt.Sprintf("step:%d", slice.LastStepIndex),
		StartedAt:      startedAt,
		EndedAt:        endedAt,
		Entries:        slice.Entries,
		Files:          files,
	}
}

func excludedEpisodeIDs(injected map[string]bool) []madeleine.EpisodeID {
	if len(injected) == 0 {
		return nil
	}
	ids := make([]madeleine.EpisodeID, 0, len(injected))
	for id := range injected {
		ids = append(ids, madeleine.EpisodeID(id))
	}
	return ids
}

func discoverPayloadWorktrees(payload hookPayload) []string {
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

func collectStopCandidateRepos(payload hookPayload, state *conversationState) []string {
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

func snapshotWorktreeHead(ctx context.Context, state *conversationState, root string, force bool) {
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

func reconcileWorktreeOnce(state *conversationState, root string, spawn func(args ...string)) {
	if root == "" || state.ReconciledWorktrees[root] {
		return
	}
	state.ReconciledWorktrees[root] = true
	spawn("reconcile-bg", "--repo", root)
}

func buildEpisodeFiles(mutatedPaths []string, cwd string) []madeleine.EpisodeFileInput {
	files := make([]madeleine.EpisodeFileInput, 0, len(mutatedPaths))
	for _, rawPath := range mutatedPaths {
		absPath := resolveToolTargetPath(rawPath, cwd)
		root := gitcmd.FindWorktreeRoot(absPath)
		if root == "" {
			continue
		}
		files = append(files, madeleine.EpisodeFileInput{
			RepositoryRoot: root,
			Path:           absPath,
		})
	}
	return files
}

func sliceBounds(slice transcriptSlice, fallback time.Time) (time.Time, time.Time) {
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
