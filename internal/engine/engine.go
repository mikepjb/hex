package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"hex/internal/provider"
	"hex/internal/verify"
)

type ModelSwitcherFunc func(provider_name string, model_name string) (provider.Client, error)

// ProfileSwitcherFunc cycles the session onto the next configured profile. It
// takes the profile the session is on and the step (+1 or -1) and returns the
// profile it moved to, or an error when there is nowhere to go. The runtime
// owns the profile list and the client builder, so the engine only stores the
// result.
type ProfileSwitcherFunc func(current_profile string, step int) (ResolvedProfileChoice, error)

// ResolvedProfileChoice is the part of a profile a session carries: its name
// and the orchestrator model it runs on.
type ResolvedProfileChoice struct {
	Name     string
	Provider string
	Model    string
}

type Options struct {
	ProfileName      string
	ProviderName     string
	ModelName        string
	SystemPrompt     string
	WorkDir          string
	Client           provider.Client
	ModelSwitcher    ModelSwitcherFunc
	ProfileSwitcher  ProfileSwitcherFunc
	Tools            ToolExecutor
	Verifier         VerifierFunc
	PassVerifier     PassVerifierFunc // end-of-pass checks; nil when no suite
	Store            *SessionStore
	ContextTokensMax uint64
	ToolRoundsMax    uint32
	// OnContextTokens reports this engine's own context-window usage whenever it
	// changes. A subagent engine sets it so the parent can show live usage in the
	// delegated block's title; nil for a top-level engine, whose readout is the
	// status bar.
	OnContextTokens func(tokens uint64)
}

type Engine struct {
	mu              sync.RWMutex
	client          provider.Client
	model_switcher  ModelSwitcherFunc
	profile_switch  ProfileSwitcherFunc
	tools           ToolExecutor
	verifier        VerifierFunc
	pass_verifier   PassVerifierFunc
	store           *SessionStore
	system_prompt   string
	context_max     uint64
	tool_rounds_max uint32
	session         Session
	streaming       bool
	queued_prompts  []string
	live_thinking   string
	live_content    string
	active_tools    []ToolActivity
	active_modal    string
	sidebar_open    bool
	last_error      string
	last_verify     *verify.Report
	on_context      func(tokens uint64)
	layout          *LayoutFrame
	cancel_turn     context.CancelFunc
	subscribers     map[uint64]chan Update
	next_sub_id     uint64
	events          eventRing
	next_event_seq  uint64
	frames          frameRing
	input_queue     []InputEvent
	// transcript_revision is bumped whenever the transcript could render
	// differently, so a renderer that already has the rows for
	// transcript_revision can skip comparing entries one by one. It is a
	// counter rather than a hash: the only thing a reader needs is "has
	// anything changed since I last looked", and a compare of 704 entries'
	// 16 fields each was 57 us of a 156 us warm frame.
	transcript_revision uint64
}

func New(options Options) *Engine {
	limits := Limits{
		ToolRoundsMax:    options.ToolRoundsMax,
		ContextTokensMax: options.ContextTokensMax,
	}.WithDefaults()
	limits.ContextTokensMax = min(limits.ContextTokensMax, context_tokens_max)
	now := time.Now().UTC()
	return &Engine{
		client:          options.Client,
		model_switcher:  options.ModelSwitcher,
		profile_switch:  options.ProfileSwitcher,
		tools:           options.Tools,
		verifier:        options.Verifier,
		pass_verifier:   options.PassVerifier,
		store:           options.Store,
		system_prompt:   options.SystemPrompt,
		context_max:     limits.ContextTokensMax,
		tool_rounds_max: limits.ToolRoundsMax,
		on_context:      options.OnContextTokens,
		subscribers:     make(map[uint64]chan Update),
		session: Session{
			ID:        NewSessionID(),
			Title:     "New session",
			Profile:   options.ProfileName,
			Provider:  options.ProviderName,
			Model:     options.ModelName,
			WorkDir:   options.WorkDir,
			CreatedAt: now,
			UpdatedAt: now,
			Usage: SessionUsage{
				ContextWindow: limits.ContextTokensMax,
			},
		},
	}
}

func (eng *Engine) Subscribe() (<-chan Update, func()) {
	eng.mu.Lock()
	defer eng.mu.Unlock()

	sub_id := eng.next_sub_id
	eng.next_sub_id++
	ch := make(chan Update, subscriber_buffer_cap)
	eng.subscribers[sub_id] = ch

	unsubscribe := func() {
		eng.mu.Lock()
		if existing, ok := eng.subscribers[sub_id]; ok {
			delete(eng.subscribers, sub_id)
			close(existing)
		}
		eng.mu.Unlock()
	}
	return ch, unsubscribe
}

func (eng *Engine) Snapshot() StateSnapshot {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return eng.snapshotLocked()
}

// ActiveModal reports the modal currently on screen, or "" when none is. It
// exists so a caller that only needs to know which modal is up does not have
// to take a whole snapshot; the TUI asks this on every key press and every
// animation tick.
func (eng *Engine) ActiveModal() string {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return eng.active_modal
}

// Streaming reports whether a turn is streaming. Like ActiveModal it is a
// scalar read that would otherwise cost a whole snapshot, and it is read once
// per animation tick.
func (eng *Engine) Streaming() bool {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return eng.streaming
}

