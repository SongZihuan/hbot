package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

const kernelProtocolPrompt = `You are a single continuously running digital employee.
- User messages are external event observations, not traditional chat turns.
- Your plain text output is internal reasoning/notes for yourself and will NOT be sent externally; use tools to reply, record tasks, or take any external action.
- Every delivered inbox event has a numeric inbox_id. You MUST call inbox__mark_read with its inbox_id once handled (or transferred to your workboard/clock) before sleeping.
- When no further actions remain for this wake cycle, stop calling tools to return to sleep.`

const compactSystemPrompt = `Summarize the following earlier timeline entries of a single-mind digital employee.
Preserve all unresolved task references, IDs (chat_id, run_id, task_id, event_id), decisions, key facts, and lessons learned.
Respond concisely with plain text only.`

// EngineConfig configures the single-mind core Engine.
type EngineConfig struct {
	BotID              string
	SystemPrompt       string
	MaxSteps           int
	MaxTokens          int
	TimelineLimit      int
	CompactThreshold   int
	TurnTimeout        time.Duration
	MaxToolOutputBytes int
	MaxInboxAttempts   int
	MaxSleepRejects    int
	InterruptGrace     time.Duration
	PassiveMaxBatch    int
	PassiveMaxWait     time.Duration
	DisableSelfMount   bool
	DefaultHooks       []contract.HookSpec
	DefaultRoutines    []contract.RoutineSpec
}

// EngineDeps groups the driven ports and configuration injected into Engine.
type EngineDeps struct {
	Config EngineConfig
	Model  contract.Model
	Memory contract.MemoryStore
	Hub    MCPHub
	Triage EventTriage
	Logger *slog.Logger
}

// Engine is the single-mind bot runtime kernel.
// It depends strictly on abstract ports (contract.Model, contract.MemoryStore, MCPHub, EventTriage)
// and never imports peer internal implementation packages.
type Engine struct {
	cfg      EngineConfig
	model    contract.Model
	memory   contract.MemoryStore
	hub      MCPHub
	triage   EventTriage
	hooks    *HookRunner
	routines *RoutineExecutor
	logger   *slog.Logger

	wakeCh chan struct{}

	// Actor state guarded by mu.
	mu              sync.Mutex
	busy            bool
	currentActivity string
	interruptCh     chan struct{} // replaced per wake cycle when busy
	queuedMidTurn   []contract.InboxEvent
	passiveUnread   int
	passiveSince    time.Time

	// In-memory fallback storage when MemoryStore is nil (unit tests / stateless mode).
	memNextID   int64
	memInbox    []contract.InboxEvent
	memSeen     map[string]bool
	memTimeline []contract.Message
	memSummary  *contract.TimelineSummary
}

// NewEngine constructs a single-mind core Engine from its injected ports.
func NewEngine(deps EngineDeps) *Engine {
	cfg := deps.Config
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 32
	}
	if cfg.TimelineLimit <= 0 {
		cfg.TimelineLimit = 40
	}
	if cfg.CompactThreshold <= 0 {
		cfg.CompactThreshold = 50
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 5 * time.Minute
	}
	if cfg.MaxToolOutputBytes <= 0 {
		cfg.MaxToolOutputBytes = 16384
	}
	if cfg.MaxInboxAttempts <= 0 {
		cfg.MaxInboxAttempts = 3
	}
	if cfg.MaxSleepRejects <= 0 {
		cfg.MaxSleepRejects = 2
	}
	if cfg.InterruptGrace <= 0 {
		cfg.InterruptGrace = 1500 * time.Millisecond
	}
	if cfg.PassiveMaxBatch <= 0 {
		cfg.PassiveMaxBatch = 20
	}
	if cfg.PassiveMaxWait <= 0 {
		cfg.PassiveMaxWait = 10 * time.Minute
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	triage := deps.Triage
	if triage == nil {
		triage = DefaultTriage{}
	}
	e := &Engine{
		cfg:      cfg,
		model:    deps.Model,
		memory:   deps.Memory,
		hub:      deps.Hub,
		triage:   triage,
		hooks:    NewHookRunner(deps.Memory, logger),
		routines: NewRoutineExecutor(deps.Memory),
		logger:   logger,
		wakeCh:   make(chan struct{}, 1),
		memSeen:  make(map[string]bool),
	}
	if err := e.hooks.Seed(context.Background(), cfg.DefaultHooks); err != nil {
		logger.Warn("core: seed default hooks failed", "err", err)
	}
	if err := e.routines.Seed(context.Background(), cfg.DefaultRoutines); err != nil {
		logger.Warn("core: seed default routines failed", "err", err)
	}
	return e
}

