package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/tool"
)

// PrintOptions configures non-interactive --print execution.
type PrintOptions struct {
	Model     string
	Persona   string
	Format    PrintFormat
	NoSession bool
}

// Print streams one response and shuts down tasks started by the turn.
func Print(userMessage string, opts PrintOptions) (err error) {
	outFormat, err := ParsePrintFormat(string(opts.Format))
	if err != nil {
		return err
	}
	defer func() {
		if stopErr := task.Default().Shutdown(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
	}()
	ctx := context.Background()

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	warnUntrustedWorkspace(cwd)
	params, settings, err := buildPrintParams(cwd, opts.Persona)
	if err != nil {
		return err
	}
	llmStore, _ := llm.NewStoreForCwd(cwd)
	if llmStore == nil {
		llmStore = llm.Default().Store()
	}
	llmProvider, modelID, resolveErr := llm.ResolveProviderModel(ctx)
	if resolveErr != nil && llmStore != nil {
		if r, ok := llm.ResolveProvider(ctx, llmStore); ok {
			llmProvider = r.Provider
		}
	}
	router := llm.NewRouter(llmStore, func() *setting.Data { return settings })
	fallback := llm.ResolvedModel{Provider: llmProvider, ModelID: modelID, ThinkingEffort: params.ThinkingEffort}
	if modelFlag := strings.TrimSpace(opts.Model); modelFlag != "" {
		resolvedMain, rerr := router.Route(ctx, llm.RouteRequest{
			Slot:     setting.SlotMain,
			Override: setting.ModelConfig{Model: modelFlag, Strict: true},
			Fallback: fallback,
			AllowEnv: true,
			Hints:    llm.RouteHints{Prompt: userMessage},
		})
		if rerr != nil {
			return rerr
		}
		if resolvedMain.Provider != nil && resolvedMain.ModelID != "" {
			llmProvider, modelID = resolvedMain.Provider, resolvedMain.ModelID
			if resolvedMain.ThinkingEffort != "" {
				params.ThinkingEffort = resolvedMain.ThinkingEffort
			}
			fallback = resolvedMain
			resolveErr = nil
		}
	} else if !settings.ResolveModelConfig(setting.SlotMain).IsZero() {
		resolvedMain, rerr := router.Route(ctx, llm.RouteRequest{
			Slot:     setting.SlotMain,
			Fallback: fallback,
			Hints:    llm.RouteHints{Prompt: userMessage},
		})
		if rerr != nil {
			return rerr
		}
		if resolvedMain.Provider != nil && resolvedMain.ModelID != "" {
			llmProvider, modelID = resolvedMain.Provider, resolvedMain.ModelID
			if resolvedMain.ThinkingEffort != "" {
				params.ThinkingEffort = resolvedMain.ThinkingEffort
			}
			fallback = resolvedMain
			resolveErr = nil
		}
	}
	if llmProvider == nil || modelID == "" {
		if resolveErr != nil {
			return resolveErr
		}
		return fmt.Errorf("no LLM provider or model configured")
	}
	if strings.TrimSpace(opts.Model) == "" && settings.ResolveModelConfig(setting.SlotMain).IsZero() && opts.Persona != "" && params.ModelID != "" {
		if strings.Contains(params.ModelID, "/") {
			if resolvedMain, rerr := router.Route(ctx, llm.RouteRequest{
				Override: setting.ModelConfig{Model: params.ModelID},
				Fallback: fallback,
			}); rerr == nil && resolvedMain.Provider != nil && resolvedMain.ModelID != "" {
				llmProvider, modelID = resolvedMain.Provider, resolvedMain.ModelID
				fallback = resolvedMain
			}
		} else if models, err := llmProvider.ListModels(ctx); err == nil {
			for _, m := range models {
				if m.ID == params.ModelID {
					modelID = params.ModelID
					fallback.ModelID = modelID
					break
				}
			}
		}
	}
	params.Provider, params.ModelID = llmProvider, modelID
	if resolvedCompact, rerr := router.Route(ctx, llm.RouteRequest{Slot: setting.SlotCompaction, Fallback: fallback}); rerr != nil {
		params.CompactClient = llm.NewFailingClient(rerr)
	} else if !resolvedCompact.SameTarget(fallback) || resolvedCompact.ThinkingEffort != fallback.ThinkingEffort {
		params.CompactClient = resolvedCompact.Client(llmStore, 0)
	}
	if resolvedRecall, rerr := router.Route(ctx, llm.RouteRequest{Slot: setting.SlotReflectRecall, Fallback: fallback, DefaultLowestEffort: true}); rerr != nil {
		failed := llm.FailingResolvedModel(rerr)
		params.RecallTarget = &failed
	} else {
		params.RecallTarget = &resolvedRecall
	}
	if outFormat == PrintFormatJSON {
		return runPrintJSON(ctx, params, core.UserMessage(userMessage, nil), opts.NoSession, os.Stdout)
	}
	_, res, err := runPrint(ctx, params, core.UserMessage(userMessage, nil), opts.NoSession, func(text string) { fmt.Print(text) })
	if err != nil {
		return err
	}
	// A turn that ended on tools alone streamed nothing; say what it settled on
	// rather than exiting silent, which is what this path used to do on every
	// tool call.
	if res != nil && strings.TrimSpace(res.Content) == "" {
		fmt.Print(res.Content)
	}
	fmt.Println()
	return nil
}

func buildPrintParams(cwd, personaName string) (runtime.BuildParams, *setting.Data, error) {
	settings, err := setting.LoadForCwd(cwd)
	if err != nil {
		return runtime.BuildParams{}, nil, err
	}
	var parts system.Persona
	if personaName != "" {
		p, ok := persona.Default().Get(personaName)
		if !ok {
			return runtime.BuildParams{}, nil, fmt.Errorf("unknown persona %q", personaName)
		}
		if p.Settings != nil {
			settings = setting.ApplyPersonaOverlay(settings, &p.Settings.Data)
		}
		parts = system.Persona{Identity: p.Identity, Behavior: p.Behavior, Rules: p.Rules}
	}
	permissions := &setting.SessionPermissions{ShouldAvoidPrompts: true}
	var memory system.MemoryStore
	if setting.New(settings).AutoMemory() {
		memory = setting.MemoryStoreFor(cwd)
	}
	policy := runtime.PermissionPolicy{Settings: settings, Session: permissions}
	disabled := setting.WithDefaultDisabledTools(settings.DisabledTools)
	// Headless print mode has no interactive user, skill registry, subagent
	// executor, cron loop, or peer registry; prune tools that can never succeed.
	for _, name := range []string{
		tool.ToolAskUserQuestion, tool.ToolSkill, tool.ToolSubagent,
		tool.ToolPeer, tool.ToolCron,
	} {
		disabled[name] = true
	}
	if !disabled[tool.ToolGenerateImage] {
		store, _ := llm.NewStoreForCwd(cwd)
		if !llm.HasImageGenerator(store, settings) {
			disabled[tool.ToolGenerateImage] = true
		}
	}
	deferredOverrides := setting.New(settings).DeferredTools()
	params := runtime.BuildParams{
		AutoMemory:       runtime.AutoMemoryConfig{Store: memory, Recall: settings.MemoryRecall(), IndexLimits: settings.MemoryPreview()},
		CompactionPolicy: setting.New(settings).Compaction,
		ModelID:          settings.Model,
		MaxTokens:        setting.DefaultMaxTokens,
		CWD:              cwd,
		DocsDir:          runtime.EnsureDocsDir(),
		Persona:          parts,
		DisabledTools:    disabled,
		DisableImages:    !setting.New(settings).AllowImageInput(),
		DeferredTools:    deferredOverrides,
		// Headless uses the same effective policy; prompts become refusals.
		PermissionRules:  policy.Decide,
		CanApproveByHook: policy.CanApproveByHook,
	}
	if len(deferredOverrides) > 0 {
		var deferredSchemas []core.ToolSchema
		for _, s := range params.Schemas() {
			if deferredOverrides[s.Name] {
				deferredSchemas = append(deferredSchemas, s)
			}
		}
		if len(deferredSchemas) > 0 {
			dirText := tool.FormatDeferredReminder(deferredSchemas, disabled[tool.ToolToolCall])
			params.DeferredDirectory = func() string { return dirText }
		}
	}
	return params, settings, nil
}
