// Headless agent entry point: san agent run. Runs a single subagent without the
// TUI, sharing provider resolution (resolveProvider) with print mode and the
// full subagent pipeline (permission gating, mode) with TUI-spawned agents.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
)

// AgentRunOptions configures a one-shot headless agent run.
type AgentRunOptions struct {
	Name     string // optional agent name
	Prompt   string // task prompt (required)
	Model    string // model override; empty uses the connected provider's model
	MaxSteps int    // maximum LLM inference steps
}

// newExecutor installs native persistence and the current headless
// policy before any worker can be admitted. A nil parent is a top-level run.
func newExecutor(provider llm.Provider, cwd, model string, settings *setting.Data, store *session.Store, registry *subagent.Registry, tasks *task.RunSet, router *llm.Router) (*subagent.Executor, error) {
	executor := subagent.NewExecutor(provider, cwd, model, nil)
	if router != nil {
		executor.SetModelRouter(router)
	}
	executor.SetCompactionPolicy(setting.New(settings).Compaction)
	executor.SetMessaging(false)
	if err := executor.SetSessions(store, nil); err != nil {
		return nil, err
	}
	permissions := &setting.SessionPermissions{ShouldAvoidPrompts: true}
	permissions.AddWorkingDirectory(cwd)
	executor.ConfigureOwner(tasks, registry, func(_ *session.Session, _ bool, source tool.AgentInteractionSource) tool.Resolver {
		cwd := source.WorkingDirectory
		policy := runtime.PermissionPolicy{Settings: setting.ScopedPermissions{Data: settings, CWD: cwd}, Session: permissions}
		return permissionResolver{policy: policy}
	}, nil)
	disabled := setting.WithDefaultDisabledTools(settings.DisabledTools)
	if !disabled[tool.ToolGenerateImage] {
		var llmStore *llm.Store
		if router != nil {
			llmStore = router.Store()
		}
		if !llm.HasImageGenerator(llmStore, settings) {
			disabled[tool.ToolGenerateImage] = true
		}
	}
	executor.SetDisabledTools(disabled)
	executor.SetDisableImages(!setting.New(settings).AllowImageInput())
	executor.SetChildHooks(func(owner *session.Session, provider llm.Provider, model string) (hook.Handler, func(llm.Provider, string), func()) {
		projection := owner.Snapshot()
		engine := hook.NewEngine(settings, owner.ID(), projection.Identity().InitialCWD, owner.Path())
		return apphook.BindChild(engine, provider, owner, model, router)
	})
	executor.SetPostTool(func(handler hook.Handler, result core.ToolResult, effect any) error {
		engine, _ := handler.(*hook.Engine)
		runtime.PostTool(result, effect, engine, runtime.WorkspaceCallbacks{})
		return nil
	})
	return executor, nil
}

type permissionResolver struct{ policy runtime.PermissionPolicy }

func (r permissionResolver) Resolve(ctx context.Context, name string, input map[string]any, force bool, reason string) perm.Resolution {
	if err := ctx.Err(); err != nil {
		return perm.Resolution{Decision: "cancelled", By: perm.ByPolicy, Reason: err.Error()}
	}
	decision := r.policy.Decide(name, input)
	if decision.Decision == perm.Permit && !force {
		return perm.Resolution{Decision: "allow", By: decision.By, Scope: decision.Scope, Reason: decision.Reason}
	}
	if decision.Decision == perm.Reject {
		return perm.Resolution{Decision: "deny", By: decision.By, Scope: decision.Scope, Reason: decision.Reason}
	}
	return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: "headless agent cannot ask for approval: " + reason}
}

// Validate checks the required headless options before startup.
func (opts AgentRunOptions) Validate() error {
	if opts.Prompt == "" {
		return errors.New("--prompt is required")
	}
	return nil
}