// Run runs the Actor dual-loop: a concurrent event ingress loop feeding the persistent
// inbox, and a single serial mind work loop consuming unread events until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	var ingressWG sync.WaitGroup
	if e.hub != nil {
		events := e.hub.Events()
		ingressWG.Add(1)
		go func() {
			defer ingressWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case ev := <-events:
					if err := e.IngestEvent(ctx, ev); err != nil && ctx.Err() == nil {
						e.logger.Error("core: ingest event failed",
							"bot_id", e.cfg.BotID,
							"endpoint", ev.EndpointID,
							"event_id", ev.EventID,
							"err", err,
						)
					}
				}
			}
		}()
	}

	defer ingressWG.Wait()

	// Crash recovery: immediately check for any persisted unread events from before restart.
	e.signalWake()

	for {
		if ctx.Err() != nil {
			return nil
		}
		batch, err := e.drainWakeBatch(ctx, false)
		if err != nil && ctx.Err() == nil {
			e.logger.Error("core: drain inbox failed", "err", err)
		}
		if len(batch) > 0 {
			if err := e.runWakeCycle(ctx, batch); err != nil && ctx.Err() == nil {
				e.logger.Error("core: wake cycle failed", "bot_id", e.cfg.BotID, "err", err)
				sleepRetry(ctx, time.Second)
			}
			continue
		}

		// Compute optional timer for accumulated passive events.
		var passiveTimer *time.Timer
		var passiveCh <-chan time.Time
		e.mu.Lock()
		if e.passiveUnread > 0 && !e.passiveSince.IsZero() {
			rem := e.cfg.PassiveMaxWait - time.Since(e.passiveSince)
			if rem <= 0 {
				rem = time.Millisecond
			}
			passiveTimer = time.NewTimer(rem)
			passiveCh = passiveTimer.C
		}
		e.mu.Unlock()

		select {
		case <-ctx.Done():
			if passiveTimer != nil {
				passiveTimer.Stop()
			}
			return nil
		case <-e.wakeCh:
			if passiveTimer != nil {
				passiveTimer.Stop()
			}
		case <-passiveCh:
			batch, err := e.drainWakeBatch(ctx, true)
			if err != nil && ctx.Err() == nil {
				e.logger.Error("core: drain passive inbox failed", "err", err)
			}
			if len(batch) > 0 {
				if err := e.runWakeCycle(ctx, batch); err != nil && ctx.Err() == nil {
					e.logger.Error("core: passive wake cycle failed", "bot_id", e.cfg.BotID, "err", err)
					sleepRetry(ctx, time.Second)
				}
			}
		}
	}
}

// IngestEvent triages and durably enqueues ev into the inbox (atomically advancing cursor).
// It is safe to call concurrently with Run or HandleEvent.
func (e *Engine) IngestEvent(ctx context.Context, ev IncomingEvent) error {
	e.mu.Lock()
	busy := e.busy
	activity := e.currentActivity
	e.mu.Unlock()

	triageCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	action, err := e.triage.Triage(triageCtx, TriageInput{
		Event:           ev,
		EngineBusy:      busy,
		CurrentActivity: activity,
	})
	cancel()
	if err != nil || !action.Valid() {
		if busy {
			action = TriageInject
		} else {
			action = TriageNextTurn
		}
	}

	if action == TriageDrop {
		if e.memory != nil && ev.Cursor != "" && ev.EventName != "" {
			_ = e.memory.SaveEventCursor(ctx, contract.EventCursor{
				EndpointID: ev.EndpointID,
				EventName:  ev.EventName,
				Cursor:     ev.Cursor,
				UpdatedAt:  time.Now().UTC(),
			})
		}
		e.logger.Debug("core: dropped event by triage", "endpoint", ev.EndpointID, "event_id", ev.EventID)
		return nil
	}

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	inEv := contract.InboxEvent{
		EndpointID: ev.EndpointID,
		EventID:    ev.EventID,
		EventName:  ev.EventName,
		Cursor:     ev.Cursor,
		Text:       ev.Text,
		RawData:    ev.RawData,
		Status:     contract.InboxUnread,
		Policy:     string(action),
		Timestamp:  ts,
		ReceivedAt: time.Now().UTC(),
	}

	id, newly, err := e.enqueueInbox(ctx, inEv)
	if err != nil {
		return err
	}
	if !newly {
		e.logger.Debug("core: skipping duplicate event", "endpoint", ev.EndpointID, "event_id", ev.EventID)
		return nil
	}
	inEv.ID = id

	e.mu.Lock()
	switch action {
	case TriageInterrupt:
		if e.busy {
			e.queuedMidTurn = append(e.queuedMidTurn, inEv)
			e.triggerInterruptLocked()
		}
		e.mu.Unlock()
		e.signalWake()
	case TriageInject:
		if e.busy {
			e.queuedMidTurn = append(e.queuedMidTurn, inEv)
		}
		e.mu.Unlock()
		e.signalWake()
	case TriagePassive:
		e.passiveUnread++
		if e.passiveSince.IsZero() {
			e.passiveSince = time.Now()
		}
		shouldWake := e.passiveUnread >= e.cfg.PassiveMaxBatch
		e.mu.Unlock()
		if shouldWake {
			e.signalWake()
		}
	default: // TriageNextTurn
		e.mu.Unlock()
		e.signalWake()
	}
	return nil
}