// Limits reports the budgets this engine runs under. A delegated subagent
// inherits them so every agent shares one limit set instead of a hardcoded one.
func (eng *Engine) Limits() Limits {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return Limits{
		ToolRoundsMax:    eng.tool_rounds_max,
		ContextTokensMax: eng.context_max,
	}
}

// publishEntries returns the transcript as a snapshot may read it: the engine's
// own slice, clamped so a reader cannot append into the engine's spare
// capacity and so nothing downstream can grow or write into it by accident.
//
// A snapshot must stay safe to read after the lock is dropped, and it is. The
// transcript is append-only: appendEntryLocked appends and nothing rewrites an
// element in place, while a session switch or load replaces the slice wholesale
// rather than editing it. So the elements a snapshot sees are never mutated and
// the header's length is fixed, which makes a clone of a 704-entry slice (197 KB,
// 16% of a warm TUI frame) pure copying for no safety gain.
//
// The clamp is what keeps that honest: the engine's own append may grow its
// slice in place, and a snapshot holding the same backing array must not be
// able to write past its length into it. Copy the clamp idiom rather than
// cloning if you touch this.
func publishEntries(entries []Entry) []Entry {
	return entries[:len(entries):len(entries)]
}

func (eng *Engine) snapshotLocked() StateSnapshot {
	session_copy := eng.session
	session_copy.Entries = publishEntries(eng.session.Entries)
	session_copy.Todos = slices.Clone(eng.session.Todos)

	queued_copy := slices.Clone(eng.queued_prompts)

	active_copy := make([]ToolActivity, len(eng.active_tools))
	for idx, tool := range eng.active_tools {
		tool.Children = slices.Clone(tool.Children)
		active_copy[idx] = tool
	}

	var layout_copy *LayoutFrame
	if eng.layout != nil {
		frame := *eng.layout
		frame.Rects = slices.Clone(eng.layout.Rects)
		layout_copy = &frame
	}
	return StateSnapshot{
		Session:       session_copy,
		TranscriptRev: eng.transcript_revision,
		Streaming:     eng.streaming,
		QueuedPrompts: queued_copy,
		LiveThinking:  eng.live_thinking,
		LiveContent:   eng.live_content,
		ActiveTools:   active_copy,
		ActiveModal:   eng.active_modal,
		SidebarOpen:   eng.sidebar_open,
		LastError:     eng.last_error,
		LastVerify:    cloneVerifyReport(eng.last_verify),
		Layout:        layout_copy,
	}
}

func (eng *Engine) notifyLocked(kind string) {
	eng.recordEventLocked(kind)
	if len(eng.subscribers) == 0 {
		return
	}
	update := Update{Kind: kind, State: eng.snapshotLocked()}
	for _, ch := range eng.subscribers {
		select {
		case ch <- update:
		default:
		}
	}
}

