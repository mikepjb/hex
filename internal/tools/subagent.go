package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
)

type SubagentRequest struct {
	Label   string             `json:"label"`
	Task    string             `json:"task"`
	Access  string             `json:"access"`
	Model   string             `json:"model,omitempty"`
	OnChild func(engine.Entry) `json:"-"`
	// OnUsage reports the subagent engine's live context usage against the
	// delegate call. Like OnChild it is set by the registry, never by the model.
	OnUsage func(tokens uint64) `json:"-"`
	// Limits are the orchestrator's budgets, copied in by the registry so a
	// delegated agent runs under the same limit set as every other agent. The
	// field is json:"-" so a model cannot raise its own budget by passing
	// tool_rounds_max in the delegate_subagent arguments.
	Limits engine.Limits `json:"-"`
}

type SubagentResult struct {
	Report  string
	Mutated bool
	Usage   provider.Usage
}

type SubagentRunner func(ctx context.Context, req SubagentRequest) (SubagentResult, error)

const delegate_subagent_description = `Run an isolated subagent with read or write
access and receive its concise report.

The subagent sees only the task text, not this conversation, so the brief must
stand alone. Independent calls in one assistant message run before the next
model round and can be fanned out together.

- Prefer read subagents for investigation: map how another repo implements
  something, find call sites, summarise a module, review a diff.
- Use write subagents for self-contained changes in a disjoint file scope.
- Do not delegate the step you are blocked on; do that locally.
- Say what to inspect, what to do, what to return, and the report format; ask
  write subagents to list the files they changed.
- Subagents cannot delegate further, and their report is all you get back.`

func delegateSubagentSpec() provider.ToolSpec {
	return provider.ToolSpec{
		Name:        "delegate_subagent",
		Description: delegate_subagent_description,
		Parameters: json.RawMessage(
			`{"type":"object","properties":{` +
				`"label":{"type":"string","description":"Short scope label"},` +
				`"task":{"type":"string","description":"Self-contained brief: what to ` +
				`inspect or change, what to return, and the report format"},` +
				`"access":{"type":"string","enum":["read","write"],` +
				`"description":"read (default) inspects only; write can edit and run bash"},` +
				`"model":{"type":"string","description":"Optional provider/model override"}},` +
				`"required":["label","task"]}`,
		),
	}
}

func (reg *Registry) execDelegateSubagent(
	ctx context.Context,
	call provider.ToolCall,
) engine.ToolExecution {
	raw_args := call.Arguments
	reg.mu.RLock()
	runner := reg.subagent_run
	limits := reg.agent_limits
	reg.mu.RUnlock()
	if runner == nil {
		return toolError("delegate_subagent", errors.New("subagent runner is not configured"))
	}
	var req SubagentRequest
	if err := json.Unmarshal([]byte(raw_args), &req); err != nil {
		return toolError("delegate_subagent", err)
	}
	// Limits come from the configured agent limits, never from the arguments:
	// unmarshalling above cannot set them because the field is json:"-".
	req.Limits = limits
	req.Label = strings.TrimSpace(req.Label)
	req.Task = strings.TrimSpace(req.Task)
	req.Access = strings.TrimSpace(req.Access)
	if req.Access == "" {
		req.Access = "read"
	}
	if req.Label == "" || req.Task == "" {
		return toolError("delegate_subagent", errors.New("label and task are required"))
	}
	if req.Access != "read" && req.Access != "write" {
		return toolError("delegate_subagent", fmt.Errorf("invalid access %q", req.Access))
	}

	reg.emitSubagentStart(call.ID, req.Label, req.Access, req.Task)
	req.OnChild = func(entry engine.Entry) {
		reg.emitSubagentChild(call.ID, entry)
	}
	req.OnUsage = func(tokens uint64) {
		reg.emitSubagentUsage(call.ID, tokens)
	}

	res, err := runner(ctx, req)
	if err != nil {
		return toolError("subagent "+req.Label, err)
	}
	usage_copy := res.Usage
	return engine.ToolExecution{
		Output:     res.Report,
		Summary:    fmt.Sprintf("subagent %s (%s)", req.Label, req.Access),
		Mutated:    res.Mutated,
		UsageDelta: &usage_copy,
	}
}

// SubagentExecutor exposes a restricted subset of tools plus `report` and
// never exposes `delegate_subagent`, enforcing non-recursive delegation.
type SubagentExecutor struct {
	base     *Registry
	allow    map[string]bool
	on_child func(engine.Entry)
	mu       sync.Mutex
	report   string
	mutated  bool
	next_id  uint64
}

func NewSubagentExecutor(base *Registry, access string) *SubagentExecutor {
	allow := map[string]bool{
		"read":   true,
		"glob":   true,
		"grep":   true,
		"report": true,
	}
	if access == "write" {
		allow["write"] = true
		allow["edit"] = true
		allow["bash"] = true
		// verify counts the whole working tree, so a write subagent sees the
		// same reviewable-block odometer as the orchestrator.
		allow["verify"] = true
	}
	return &SubagentExecutor{base: base, allow: allow}
}