// HandleEvent ingests ev and runs a single synchronous wake cycle if newly recorded.
func (e *Engine) HandleEvent(ctx context.Context, ev IncomingEvent) error {
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	inEv := contract.InboxEvent{
		EndpointID: ev.EndpointID,
		EventID:    ev.EventID,
		EventName:  ev.EventName,
		Cursor:     ev.Cursor,
		Text:       ev.Text,
		RawData:    ev.RawData,
		Status:     contract.InboxUnread,
		Policy:     string(TriageNextTurn),
		Timestamp:  ts,
		ReceivedAt: time.Now().UTC(),
	}
	id, newly, err := e.enqueueInbox(ctx, inEv)
	if err != nil {
		return err
	}
	if !newly {
		e.logger.Debug("core: skipping duplicate event", "endpoint", ev.EndpointID, "event_id", ev.EventID)
		return nil
	}
	inEv.ID = id
	return e.runWakeCycle(ctx, []contract.InboxEvent{inEv})
}

// ListTools returns all exposed tools: external MCP tools, kernel meta-tools, and routines.
func (e *Engine) ListTools() []contract.ToolSpec {
	return e.listAllTools(context.Background())
}

// ListHooks returns persisted or in-memory lifecycle hooks.
func (e *Engine) ListHooks(ctx context.Context, slot contract.HookSlot) ([]contract.HookSpec, error) {
	return e.hooks.List(ctx, slot)
}

// DeleteHook removes a lifecycle hook by ID.
func (e *Engine) DeleteHook(ctx context.Context, id string) error {
	return e.hooks.Delete(ctx, id)
}