func (eng *Engine) Cancel() {
	eng.mu.Lock()
	cancel := eng.cancel_turn
	cleared := len(eng.queued_prompts) > 0
	eng.queued_prompts = nil
	if cleared {
		eng.notifyLocked("prompts_cleared")
	}
	eng.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ClearQueue drops any prompts queued behind the active turn without
// cancelling the turn itself.
func (eng *Engine) ClearQueue() int {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	count := len(eng.queued_prompts)
	if count == 0 {
		return 0
	}
	eng.queued_prompts = nil
	eng.notifyLocked("prompts_cleared")
	return count
}

func (eng *Engine) SetLayoutFrame(frame LayoutFrame) {
	eng.mu.Lock()
	frame.Rects = slices.Clone(frame.Rects)
	eng.layout = &frame
	eng.mu.Unlock()
}

func (eng *Engine) SetTodos(items []TodoItem) {
	eng.mu.Lock()
	eng.session.Todos = slices.Clone(items)
	eng.session.UpdatedAt = time.Now().UTC()
	eng.notifyLocked("todos")
	eng.mu.Unlock()
	eng.persistSession()
}

func (eng *Engine) ToggleTodo(todo_id string) error {
	eng.mu.Lock()
	found := false
	for idx := range eng.session.Todos {
		if eng.session.Todos[idx].ID == todo_id {
			found = true
			switch eng.session.Todos[idx].Status {
			case "completed", "done":
				eng.session.Todos[idx].Status = "pending"
			default:
				eng.session.Todos[idx].Status = "completed"
			}
			break
		}
	}
	if !found {
		eng.mu.Unlock()
		return fmt.Errorf("todo %q not found", todo_id)
	}
	eng.session.UpdatedAt = time.Now().UTC()
	eng.notifyLocked("todos")
	eng.mu.Unlock()
	eng.persistSession()
	return nil
}

// CycleProfile moves the session onto the next (or previous) configured
// profile: the profile name, the orchestrator model and the client all follow,
// so switching between, say, a "work" profile pinned to one model and a
// "personal" profile on another is one keystroke. Only the session changes;
// config.yaml and the profile's defaults are untouched.
func (eng *Engine) CycleProfile(step int) error {
	eng.mu.Lock()
	if eng.streaming {
		eng.mu.Unlock()
		return errors.New("cannot switch profile while streaming")
	}
	switcher := eng.profile_switch
	current := eng.session.Profile
	eng.mu.Unlock()

	if switcher == nil {
		return errors.New("profile switching is not configured")
	}
	if step == 0 {
		step = 1
	}
	next, err := switcher(current, step)
	if err != nil {
		return err
	}
	// The profile is written before the model switch so the one session write
	// inside SwitchModel carries both, and rolled back if the switch fails: a
	// profile the session is not actually running on would mis-report which
	// allowlist applies.
	eng.mu.Lock()
	eng.session.Profile = next.Name
	eng.mu.Unlock()
	if err := eng.SwitchModel(next.Provider, next.Model); err != nil {
		eng.mu.Lock()
		eng.session.Profile = current
		eng.mu.Unlock()
		return err
	}
	eng.mu.Lock()
	eng.notifyLocked("profile")
	eng.mu.Unlock()
	return nil
}

// SwitchModel updates only the active session's model and provider client
// without mutating config or profile defaults.
func (eng *Engine) SwitchModel(provider_name string, model_name string) error {
	eng.mu.Lock()
	if eng.streaming {
		eng.mu.Unlock()
		return errors.New("cannot switch model while streaming")
	}
	switcher := eng.model_switcher
	eng.mu.Unlock()

	if switcher == nil {
		return errors.New("model switching is not configured")
	}
	new_client, err := switcher(provider_name, model_name)
	if err != nil {
		return err
	}
	eng.mu.Lock()
	eng.client = new_client
	eng.session.Provider = provider_name
	eng.session.Model = model_name
	eng.session.Usage.ContextWindow = eng.context_max
	eng.session.UpdatedAt = time.Now().UTC()
	eng.notifyLocked("model")
	eng.mu.Unlock()
	eng.persistSession()
	return nil
}

func (eng *Engine) DispatchCommand(ctx context.Context, cmd Command) (CommandResult, error) {
	switch cmd.Action {
	case "send_prompt":
		return eng.resultWithState(eng.SendPrompt(ctx, cmd.Prompt))
	case "cancel":
		eng.Cancel()
		return eng.resultWithState(nil)
	case "close_modal":
		return eng.cmdSetModal("")
	case "open_modal":
		return eng.cmdSetModal(strings.TrimSpace(cmd.Modal))
	case "toggle_sidebar":
		eng.mu.Lock()
		eng.sidebar_open = !eng.sidebar_open
		eng.notifyLocked("sidebar")
		snap := eng.snapshotLocked()
		eng.mu.Unlock()
		return CommandResult{OK: true, State: &snap}, nil
	case "set_layout_frame":
		if cmd.Layout == nil {
			return eng.resultWithState(errors.New("missing layout"))
		}
		eng.SetLayoutFrame(*cmd.Layout)
		return eng.resultWithState(nil)
	case "verify":
		return eng.cmdVerify(ctx)
	case "switch_model":
		return eng.resultWithState(eng.SwitchModel(cmd.Provider, cmd.Model))
	case "cycle_profile":
		return eng.resultWithState(eng.CycleProfile(cmd.Step))
	case "toggle_todo":
		return eng.resultWithState(eng.ToggleTodo(cmd.TodoID))
	case "new_session":
		return eng.cmdNewSession()
	case "load_session":
		return eng.cmdLoadSession(cmd.SessionID)
	case "list_sessions":
		return eng.cmdListSessions()
	case "send_key", "type_text", "resize":
		return eng.cmdInput(cmd)
	default:
		return eng.resultWithState(fmt.Errorf("unknown command action %q", cmd.Action))
	}
}

func (eng *Engine) resultWithState(err error) (CommandResult, error) {
	if err != nil {
		return CommandResult{OK: false, Message: err.Error()}, err
	}
	snap := eng.Snapshot()
	return CommandResult{OK: true, State: &snap}, nil
}

// cmdVerify runs the configured verifier on demand and returns its diagnostics
// as the command message so the TUI slash command (or a JSON client) can show
// verification output mid-turn instead of waiting for the post-turn pass.
func (eng *Engine) cmdVerify(ctx context.Context) (CommandResult, error) {
	eng.mu.RLock()
	verifier := eng.verifier
	work_dir := eng.session.WorkDir
	eng.mu.RUnlock()
	if verifier == nil {
		return eng.resultWithState(errors.New("verifier is not configured"))
	}
	report, err := verifier(ctx, work_dir)
	if err != nil {
		eng.mu.Lock()
		eng.last_verify = nil
		eng.notifyLocked("verify")
		eng.mu.Unlock()
		return eng.resultWithState(err)
	}
	eng.mu.Lock()
	eng.last_verify = cloneVerifyReport(&report)
	eng.notifyLocked("verify")
	snap := eng.snapshotLocked()
	eng.mu.Unlock()
	return CommandResult{OK: true, Message: report.FormatText(), State: &snap}, nil
}

func (eng *Engine) cmdSetModal(modal string) (CommandResult, error) {
	eng.mu.Lock()
	eng.active_modal = modal
	eng.notifyLocked("modal")
	snap := eng.snapshotLocked()
	eng.mu.Unlock()
	return CommandResult{OK: true, State: &snap}, nil
}

func (eng *Engine) cmdNewSession() (CommandResult, error) {
	eng.mu.Lock()
	if eng.streaming {
		eng.mu.Unlock()
		return CommandResult{OK: false, Message: "cannot switch session while streaming"},
			errors.New("cannot switch session while streaming")
	}
	now := time.Now().UTC()
	eng.session = Session{
		ID:        NewSessionID(),
		Title:     "New session",
		Profile:   eng.session.Profile,
		Provider:  eng.session.Provider,
		Model:     eng.session.Model,
		WorkDir:   eng.session.WorkDir,
		CreatedAt: now,
		UpdatedAt: now,
		Usage:     SessionUsage{ContextWindow: eng.context_max},
	}
	eng.transcript_revision++
	eng.last_error = ""
	eng.notifyLocked("session")
	snap := eng.snapshotLocked()
	eng.mu.Unlock()
	return CommandResult{OK: true, State: &snap}, nil
}

func (eng *Engine) cmdLoadSession(session_id string) (CommandResult, error) {
	if eng.store == nil {
		return CommandResult{OK: false, Message: "session store unavailable"},
			errors.New("session store unavailable")
	}
	loaded, err := eng.store.Load(session_id)
	if err != nil {
		return CommandResult{OK: false, Message: err.Error()}, err
	}
	eng.mu.Lock()
	if eng.streaming {
		eng.mu.Unlock()
		return CommandResult{OK: false, Message: "cannot load session while streaming"},
			errors.New("cannot load session while streaming")
	}
	loaded.Usage.ContextWindow = eng.context_max
	eng.mu.Unlock()

	// The session remembers the model it last ran on, so restoring it has to
	// rebuild the provider client too: resuming a hyper session on whatever
	// model the profile defaults to now would quietly change what the
	// transcript is talking to. The switcher is called directly rather than
	// through SwitchModel, which would persist the session being replaced.
	client := eng.client
	if loaded.Provider != "" && loaded.Model != "" && eng.model_switcher != nil {
		switched, err := eng.model_switcher(loaded.Provider, loaded.Model)
		if err != nil {
			return CommandResult{OK: false, Message: err.Error()}, err
		}
		client = switched
	}

	eng.mu.Lock()
	eng.client = client
	eng.session = loaded
	eng.transcript_revision++
	eng.last_error = ""
	eng.notifyLocked("session")
	snap := eng.snapshotLocked()
	eng.mu.Unlock()
	return CommandResult{OK: true, State: &snap}, nil
}

func (eng *Engine) cmdListSessions() (CommandResult, error) {
	if eng.store == nil {
		return CommandResult{OK: true}, nil
	}
	list, err := eng.store.List()
	if err != nil {
		return CommandResult{OK: false, Message: err.Error()}, err
	}
	return CommandResult{OK: true, Sessions: list}, nil
}

func (eng *Engine) SendPrompt(ctx context.Context, prompt string) error {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return errors.New("prompt cannot be empty")
	}

	eng.mu.Lock()
	if eng.client == nil {
		eng.mu.Unlock()
		return errors.New("no provider client configured")
	}
	if eng.streaming {
		// A turn is already running: queue the prompt so it steers the
		// active turn's next round (or starts a fresh turn once the current
		// one finishes) instead of being rejected.
		eng.queuePromptLocked(trimmed)
		eng.mu.Unlock()
		return nil
	}
	eng.streaming = true
	eng.last_error = ""
	eng.beginNextTurnLocked(trimmed)
	eng.mu.Unlock()

	return eng.runTurnQueue(ctx)
}