// RunAgent executes a single agent in headless mode (no TUI).
func RunAgent(opts AgentRunOptions) (runErr error) {
	if err := opts.Validate(); err != nil {
		return err
	}

	// Graceful shutdown: SIGINT/SIGTERM cancels the run's context.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			fmt.Println("\nShutting down agent...")
			cancel()
		case <-ctx.Done():
		}
	}()

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	store, err := session.OpenStore(ctx, cwd)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, store.Close()) }()
	warnUntrustedWorkspace(cwd)
	workerSettings, err := setting.LoadForCwd(cwd)
	if err != nil {
		return fmt.Errorf("failed to load agent settings: %w", err)
	}

	// Initialize agent registry from user/project definitions.
	if err := subagent.Initialize(subagent.Options{CWD: cwd}); err != nil {
		return fmt.Errorf("failed to initialize agent registry: %w", err)
	}
	if opts.Name != "" {
		if _, ok := subagent.Default().Get(opts.Name); !ok {
			return fmt.Errorf("unknown agent: %s", opts.Name)
		}
	}

	llmStore, _ := llm.NewStoreForCwd(cwd)
	if llmStore == nil {
		llmStore = llm.Default().Store()
	}
	provider, modelID, resolveErr := llm.ResolveProviderModel(ctx)
	if resolveErr != nil && llmStore != nil {
		if r, ok := llm.ResolveProvider(ctx, llmStore); ok {
			provider = r.Provider
		}
	}
	router := llm.NewRouter(llmStore, func() *setting.Data { return workerSettings })
	explicitModel := strings.TrimSpace(opts.Model)
	reqModel := ""
	reqEffort := ""
	if explicitModel != "" {
		overrideModel := explicitModel
		if parsed, err := llm.ParseModelRef(explicitModel); err == nil && !parsed.Inherit && parsed.Provider == "" && parsed.ModelID != "" && !setting.IsAutoModel(parsed.ModelID) {
			overrideModel = subagent.ResolveModelAlias(parsed.ModelID)
		}
		resolved, rerr := router.Route(ctx, llm.RouteRequest{
			Slot:     setting.SlotSubagent,
			Override: setting.ModelConfig{Model: overrideModel, Strict: true},
			Fallback: llm.ResolvedModel{Provider: provider, ModelID: modelID},
			AllowEnv: true,
			Hints:    llm.RouteHints{Prompt: opts.Prompt},
		})
		if rerr != nil {
			return rerr
		}
		if resolved.Provider != nil && resolved.ModelID != "" {
			provider, modelID = resolved.Provider, resolved.ModelID
			reqModel = llm.FormatModelRef(resolved.ProviderID, resolved.AuthMethod, resolved.ModelID)
			reqEffort = resolved.ThinkingEffort
			resolveErr = nil
		}
	} else if provider == nil || modelID == "" {
		if resolved, rerr := router.Route(ctx, llm.RouteRequest{
			Slot:     setting.SlotSubagent,
			Fallback: llm.ResolvedModel{Provider: provider, ModelID: modelID},
			Hints:    llm.RouteHints{Prompt: opts.Prompt},
		}); rerr != nil {
			if workerSettings.ResolveModelConfig(setting.SlotSubagent).Strict {
				return rerr
			}
		} else if resolved.Provider != nil && resolved.ModelID != "" {
			provider, modelID = resolved.Provider, resolved.ModelID
			resolveErr = nil
		}
		if (provider == nil || modelID == "") && !workerSettings.ResolveModelConfig(setting.SlotMain).IsZero() {
			if resolved, rerr := router.Route(ctx, llm.RouteRequest{
				Slot:     setting.SlotMain,
				Fallback: llm.ResolvedModel{Provider: provider, ModelID: modelID},
				Hints:    llm.RouteHints{Prompt: opts.Prompt},
			}); rerr != nil {
				if workerSettings.ResolveModelConfig(setting.SlotMain).Strict {
					return rerr
				}
			} else if resolved.Provider != nil && resolved.ModelID != "" {
				provider, modelID = resolved.Provider, resolved.ModelID
				resolveErr = nil
			}
		}
	}
	if provider == nil || modelID == "" {
		if resolveErr != nil {
			return resolveErr
		}
		return fmt.Errorf("no LLM provider or model configured")
	}

	// Run through the full subagent pipeline so headless invocations get the
	// same permission gate (deny_tools / confirmation floor / allow_tools / mode)
	// as TUI-spawned subagents.
	pool := task.NewRunSet()
	defer func() { runErr = errors.Join(runErr, pool.StopServices("")); pool.Cancel(); pool.Join() }()
	executor, err := newExecutor(provider, cwd, modelID, workerSettings, store, subagent.Default(), pool, router)
	if err != nil {
		return err
	}
	executor.SetDefaultModel(workerSettings.ResolveModelConfig(setting.SlotSubagent).Model)

	if opts.Name != "" {
		fmt.Printf("Agent: %s\n", opts.Name)
	}
	fmt.Printf("Prompt: %s\n", opts.Prompt)
	fmt.Println("---")

	req := tool.AgentExecRequest{
		Agent:    opts.Name,
		Prompt:   opts.Prompt,
		Model:    reqModel,
		Effort:   reqEffort,
		MaxSteps: opts.MaxSteps,
		OnActivity: func(msg string) {
			fmt.Fprintln(os.Stderr, "·", msg)
		},
	}
	result, err := executor.Run(ctx, req)
	if result != nil {
		if result.Content != "" {
			fmt.Println(result.Content)
		}
		fmt.Printf("\n---\nDone: %d steps, %d tool uses (success=%t)\n", result.StepCount, result.ToolUses, result.Success)
		if result.TranscriptPath != "" {
			fmt.Printf("Transcript: %s\n", result.TranscriptPath)
		}
		if result.Error != "" {
			fmt.Printf("Error: %s\n", result.Error)
		}
	}
	if err != nil {
		return fmt.Errorf("agent failed: %w", err)
	}
	return nil
}
