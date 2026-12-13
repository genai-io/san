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

// Print streams one response and shuts down tasks started by the turn.
func Print(userMessage, personaName string, format ...PrintFormat) (err error) {
	outFormat := PrintFormatText
	if len(format) > 0 && format[0] != "" {
		outFormat = format[0]
	}
	if outFormat != PrintFormatText && outFormat != PrintFormatJSON {
		return fmt.Errorf("unsupported --output format %q (use text or json)", outFormat)
	}
	defer func() {
		if stopErr := task.Default().Shutdown(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
	}()
	ctx := context.Background()

	llmProvider, modelID, err := llm.ResolveProviderModel(ctx)
	if err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	warnUntrustedWorkspace(cwd)
	params, err := buildPrintParams(cwd, personaName)
	if err != nil {
		return err
	}
	if personaName != "" && params.ModelID != "" {
		if models, err := llmProvider.ListModels(ctx); err == nil {
			for _, m := range models {
				if m.ID == params.ModelID {
					modelID = params.ModelID
					break
				}
			}
		}
	}
	params.Provider, params.ModelID = llmProvider, modelID
	if outFormat == PrintFormatJSON {
		return runPrintJSON(ctx, params, core.UserMessage(userMessage, nil), os.Stdout)
	}
	res, err := runRecordedPrint(ctx, params, core.UserMessage(userMessage, nil), func(text string) { fmt.Print(text) })
	if err != nil {
		return err
	}
	if res != nil && strings.TrimSpace(res.Content) == "" {
		fmt.Print(res.Content)
	}
	fmt.Println()
	return nil
}

func buildPrintParams(cwd, personaName string) (runtime.BuildParams, error) {
	settings, err := setting.LoadForCwd(cwd)
	if err != nil {
		return runtime.BuildParams{}, err
	}
	var parts system.Persona
	if personaName != "" {
		p, ok := persona.Default().Get(personaName)
		if !ok {
			return runtime.BuildParams{}, fmt.Errorf("unknown persona %q", personaName)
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
	// executor, cron loop, or group membership; prune tools that can never succeed.
	for _, name := range []string{
		tool.ToolAskUserQuestion, tool.ToolSkill, tool.ToolAgent,
		tool.ToolAgentStop, tool.ToolSendMessage, tool.ToolCron,
	} {
		disabled[name] = true
	}
	return runtime.BuildParams{
		AutoMemory:       runtime.AutoMemoryConfig{Store: memory, Recall: settings.MemoryRecall(), IndexLimits: settings.MemoryPreview()},
		CompactionPolicy: setting.New(settings).Compaction,
		ModelID:          settings.Model,
		MaxTokens:        setting.DefaultMaxTokens,
		CWD:              cwd,
		DocsDir:          runtime.EnsureDocsDir(),
		Persona:          parts,
		DisabledTools:    disabled,
		// Headless uses the same effective policy; prompts become refusals.
		PermissionRules:  policy.Decide,
		CanApproveByHook: policy.CanApproveByHook,
	}, nil
}