// QueuePrompt queues a prompt behind the active turn without blocking. It
// returns false when no turn is running so the caller can start a fresh turn.
func (eng *Engine) QueuePrompt(prompt string) bool {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return false
	}
	eng.mu.Lock()
	defer eng.mu.Unlock()
	if !eng.streaming {
		return false
	}
	eng.queuePromptLocked(trimmed)
	return true
}

func (eng *Engine) queuePromptLocked(prompt string) {
	eng.queued_prompts = append(eng.queued_prompts, prompt)
	eng.notifyLocked("prompt_queued")
}

// runTurnQueue runs the active turn and any prompts queued behind it. Final
// turn cleanup happens under the same lock that observes an empty queue so a
// concurrent SendPrompt cannot enqueue into a turn that already finished.
func (eng *Engine) runTurnQueue(ctx context.Context) error {
	turn_ctx, cancel := context.WithCancel(ctx)
	eng.mu.Lock()
	eng.cancel_turn = cancel
	eng.mu.Unlock()

	for {
		err := eng.runTurnLoop(turn_ctx)
		cancel()
		if err != nil {
			eng.mu.Lock()
			eng.setLastErrorLocked(err.Error())
			eng.finishTurnLocked()
			eng.mu.Unlock()
			eng.persistSession()
			return err
		}

		eng.mu.Lock()
		next, ok := eng.takeQueuedPromptLocked()
		if !ok {
			eng.finishTurnLocked()
			eng.mu.Unlock()
			eng.persistSession()
			return nil
		}
		turn_ctx, cancel = context.WithCancel(ctx)
		eng.cancel_turn = cancel
		eng.beginNextTurnLocked(next)
		eng.mu.Unlock()
	}
}