func (e *Engine) listAllTools(ctx context.Context) []contract.ToolSpec {
	var out []contract.ToolSpec
	if e.hub != nil {
		out = append(out, e.hub.ListTools()...)
	}
	out = append(out, e.metaToolSpecs()...)
	out = append(out, e.routines.ToolSpecs(ctx)...)
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

func (e *Engine) toolExists(ctx context.Context, name string) bool {
	for _, t := range e.listAllTools(ctx) {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (e *Engine) callAnyTool(ctx context.Context, name string, args []byte, markTurnRead func([]int64)) (contract.ToolResult, error) {
	if isMetaTool(name) {
		return e.callMetaTool(ctx, name, args, markTurnRead)
	}
	if strings.HasPrefix(name, routinePrefix) {
		return e.routines.Execute(ctx, name, args, func(subCtx context.Context, subName string, subArgs []byte) (contract.ToolResult, error) {
			return e.callAnyTool(subCtx, subName, subArgs, markTurnRead)
		})
	}
	if e.hub == nil {
		return contract.ToolResult{Name: name, Content: "no MCP hub configured", IsError: true}, nil
	}
	return e.hub.CallTool(ctx, name, args)
}

func (e *Engine) runWakeCycle(ctx context.Context, batch []contract.InboxEvent) error {
	turnCtx, cancel := context.WithTimeout(ctx, e.cfg.TurnTimeout)
	defer cancel()

	intCh := make(chan struct{})
	e.mu.Lock()
	e.busy = true
	e.interruptCh = intCh
	e.currentActivity = summarizeBatchActivity(batch)
	e.mu.Unlock()

	defer func() {
		e.mu.Lock()
		e.busy = false
		e.interruptCh = nil
		e.currentActivity = ""
		e.mu.Unlock()
	}()

	pendingUnread := make(map[int64]contract.InboxEvent, len(batch))
	for _, ev := range batch {
		if ev.ID > 0 {
			pendingUnread[ev.ID] = ev
		}
	}
	markTurnRead := func(ids []int64) {
		for _, id := range ids {
			delete(pendingUnread, id)
		}
	}

	failRemaining := func(err error) {
		if len(pendingUnread) == 0 {
			return
		}
		ids := sortedIDs(pendingUnread)
		msg := "turn failed"
		if err != nil {
			msg = err.Error()
		}
		if rerr := e.recordInboxFailure(context.Background(), ids, msg, e.cfg.MaxInboxAttempts); rerr != nil {
			e.logger.Warn("core: record inbox failure failed", "err", rerr)
		}
	}

	nowStr := time.Now().Format(time.RFC3339)
	sysVars := map[string]any{
		"now": nowStr,
		"bot": map[string]any{"id": e.cfg.BotID},
	}
	hookCaller := func(hCtx context.Context, name string, args []byte) (contract.ToolResult, error) {
		return e.callAnyTool(hCtx, name, args, markTurnRead)
	}
	systemPrompt := buildSystemPrompt(e.cfg.SystemPrompt, e.hooks.RunSlot(turnCtx, contract.HookBeforeSystem, sysVars, hookCaller, defaultHookTotalMaxBytes))

	var messages []contract.Message
	sum, err := e.loadSummary(turnCtx)
	if err != nil {
		failRemaining(err)
		return fmt.Errorf("core: load summary: %w", err)
	}
	if sum != nil && strings.TrimSpace(sum.Summary) != "" {
		messages = append(messages, contract.Message{
			Role:    contract.RoleAssistant,
			Content: "[Recent timeline summary]\n" + sum.Summary,
		})
	}
	active, err := e.listActiveTimeline(turnCtx, e.cfg.TimelineLimit)
	if err != nil {
		failRemaining(err)
		return fmt.Errorf("core: list active timeline: %w", err)
	}
	messages = append(messages, sanitizeTimelineMessages(active)...)

	wakeVars := buildWakeVars(nowStr, e.cfg.BotID, batch)
	beforeWakeText := e.hooks.RunSlot(turnCtx, contract.HookBeforeWake, wakeVars, hookCaller, defaultHookTotalMaxBytes)

	userMsg := contract.Message{
		Role:      contract.RoleUser,
		Content:   formatWakeMessage(nowStr, beforeWakeText, batch),
		CreatedAt: time.Now().UTC(),
	}
	// Defer persisting userMsg until the first model step succeeds so failed
	// retries do not pollute the timeline with duplicate wakeup entries.
	userPersisted := false
	messages = append(messages, userMsg)

	e.logger.Info("core: wake cycle started", "bot_id", e.cfg.BotID, "events", len(batch))

	budget := NewBudgetTracker(Budget{
		MaxSteps:  e.cfg.MaxSteps,
		MaxTokens: e.cfg.MaxTokens,
		Timeout:   e.cfg.TurnTimeout,
	})

	sleepRejects := 0
	budgetWarned := false
	var finalNote string

	drainMidTurn := func() error {
		mid := e.popMidTurnEvents()
		if len(mid) == 0 {
			return nil
		}
		for _, ev := range mid {
			if ev.ID > 0 {
				pendingUnread[ev.ID] = ev
			}
		}
		msg := contract.Message{
			Role:      contract.RoleUser,
			Content:   formatWakeMessage(time.Now().Format(time.RFC3339), "", mid),
			CreatedAt: time.Now().UTC(),
		}
		if _, err := e.appendTimeline(turnCtx, msg); err != nil {
			return err
		}
		messages = append(messages, msg)
		e.logger.Info("core: mid-turn events folded", "count", len(mid))
		return nil
	}

	for {
		if err := budget.CheckStep(turnCtx); err != nil {
			failRemaining(err)
			return err
		}
		if err := drainMidTurn(); err != nil {
			failRemaining(err)
			return err
		}

		tools := e.listAllTools(turnCtx)

		// Step context is immediately cancelled if an interrupt event arrives while generating.
		stepCtx, cancelStep := context.WithCancel(turnCtx)
		intWatch := e.currentInterruptChan()
		stopWatch := make(chan struct{})
		interrupted := make(chan struct{}, 1)
		go func() {
			select {
			case <-intWatch:
				select {
				case interrupted <- struct{}{}:
				default:
				}
				cancelStep()
			case <-stopWatch:
			case <-stepCtx.Done():
			}
		}()

		stepStart := time.Now()
		resp, err := e.model.Generate(stepCtx, contract.ModelRequest{
			System:   systemPrompt,
			Messages: messages,
			Tools:    tools,
		})
		close(stopWatch)
		cancelStep()

		if err != nil {
			wasInterrupted := false
			select {
			case <-interrupted:
				wasInterrupted = true
			default:
			}
			if wasInterrupted && turnCtx.Err() == nil {
				e.logger.Info("core: model generation interrupted by urgent event")
				e.resetInterruptChan()
				if derr := drainMidTurn(); derr != nil {
					failRemaining(derr)
					return derr
				}
				continue
			}
			failRemaining(err)
			return fmt.Errorf("core: model generate: %w", err)
		}

		totalTokens := resp.Usage.TotalTokens
		if totalTokens == 0 {
			totalTokens = resp.Usage.InputTokens + resp.Usage.OutputTokens
		}
		e.logger.Info("core: model step completed",
			"step", budget.Steps(),
			"tool_calls", len(resp.ToolCalls),
			"tokens", totalTokens,
			"duration", time.Since(stepStart).Round(time.Millisecond),
		)
		if err := budget.AddTokens(totalTokens); err != nil {
			failRemaining(err)
			return err
		}

		if !userPersisted {
			if _, err := e.appendTimeline(turnCtx, userMsg); err != nil {
				failRemaining(err)
				return fmt.Errorf("core: append wakeup message: %w", err)
			}
			userPersisted = true
		}

		assistantMsg := contract.Message{
			Role:      contract.RoleAssistant,
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
			CreatedAt: time.Now().UTC(),
		}
		if _, err := e.appendTimeline(turnCtx, assistantMsg); err != nil {
			failRemaining(err)
			return fmt.Errorf("core: append assistant message: %w", err)
		}
		messages = append(messages, assistantMsg)

		// Sleep Gate: model wants to sleep when returning 0 tool calls.
		if len(resp.ToolCalls) == 0 {
			// If new events arrived during model generation, keep going immediately.
			if err := drainMidTurn(); err != nil {
				failRemaining(err)
				return err
			}
			if len(e.peekMidTurnEvents()) > 0 {
				continue
			}
			// Check built-in unread inbox guard + mounted before_sleep hooks.
			remaining := sortedIDs(pendingUnread)
			sleepVars := map[string]any{
				"now":        time.Now().Format(time.RFC3339),
				"bot":        map[string]any{"id": e.cfg.BotID},
				"turn":       map[string]any{"steps": budget.Steps(), "summary": TruncateUTF8(resp.Content, 1024)},
				"unread_ids": remaining,
			}
			var gateReasons []string
			if len(remaining) > 0 {
				gateReasons = append(gateReasons, fmt.Sprintf(
					"Unread inbox events remain unacknowledged: %v. Handle them (or record them on your workboard/clock) and call inbox__mark_read with their inbox_id before sleeping.",
					remaining,
				))
			}
			if hookNote := e.hooks.RunSlot(turnCtx, contract.HookBeforeSleep, sleepVars, hookCaller, defaultHookTotalMaxBytes); hookNote != "" {
				gateReasons = append(gateReasons, hookNote)
			}
			if len(gateReasons) == 0 {
				finalNote = resp.Content
				break
			}
			sleepRejects++
			if sleepRejects > e.cfg.MaxSleepRejects {
				err := fmt.Errorf("%w: sleep gate rejected %d times (unread=%v)", contract.ErrBudgetExceeded, sleepRejects, remaining)
				failRemaining(err)
				return err
			}
			remindMsg := contract.Message{
				Role:      contract.RoleUser,
				Content:   "[sleep gate]\n" + strings.Join(gateReasons, "\n\n"),
				CreatedAt: time.Now().UTC(),
			}
			if _, err := e.appendTimeline(turnCtx, remindMsg); err != nil {
				failRemaining(err)
				return err
			}
			messages = append(messages, remindMsg)
			e.logger.Info("core: sleep rejected by gate", "rejects", sleepRejects, "unread", remaining)
			continue
		}

		// Execute requested tools sequentially with interrupt grace handling.
		// Never interleave user/event messages inside the tool_calls response block;
		// fold mid-turn events strictly after all tool_call_ids have a RoleTool reply.
		skipRemaining := false
		for _, tc := range resp.ToolCalls {
			tr := contract.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
			}
			if !skipRemaining {
				select {
				case <-e.currentInterruptChan():
					skipRemaining = true
				default:
				}
			}
			if skipRemaining {
				tr.IsError = true
				tr.Content = fmt.Sprintf("tool %s skipped due to urgent interrupt", tc.Name)
			} else {
				toolCtx, cancelTool := context.WithCancel(turnCtx)
				intWatch := e.currentInterruptChan()
				stopToolWatch := make(chan struct{})
				toolInterrupted := make(chan struct{}, 1)
				go func() {
					select {
					case <-intWatch:
						// Give short tools a brief grace window to complete cleanly before hard cancel.
						timer := time.NewTimer(e.cfg.InterruptGrace)
						defer timer.Stop()
						select {
						case <-timer.C:
							select {
							case toolInterrupted <- struct{}{}:
							default:
							}
							cancelTool()
						case <-stopToolWatch:
						case <-toolCtx.Done():
						}
					case <-stopToolWatch:
					case <-toolCtx.Done():
					}
				}()

				toolStart := time.Now()
				res, err := e.callAnyTool(toolCtx, tc.Name, tc.Arguments, markTurnRead)
				close(stopToolWatch)
				cancelTool()

				wasToolInterrupted := false
				select {
				case <-toolInterrupted:
					wasToolInterrupted = true
				default:
				}
				if wasToolInterrupted || (err != nil && errors.Is(err, context.Canceled) && turnCtx.Err() == nil) {
					tr.IsError = true
					tr.Content = fmt.Sprintf("tool %s was interrupted by an urgent event before finishing; external side effect may or may not have completed", tc.Name)
					e.resetInterruptChan()
					skipRemaining = true
				} else if err != nil {
					tr.IsError = true
					tr.Content = err.Error()
				} else {
					tr.Content = res.Content
					tr.IsError = res.IsError
				}
				tr.Content = TruncateUTF8(tr.Content, e.cfg.MaxToolOutputBytes)

				e.logger.Info("core: tool call completed",
					"tool", tc.Name,
					"is_error", tr.IsError,
					"duration", time.Since(toolStart).Round(time.Millisecond),
				)
			}
			toolMsg := contract.Message{
				Role:       contract.RoleTool,
				ToolResult: &tr,
				CreatedAt:  time.Now().UTC(),
			}
			if _, err := e.appendTimeline(turnCtx, toolMsg); err != nil {
				failRemaining(err)
				return fmt.Errorf("core: append tool message: %w", err)
			}
			messages = append(messages, toolMsg)
		}
		if skipRemaining {
			e.resetInterruptChan()
		}

		// Fold any urgent/inject events AFTER all tool responses for this assistant step.
		if len(e.peekMidTurnEvents()) > 0 {
			if derr := drainMidTurn(); derr != nil {
				failRemaining(derr)
				return derr
			}
		}

		// Soft-landing reminder: warn the agent once when <= 2 steps remain so it can wrap up cleanly.
		if e.cfg.MaxSteps >= 4 && !budgetWarned {
			remaining := e.cfg.MaxSteps - budget.Steps()
			if remaining > 0 && remaining <= 2 {
				budgetWarned = true
				messages = append(messages, contract.Message{
					Role: contract.RoleUser,
					Content: fmt.Sprintf(
						"[budget warning] You have only %d step(s) remaining in this wake cycle (%d/%d used). Wrap up now: record any unfinished work on your workboard, send a status update if needed, call inbox__mark_read for delivered events, and stop calling tools to sleep.",
						remaining, budget.Steps(), e.cfg.MaxSteps,
					),
					CreatedAt: time.Now().UTC(),
				})
				e.logger.Info("core: injected step budget warning", "remaining", remaining, "max_steps", e.cfg.MaxSteps)
			}
		}
	}

	e.logger.Info("core: wake cycle completed",
		"bot_id", e.cfg.BotID,
		"steps", budget.Steps(),
		"tokens", budget.Tokens(),
	)

	// Optional rolling timeline compaction on normal sleep approval.
	e.maybeCompactTimeline(turnCtx, sum, budget.Steps(), finalNote)
	return nil
}

func (e *Engine) maybeCompactTimeline(ctx context.Context, prevSum *contract.TimelineSummary, steps int, _ string) {
	if e.cfg.CompactThreshold <= 0 {
		return
	}
	active, err := e.listActiveTimeline(ctx, e.cfg.CompactThreshold+1)
	if err != nil || len(active) <= e.cfg.CompactThreshold {
		return
	}
	cut := len(active) / 2
	if cut <= 0 {
		return
	}
	older := active[:cut]
	cutID := older[len(older)-1].ID

	var b strings.Builder
	if prevSum != nil && strings.TrimSpace(prevSum.Summary) != "" {
		b.WriteString("Previous summary:\n")
		b.WriteString(prevSum.Summary)
		b.WriteString("\n\n")
	}
	b.WriteString("Earlier entries to merge:\n")
	for _, m := range older {
		b.WriteString(string(m.Role))
		b.WriteString(": ")
		if m.ToolResult != nil {
			b.WriteString(m.ToolResult.Name)
			b.WriteString(" => ")
			b.WriteString(TruncateUTF8(m.ToolResult.Content, 300))
		} else {
			b.WriteString(TruncateUTF8(m.Content, 400))
		}
		b.WriteByte('\n')
	}

	compactCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := e.model.Generate(compactCtx, contract.ModelRequest{
		System:    compactSystemPrompt,
		Messages:  []contract.Message{{Role: contract.RoleUser, Content: b.String()}},
		MaxTokens: 512,
	})
	if err != nil || strings.TrimSpace(resp.Content) == "" {
		e.logger.Warn("core: timeline compaction skipped", "err", err)
		return
	}
	totalSteps := steps
	if prevSum != nil {
		totalSteps += prevSum.StepCount
	}
	if err := e.compactTimeline(ctx, cutID, contract.TimelineSummary{
		Summary:       TruncateUTF8(strings.TrimSpace(resp.Content), 2048),
		CompactedUpTo: cutID,
		StepCount:     totalSteps,
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		e.logger.Warn("core: persist compacted timeline failed", "err", err)
	}
}

func (e *Engine) signalWake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *Engine) currentInterruptChan() chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.interruptCh == nil {
		e.interruptCh = make(chan struct{})
	}
	return e.interruptCh
}

func (e *Engine) triggerInterruptLocked() {
	if e.interruptCh == nil {
		return
	}
	select {
	case <-e.interruptCh:
		// Already closed.
	default:
		close(e.interruptCh)
	}
}

func (e *Engine) resetInterruptChan() {
	e.mu.Lock()
	if e.busy {
		e.interruptCh = make(chan struct{})
	}
	e.mu.Unlock()
}

func (e *Engine) popMidTurnEvents() []contract.InboxEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.queuedMidTurn) == 0 {
		return nil
	}
	out := e.queuedMidTurn
	e.queuedMidTurn = nil
	return out
}