func (sub *SubagentExecutor) SetChildObserver(on_child func(engine.Entry)) {
	sub.mu.Lock()
	sub.on_child = on_child
	sub.mu.Unlock()
}

func (sub *SubagentExecutor) emitChild(entry engine.Entry) {
	sub.mu.Lock()
	callback := sub.on_child
	sub.mu.Unlock()
	if callback != nil {
		callback(entry)
	}
}

func (sub *SubagentExecutor) Specs() []provider.ToolSpec {
	var specs []provider.ToolSpec
	for _, spec := range sub.base.Specs() {
		if sub.allow[spec.Name] {
			specs = append(specs, spec)
		}
	}
	specs = append(specs, provider.ToolSpec{
		Name:        "report",
		Description: "Return the final concise result of this subagent task.",
		Parameters: json.RawMessage(
			`{"type":"object","properties":{"summary":{"type":"string"}},"required":["summary"]}`,
		),
	})
	return specs
}

func (sub *SubagentExecutor) Execute(
	ctx context.Context,
	call provider.ToolCall,
) engine.ToolExecution {
	if !sub.allow[call.Name] {
		err := fmt.Errorf("tool %q is not permitted for this subagent", call.Name)
		return toolError(call.Name, err)
	}
	if call.Name == "report" {
		var args struct {
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
			return toolError("report", err)
		}
		sub.mu.Lock()
		sub.report = strings.TrimSpace(args.Summary)
		sub.mu.Unlock()
		return engine.ToolExecution{Output: "report recorded", Summary: "report"}
	}
	child_id := sub.childCallID(call.ID)
	sub.emitChild(engine.Entry{
		Kind:       engine.EntryTool,
		ToolCallID: child_id,
		ToolName:   call.Name,
		Summary:    sub.base.CallSummary(call),
		Running:    true,
		Timestamp:  time.Now().UTC(),
	})
	res := sub.base.Execute(ctx, call)
	summary := res.Summary
	if summary == "" {
		summary = call.Name
	}
	sub.emitChild(engine.Entry{
		Kind:       engine.EntryTool,
		ToolCallID: child_id,
		ToolName:   call.Name,
		Summary:    summary,
		Diff:       res.Diff,
		Content:    res.Output,
		IsError:    res.IsError,
		Timestamp:  time.Now().UTC(),
	})
	if res.Mutated {
		sub.mu.Lock()
		sub.mutated = true
		sub.mu.Unlock()
	}
	return res
}

func (sub *SubagentExecutor) childCallID(call_id string) string {
	if call_id != "" {
		return call_id
	}
	sub.mu.Lock()
	defer sub.mu.Unlock()
	sub.next_id++
	return fmt.Sprintf("child_%d", sub.next_id)
}

func (sub *SubagentExecutor) Report() (string, bool) {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	return sub.report, sub.mutated
}

func RunSubagent(
	ctx context.Context,
	base_tools *Registry,
	client provider.Client,
	provider_name string,
	model_name string,
	system_prompt string,
	work_dir string,
	req SubagentRequest,
) (SubagentResult, error) {
	sub_tools := NewSubagentExecutor(base_tools, req.Access)
	sub_tools.SetChildObserver(req.OnChild)
	sub_engine := engine.New(engine.Options{
		ProviderName:     provider_name,
		ModelName:        model_name,
		SystemPrompt:     system_prompt,
		WorkDir:          work_dir,
		Client:           client,
		Tools:            sub_tools,
		ToolRoundsMax:    req.Limits.ToolRoundsMax,
		ContextTokensMax: req.Limits.ContextTokensMax,
		OnContextTokens:  req.OnUsage,
	})
	if err := sub_engine.SendPrompt(ctx, req.Task); err != nil {
		return SubagentResult{}, err
	}
	snap := sub_engine.Snapshot()
	report_text, mutated := sub_tools.Report()
	if report_text == "" {
		for idx := len(snap.Session.Entries) - 1; idx >= 0; idx-- {
			entry := snap.Session.Entries[idx]
			if entry.Kind == engine.EntryAssistant && strings.TrimSpace(entry.Content) != "" {
				report_text = entry.Content
				break
			}
		}
	}
	return SubagentResult{
		Report:  report_text,
		Mutated: mutated,
		Usage: provider.Usage{
			InputTokens:  snap.Session.Usage.TotalInputTokens,
			OutputTokens: snap.Session.Usage.TotalOutputTokens,
			TotalTokens:  snap.Session.Usage.ContextTokens,
			CostUSD:      snap.Session.Usage.CostUSD,
		},
	}, nil
}