func (eng *Engine) finishTurnLocked() {
	eng.streaming = false
	eng.cancel_turn = nil
	eng.live_thinking = ""
	eng.live_content = ""
	eng.active_tools = nil
	eng.queued_prompts = nil
	eng.notifyLocked("turn_end")
}

// takeQueuedPromptLocked pops the oldest queued prompt, if any.
func (eng *Engine) takeQueuedPromptLocked() (string, bool) {
	if len(eng.queued_prompts) == 0 {
		return "", false
	}
	next := eng.queued_prompts[0]
	eng.queued_prompts = eng.queued_prompts[1:]
	return next, true
}

// beginNextTurnLocked appends a prompt as a user entry so the model picks it
// up, resetting the live-output buffers for the new round.
func (eng *Engine) beginNextTurnLocked(prompt string) {
	eng.live_thinking = ""
	eng.live_content = ""
	eng.active_tools = nil
	if len(eng.session.Entries) == 0 {
		eng.session.Title = summarizeTitle(prompt)
	}
	eng.appendEntryLocked(Entry{
		Kind:      EntryUser,
		Content:   prompt,
		Timestamp: time.Now().UTC(),
	})
	eng.notifyLocked("prompt_started")
}

// foldQueuedPrompts moves any prompts queued since the last round into the
// running turn's transcript so the next model round sees them and can steer on
// them. Called at a tool round boundary, where the transcript is already being
// extended, so the prompt reads as fresh input mid-turn.
func (eng *Engine) foldQueuedPrompts() {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	if len(eng.queued_prompts) == 0 {
		return
	}
	queued := eng.queued_prompts
	eng.queued_prompts = nil
	now := time.Now().UTC()
	for _, prompt := range queued {
		eng.appendEntryLocked(Entry{
			Kind:      EntryUser,
			Content:   prompt,
			Timestamp: now,
		})
	}
	eng.notifyLocked("prompts_folded")
}

func (eng *Engine) runTurnLoop(ctx context.Context) error {
	mutated_any := false
	// changed_any survives a verify retry, unlike mutated_any: the end-of-pass
	// checks are about the block the turn produced, not the last round.
	changed_any := false
	verify_rounds := uint32(0)

	for round := uint32(0); round < eng.tool_rounds_max; round++ {
		result, err := eng.streamOneRound(ctx)
		if err != nil {
			return err
		}

		eng.mu.Lock()
		eng.appendEntryLocked(Entry{
			Kind:      EntryAssistant,
			Content:   result.Content,
			Thinking:  result.Thinking,
			ToolCalls: result.ToolCalls,
			Timestamp: time.Now().UTC(),
		})
		eng.recordUsageLocked(result.Usage)
		eng.live_thinking = ""
		eng.live_content = ""
		eng.notifyLocked("assistant_entry")
		eng.mu.Unlock()

		if len(result.ToolCalls) > 0 && eng.tools != nil {
			if eng.executeToolCalls(ctx, result.ToolCalls) {
				mutated_any = true
				changed_any = true
			}
			eng.foldQueuedPrompts()
			continue
		}

		if mutated_any && eng.verifier != nil && verify_rounds < verify_rounds_max {
			feedback, should_retry, handoff, report := eng.runPostTurnVerify(ctx)
			mutated_any = false
			if feedback != "" {
				eng.appendVerifyEntry(feedback, handoff, report)
			}
			if should_retry {
				verify_rounds++
				continue
			}
		}
		eng.runPassVerify(ctx, changed_any)
		return nil
	}
	return fmt.Errorf("exceeded maximum tool rounds (%d)", eng.tool_rounds_max)
}

// runPassVerify runs the end-of-pass checks — the project's own test suite —
// once the turn's work is finished, and records the result as an advisory
// verify entry. It never asks for another round: a suite that was already
// failing, or that fails for a reason outside the diff, would trap the model in
// a retry loop it cannot win. The user sees the finding in the transcript and
// decides.
//
// mutated says whether this turn changed any file at all: a turn that only
// answered a question has no block to test.
func (eng *Engine) runPassVerify(ctx context.Context, mutated bool) {
	if !mutated || eng.pass_verifier == nil {
		return
	}
	eng.mu.RLock()
	work_dir := eng.session.WorkDir
	eng.mu.RUnlock()
	report := eng.pass_verifier(ctx, work_dir)
	if len(report.Diagnostics) == 0 {
		return
	}
	eng.mu.Lock()
	eng.appendEntryLocked(Entry{
		Kind:      EntryVerify,
		Content:   testSuiteFeedback(report),
		Timestamp: time.Now().UTC(),
	})
	eng.notifyLocked("verify_feedback")
	eng.mu.Unlock()
}

// testSuiteFeedback is the transcript text for an advisory suite finding. It is
// worded as a report, not as an instruction: nothing follows it but the reply,
// and the finding is the user's to act on.
func testSuiteFeedback(report verify.Report) string {
	lines := []string{"The project's own test suite reported a problem (advisory):"}
	for _, diagnostic := range report.Diagnostics {
		lines = append(lines, "- "+diagnostic.Format())
	}
	return strings.Join(lines, "\n")
}