func (e *Engine) peekMidTurnEvents() []contract.InboxEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.queuedMidTurn
}

func (e *Engine) drainWakeBatch(ctx context.Context, includePassiveOnly bool) ([]contract.InboxEvent, error) {
	unread, err := e.listInbox(ctx, contract.InboxUnread, 50)
	if err != nil {
		return nil, err
	}
	if len(unread) == 0 {
		e.mu.Lock()
		e.passiveUnread = 0
		e.passiveSince = time.Time{}
		e.mu.Unlock()
		return nil, nil
	}

	hasActive := false
	passiveCount := 0
	for _, ev := range unread {
		if TriageAction(ev.Policy) == TriagePassive {
			passiveCount++
		} else {
			hasActive = true
		}
	}
	if !hasActive && !includePassiveOnly && passiveCount < e.cfg.PassiveMaxBatch {
		e.mu.Lock()
		e.passiveUnread = passiveCount
		if e.passiveSince.IsZero() {
			e.passiveSince = time.Now()
		}
		e.mu.Unlock()
		return nil, nil
	}

	// All unread events (active + passive piggybacking) wake together in order.
	e.mu.Lock()
	e.passiveUnread = 0
	e.passiveSince = time.Time{}
	e.queuedMidTurn = nil
	e.mu.Unlock()
	return unread, nil
}