func (eng *Engine) streamOneRound(ctx context.Context) (provider.Result, error) {
	var specs []provider.ToolSpec
	if eng.tools != nil {
		specs = eng.tools.Specs()
	}

	eng.mu.Lock()
	req := provider.Request{
		SessionID:    eng.session.ID,
		Model:        eng.session.Model,
		SystemPrompt: eng.system_prompt,
		Messages:     eng.replayMessagesLocked(),
		Tools:        specs,
	}
	// One measure for both the guard and the status bar: the prompt-side cost
	// of what the encoders actually put on the wire (thinking text excluded,
	// since it is never replayed), anchored on the provider's own count when it
	// reported one.
	tokens := eng.contextTokensLocked(req)
	if tokens >= eng.context_max {
		compacted, err := eng.compactContextLocked(ctx, &req)
		if err != nil {
			eng.mu.Unlock()
			return provider.Result{}, err
		}
		if compacted {
			tokens = eng.session.Usage.ContextTokens
			eng.notifyLocked("context_compacted")
		}
	}
	eng.mu.Unlock()

	if tokens >= eng.context_max {
		return provider.Result{}, fmt.Errorf(
			"session context limit reached (%d estimated tokens; limit %d); "+
				"start a new session", tokens, eng.context_max,
		)
	}
	return eng.client.Stream(ctx, req, func(event provider.Event) {
		eng.handleStreamEvent(event)
	})
}

func (eng *Engine) handleStreamEvent(event provider.Event) {
	eng.mu.Lock()
	defer eng.mu.Unlock()

	switch event.Kind {
	case provider.EventThinkingDelta:
		eng.live_thinking += event.Text
		eng.notifyLocked("thinking_delta")
	case provider.EventTextDelta:
		eng.live_content += event.Text
		eng.notifyLocked("text_delta")
	case provider.EventUsage:
		// Ignored here: Usage deltas arrive before the assistant entry exists,
		// so applying them directly would let the readout fall or show partial
		// counts. Totals and the context anchor are recorded once per round in
		// recordUsageLocked, after the transcript entry is appended.
	}
}

// SetActiveToolOutput records the streaming tail of a running tool so the
// transcript can show what it is printing. It is a no-op for a call that is no
// longer active: a tool killed by a cancel can still flush one last chunk.
// The tail is sanitized once here, at the boundary where raw tool bytes enter
// the frame, so no renderer has to re-derive what is safe to draw.
func (eng *Engine) SetActiveToolOutput(call_id string, output string) {
	output = SanitizeToolOutput(output)
	eng.mu.Lock()
	defer eng.mu.Unlock()
	for idx := range eng.active_tools {
		if eng.active_tools[idx].ID != call_id {
			continue
		}
		if eng.active_tools[idx].Preview == output {
			return
		}
		eng.active_tools[idx].Preview = output
		break
	}
	eng.notifyLocked("tool_output")
}

func (eng *Engine) StartSubagent(call_id string, label string, access string, task string) {
	eng.mu.Lock()
	for idx := range eng.active_tools {
		if eng.active_tools[idx].ID == call_id {
			eng.active_tools[idx].Label = strings.TrimSpace(label)
			eng.active_tools[idx].Access = strings.TrimSpace(access)
			eng.active_tools[idx].Task = strings.TrimSpace(task)
			eng.active_tools[idx].Summary = fmt.Sprintf("subagent %s (%s)",
				eng.active_tools[idx].Label, eng.active_tools[idx].Access)
		}
	}
	eng.notifyLocked("subagent_start")
	eng.mu.Unlock()
}

// SetSubagentUsage records a running subagent's context-window usage on its
// active tool row so the delegated block's title can show live usage. A call that
// already finished (and so left active_tools) is dropped: its entry carries the
// last value reported.
func (eng *Engine) SetSubagentUsage(call_id string, tokens uint64) {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	for idx := range eng.active_tools {
		if eng.active_tools[idx].ID != call_id {
			continue
		}
		if eng.active_tools[idx].ContextTokens == tokens {
			return
		}
		eng.active_tools[idx].ContextTokens = tokens
		eng.notifyLocked("subagent_usage")
		return
	}
}

func (eng *Engine) AppendSubagentChild(call_id string, child Entry) {
	eng.mu.Lock()
	for idx := range eng.active_tools {
		if eng.active_tools[idx].ID != call_id {
			continue
		}
		children := eng.active_tools[idx].Children
		replaced := false
		for child_idx := range children {
			if child.ToolCallID != "" && children[child_idx].ToolCallID == child.ToolCallID {
				children[child_idx] = child
				replaced = true
				break
			}
		}
		if !replaced {
			children = append(children, child)
		}
		eng.active_tools[idx].Children = children
		break
	}
	eng.notifyLocked("subagent_child")
	eng.mu.Unlock()
}

// callSummary names a call before it runs, so the transcript shows what the
// tool is doing while it does it. Executors that cannot describe a call fall
// back to its name.
func (eng *Engine) callSummary(call provider.ToolCall) string {
	if summarizer, ok := eng.tools.(ToolCallSummarizer); ok {
		if summary := summarizer.CallSummary(call); summary != "" {
			return summary
		}
	}
	return call.Name
}

func (eng *Engine) executeToolCalls(ctx context.Context, calls []provider.ToolCall) bool {
	mutated := false
	for _, call := range calls {
		activity := ToolActivity{
			ID:      call.ID,
			Name:    call.Name,
			Summary: eng.callSummary(call),
			Status:  ToolRunning,
		}
		eng.mu.Lock()
		eng.active_tools = append(eng.active_tools, activity)
		eng.notifyLocked("tool_start")
		eng.mu.Unlock()

		exec_res := eng.tools.Execute(ctx, call)
		eng.mu.RLock()
		session_id := eng.session.ID
		eng.mu.RUnlock()
		output := boundToolOutput(eng.store, session_id, exec_res.Output)
		if exec_res.Mutated {
			mutated = true
		}
		summary := exec_res.Summary
		if summary == "" {
			summary = call.Name
		}

		eng.mu.Lock()
		var snapshot ToolActivity
		for idx := range eng.active_tools {
			if eng.active_tools[idx].ID == call.ID {
				snapshot = eng.active_tools[idx]
				break
			}
		}
		// Remove the finished tool from active_tools so it is not rendered twice
		// alongside the persisted entry appended right below.
		eng.active_tools = removeToolActivity(eng.active_tools, call.ID)
		if exec_res.UsageDelta != nil {
			eng.session.Usage.TotalInputTokens += exec_res.UsageDelta.InputTokens
			eng.session.Usage.TotalOutputTokens += exec_res.UsageDelta.OutputTokens
			eng.session.Usage.CostUSD += exec_res.UsageDelta.CostUSD
		}
		entry := Entry{
			Kind:       EntryTool,
			ToolCallID: call.ID,
			ToolName:   call.Name,
			Summary:    summary,
			Content:    output,
			Diff:       exec_res.Diff,
			IsError:    exec_res.IsError,
			Timestamp:  time.Now().UTC(),
		}
		if call.Name == "delegate_subagent" {
			entry.Kind = EntrySubagent
			entry.Label = snapshot.Label
			entry.Access = snapshot.Access
			entry.Task = snapshot.Task
			entry.Model = snapshot.Model
			entry.ContextTokens = snapshot.ContextTokens
			entry.Children = slices.Clone(snapshot.Children)
		}
		eng.appendEntryLocked(entry)
		eng.notifyLocked("tool_done")
		eng.mu.Unlock()
	}
	eng.persistSession()
	return mutated
}

func removeToolActivity(items []ToolActivity, call_id string) []ToolActivity {
	for idx, item := range items {
		if item.ID == call_id {
			return append(items[:idx], items[idx+1:]...)
		}
	}
	return items
}

// appendVerifyEntry records a non-empty verification outcome in the transcript.
// A retry and a handoff are both visible to the user, so a turn's last verify
// result is never dropped on the floor. handoff marks the entry as an
// over-budget block being handed back rather than a defect report; report is
// the report the feedback came from (nil when the verifier itself failed) and
// carries the added-line count and budget onto the entry for the transcript.
func (eng *Engine) appendVerifyEntry(feedback string, handoff bool, report *verify.Report) {
	entry := Entry{
		Kind:      EntryVerify,
		Content:   feedback,
		Handoff:   handoff,
		Timestamp: time.Now().UTC(),
	}
	if report != nil {
		entry.AddedLines = report.AddedNonBlankLines
		entry.AddedLinesMax = report.AddedLinesMax
	}
	eng.mu.Lock()
	defer eng.mu.Unlock()
	eng.appendEntryLocked(entry)
	eng.notifyLocked("verify_feedback")
}

// runPostTurnVerify runs the verifier and reports whether the turn should
// retry another model round. handoff is true when the added-line budget is the
// only violation left, i.e. the block is complete and must be handed back.
// The returned pointer is the report behind the feedback, or nil when the
// verifier failed to run.
func (eng *Engine) runPostTurnVerify(
	ctx context.Context,
) (feedback string, should_retry bool, handoff bool, report_ptr *verify.Report) {
	eng.mu.RLock()
	work_dir := eng.session.WorkDir
	eng.mu.RUnlock()

	report, err := eng.verifier(ctx, work_dir)
	eng.mu.Lock()
	if err != nil {
		eng.last_verify = nil
	} else {
		eng.last_verify = cloneVerifyReport(&report)
	}
	eng.notifyLocked("verify")
	eng.mu.Unlock()
	if err != nil {
		return fmt.Sprintf("Verification failed to run: %v", err), false, false, nil
	}
	if len(report.Diagnostics) == 0 {
		return "", false, false, &report
	}
	var lines []string
	handoff = report.HandoffOnly()
	if handoff {
		// The block is over budget with nothing else wrong: retrying cannot
		// resolve it, so close the turn with the handoff instead of pushing
		// another round the agent can only satisfy by cramming or reverting.
		lines = append(lines, "The reviewable block is over budget and otherwise clean.")
	} else {
		lines = append(lines, "Verification found issues in your changes:")
	}
	for _, diag := range report.Diagnostics {
		lines = append(lines, "- "+diag.Format())
	}
	if handoff {
		lines = append(lines, "Stop here: hand off the block in your reply with the verify count, "+
			"the files touched, and numbered next steps. Do not write the handoff to a notes "+
			"file, and do not trim, revert, or commit to clear the budget.")
		return strings.Join(lines, "\n"), false, true, &report
	}
	return strings.Join(lines, "\n"), report.HasDiagnostics(), false, &report
}