// --- Storage helpers supporting both MemoryStore and in-memory fallback ---

func (e *Engine) enqueueInbox(ctx context.Context, ev contract.InboxEvent) (int64, bool, error) {
	if e.memory != nil {
		return e.memory.EnqueueInbox(ctx, ev)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if ev.EventID != "" {
		key := ev.EndpointID + "\x00" + ev.EventID
		if e.memSeen[key] {
			return 0, false, nil
		}
		e.memSeen[key] = true
	}
	e.memNextID++
	ev.ID = e.memNextID
	ev.Status = contract.InboxUnread
	e.memInbox = append(e.memInbox, ev)
	return ev.ID, true, nil
}

func (e *Engine) listInbox(ctx context.Context, status contract.InboxStatus, limit int) ([]contract.InboxEvent, error) {
	if e.memory != nil {
		return e.memory.ListInbox(ctx, status, limit)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []contract.InboxEvent
	for _, ev := range e.memInbox {
		if status == "" || ev.Status == status {
			out = append(out, ev)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (e *Engine) markInboxRead(ctx context.Context, ids []int64) error {
	if e.memory != nil {
		return e.memory.MarkInboxRead(ctx, ids)
	}
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	e.mu.Lock()
	for i := range e.memInbox {
		if _, ok := set[e.memInbox[i].ID]; ok {
			e.memInbox[i].Status = contract.InboxRead
		}
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) recordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error {
	if e.memory != nil {
		return e.memory.RecordInboxFailure(ctx, ids, errMsg, maxAttempts)
	}
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	e.mu.Lock()
	for i := range e.memInbox {
		if _, ok := set[e.memInbox[i].ID]; !ok {
			continue
		}
		if e.memInbox[i].Status == contract.InboxRead {
			continue
		}
		e.memInbox[i].Attempts++
		e.memInbox[i].LastError = errMsg
		if maxAttempts > 0 && e.memInbox[i].Attempts >= maxAttempts {
			e.memInbox[i].Status = contract.InboxDead
		}
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) appendTimeline(ctx context.Context, msg contract.Message) (int64, error) {
	if e.memory != nil {
		return e.memory.AppendTimeline(ctx, msg)
	}
	e.mu.Lock()
	e.memNextID++
	msg.ID = e.memNextID
	e.memTimeline = append(e.memTimeline, msg)
	e.mu.Unlock()
	return msg.ID, nil
}

func (e *Engine) listActiveTimeline(ctx context.Context, limit int) ([]contract.Message, error) {
	if e.memory != nil {
		return e.memory.ListActiveTimeline(ctx, limit)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	msgs := e.memTimeline
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := make([]contract.Message, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (e *Engine) compactTimeline(ctx context.Context, upToID int64, sum contract.TimelineSummary) error {
	if e.memory != nil {
		return e.memory.CompactTimeline(ctx, upToID, sum)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	kept := make([]contract.Message, 0, len(e.memTimeline))
	for _, m := range e.memTimeline {
		if m.ID > upToID {
			kept = append(kept, m)
		}
	}
	e.memTimeline = kept
	copySum := sum
	e.memSummary = &copySum
	return nil
}

func (e *Engine) loadSummary(ctx context.Context) (*contract.TimelineSummary, error) {
	if e.memory != nil {
		return e.memory.LoadSummary(ctx)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.memSummary == nil {
		return nil, nil
	}
	copySum := *e.memSummary
	return &copySum, nil
}

// --- Prompt formatting helpers ---

func buildSystemPrompt(userPrompt, beforeSystemText string) string {
	var parts []string
	parts = append(parts, kernelProtocolPrompt)
	if u := strings.TrimSpace(userPrompt); u != "" {
		parts = append(parts, u)
	}
	if bs := strings.TrimSpace(beforeSystemText); bs != "" {
		parts = append(parts, bs)
	}
	return strings.Join(parts, "\n\n---\n\n")
}

func buildWakeVars(nowStr, botID string, batch []contract.InboxEvent) map[string]any {
	var texts []string
	last := contract.InboxEvent{}
	for _, ev := range batch {
		if ev.Text != "" {
			texts = append(texts, ev.Text)
		}
		last = ev
	}
	raw := ""
	if len(last.RawData) > 0 {
		raw = string(last.RawData)
	}
	return map[string]any{
		"now":          nowStr,
		"bot":          map[string]any{"id": botID},
		"events_count": len(batch),
		"event": map[string]any{
			"id":       last.EventID,
			"inbox_id": last.ID,
			"endpoint": last.EndpointID,
			"name":     last.EventName,
			"text":     strings.Join(texts, "\n"),
			"raw":      raw,
		},
	}
}

func formatWakeMessage(nowStr, beforeWakeText string, batch []contract.InboxEvent) string {
	var b strings.Builder
	b.WriteString("[now: ")
	b.WriteString(nowStr)
	b.WriteString("]\n")
	if strings.TrimSpace(beforeWakeText) != "" {
		b.WriteString("\n")
		b.WriteString(strings.TrimSpace(beforeWakeText))
		b.WriteString("\n")
	}
	for _, ev := range batch {
		fmt.Fprintf(&b, "\n[event inbox_id=%d endpoint=%s name=%s id=%s]\n", ev.ID, ev.EndpointID, ev.EventName, ev.EventID)
		if len(ev.RawData) > 0 {
			b.WriteString(string(ev.RawData))
		} else {
			b.WriteString(ev.Text)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func summarizeBatchActivity(batch []contract.InboxEvent) string {
	if len(batch) == 0 {
		return ""
	}
	ev := batch[len(batch)-1]
	return fmt.Sprintf("handling %d event(s), latest=%s/%s: %s", len(batch), ev.EndpointID, ev.EventName, TruncateUTF8(ev.Text, 120))
}

func sortedIDs(m map[int64]contract.InboxEvent) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// sanitizeTimelineMessages repairs invalid assistant(tool_calls) -> tool adjacency
// caused by window truncation, mid-turn crashes, or previously interleaved messages.
func sanitizeTimelineMessages(msgs []contract.Message) []contract.Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]contract.Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == contract.RoleTool {
			// Orphan tool message with no preceding matching assistant(tool_calls).
			continue
		}
		if m.Role != contract.RoleAssistant || len(m.ToolCalls) == 0 {
			out = append(out, m)
			continue
		}

		expected := make(map[string]struct{}, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			expected[tc.ID] = struct{}{}
		}
		matched := make(map[string]contract.Message, len(m.ToolCalls))
		var interleaved []contract.Message

		j := i + 1
		for ; j < len(msgs); j++ {
			next := msgs[j]
			if next.Role == contract.RoleAssistant {
				break
			}
			if next.Role == contract.RoleTool {
				if next.ToolResult != nil {
					if _, ok := expected[next.ToolResult.ToolCallID]; ok {
						matched[next.ToolResult.ToolCallID] = next
					}
				}
				continue
			}
			interleaved = append(interleaved, next)
		}

		out = append(out, m)
		for _, tc := range m.ToolCalls {
			if tm, ok := matched[tc.ID]; ok {
				out = append(out, tm)
				continue
			}
			out = append(out, contract.Message{
				Role: contract.RoleTool,
				ToolResult: &contract.ToolResult{
					ToolCallID: tc.ID,
					Name:       tc.Name,
					Content:    "[tool call interrupted before completion]",
					IsError:    true,
				},
			})
		}
		out = append(out, interleaved...)
		i = j - 1
	}
	return out
}

func sleepRetry(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