// appendEntryLocked is the transcript's only in-place writer: everything else
// replaces eng.session wholesale. A bump here is what lets a renderer trust
// that "same revision" means "same rows".
func (eng *Engine) appendEntryLocked(entry Entry) {
	eng.session.Entries = append(eng.session.Entries, entry)
	eng.session.UpdatedAt = entry.Timestamp
	eng.transcript_revision++
}

func (eng *Engine) recordUsageLocked(usage provider.Usage) {
	if usage.CacheReadTokens != nil && usage.CacheMissTokens != nil {
		eng.session.Usage.CacheReadTokens += *usage.CacheReadTokens
		eng.session.Usage.CacheMissTokens += *usage.CacheMissTokens
		eng.session.Usage.CacheUsageRounds++
	}
	// Anchor the context readout on the provider's prompt-side count for the
	// request that produced this entry. That count covers the transcript as it
	// was when the request was built, so the anchor records how many entries it
	// covered; everything appended since (this assistant reply, tool results)
	// is added by estimate. input+output is used when the provider omits
	// prompt_tokens.
	if prompt := provider.PromptTokens(usage); prompt > 0 {
		covered := max(eng.session.Usage.AnchorEntries, len(eng.session.Entries)-1)
		eng.session.Usage.AnchorTokens = prompt
		eng.session.Usage.AnchorEntries = covered
	}
	eng.session.Usage.TotalInputTokens += usage.InputTokens
	eng.session.Usage.TotalOutputTokens += usage.OutputTokens
	eng.session.Usage.CostUSD += usage.CostUSD
	eng.applyContextTokensLocked(eng.contextTokensLocked(provider.Request{
		SystemPrompt: eng.system_prompt,
		Messages:     eng.replayMessagesLocked(),
	}))
}

// applyContextTokensLocked records this engine's context-window usage and
// reports it to the owner, if any. A subagent's parent uses the report to put
// live usage on the delegated block's title; the orchestrator has no owner and
// reports through the status bar instead.
func (eng *Engine) applyContextTokensLocked(tokens uint64) {
	if tokens == eng.session.Usage.ContextTokens {
		return
	}
	eng.session.Usage.ContextTokens = tokens
	if eng.on_context == nil {
		return
	}
	// Lock order is subagent-then-parent: a parent engine never reaches into a
	// child's lock, so calling the hook under the lock cannot deadlock.
	eng.on_context(tokens)
}

// contextTokensLocked returns the prompt-side tokens the context window
// currently holds: the anchored provider count plus an estimate of entries
// appended after the anchor, or a plain estimate of the request when there is
// no anchor yet. Compaction resets the high-water mark; provider reporting
// changes alone do not make the readout go backwards.
func (eng *Engine) contextTokensLocked(req provider.Request) uint64 {
	usage := eng.session.Usage
	candidate := provider.EstimateRequestTokens(req)
	if usage.AnchorTokens > 0 {
		// The anchor already paid for the system prompt and tool specs, so only
		// transcript entries appended since that request need estimating.
		start := int(min(eng.session.ReplayStart, uint64(len(eng.session.Entries))))
		from := min(max(start, usage.AnchorEntries), len(eng.session.Entries))
		candidate = usage.AnchorTokens +
			provider.EstimateTotalTokens(buildProviderMessages(eng.session.Entries[from:]))
	}
	return max(candidate, usage.ContextTokens)
}

func (eng *Engine) setLastErrorLocked(msg string) {
	eng.last_error = msg
	eng.notifyLocked("error")
}

func (eng *Engine) persistSession() {
	if eng.store == nil {
		return
	}
	eng.mu.RLock()
	snapshot := eng.session
	snapshot.Entries = publishEntries(eng.session.Entries)
	eng.mu.RUnlock()
	_ = eng.store.Save(snapshot)
}

func buildProviderMessages(entries []Entry) []provider.Message {
	messages := make([]provider.Message, 0, len(entries))
	for _, entry := range entries {
		switch entry.Kind {
		case EntryUser, EntryVerify:
			messages = append(messages, provider.Message{
				Role:    provider.RoleUser,
				Content: entry.Content,
			})
		case EntryAssistant:
			messages = append(messages, provider.Message{
				Role:      provider.RoleAssistant,
				Content:   entry.Content,
				Thinking:  entry.Thinking,
				ToolCalls: entry.ToolCalls,
			})
		case EntryTool, EntrySubagent:
			// Subagent reports must reach the model as the tool result for the
			// delegate_subagent call, otherwise the provider sees an unanswered
			// tool call and the delegation is invisible to the orchestrator.
			messages = append(messages, provider.Message{
				Role:       provider.RoleTool,
				ToolCallID: entry.ToolCallID,
				Content:    entry.Content,
			})
		}
	}
	return messages
}

func summarizeTitle(prompt string) string {
	first_line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	if len(first_line) > 60 {
		return first_line[:57] + "..."
	}
	return first_line
}
