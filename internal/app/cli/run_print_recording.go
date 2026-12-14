package cli

import (
	"context"
	"errors"

	apphook "github.com/genai-io/san/internal/app/hook"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/task"
)

func runRecordedPrint(ctx context.Context, params runtime.BuildParams, message core.Message, onText func(string)) (*core.Result, error) {
	_, result, err := runPrint(ctx, params, message, false, onText)
	return result, err
}

// runPrint owns persistence until the one-shot runtime, tasks and hooks have
// drained, returning the created session ID and turn result. When noSession is
// true, it uses an ephemeral in-memory store with zero disk writes.
func runPrint(ctx context.Context, params runtime.BuildParams, message core.Message, noSession bool, onText func(string)) (sessionID string, result *core.Result, err error) {
	var store *session.Store
	if noSession {
		store = session.OpenMemoryStore("memory", params.CWD, params.CWD)
	} else {
		store, err = session.OpenStore(ctx, params.CWD)
		if err != nil {
			return "", nil, err
		}
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	owner, err := store.Create(ctx, session.CreateOptions{InitialCWD: params.CWD, Config: &session.EventConfig{Provider: new(params.Provider.Name()), Model: new(params.ModelID), Mode: new("normal"), GenerationOptions: &session.GenerationOptions{Version: 1, MaxTokens: new(params.MaxTokens)}}})
	if err != nil {
		return "", nil, err
	}
	sessionID = owner.ID()
	params.SessionID, params.Recording = sessionID, owner
	if params.Skills == nil {
		params.Skills = skill.DefaultIfInit()
	}
	if params.Skills != nil {
		params.Skills.SetStateChangeObserver(session.NewRecorder(owner, params.Provider.Name()).RecordSkillStateChange)
		defer params.Skills.SetStateChangeObserver(nil)
	}
	params.ResultFilter = runtime.ToolOutputPolicy{Store: store, SessionID: owner.ID()}.Filter
	if params.Tasks == nil {
		params.Tasks = task.Default()
	}
	engine, _ := params.HookEngine.(*hook.Engine)
	if engine != nil {
		engine.SetSession(owner.ID(), owner.Path())
		apphook.Bind(engine, params.Provider, owner, params.ModelID)
	}
	defer func() {
		if params.Tasks != nil {
			err = errors.Join(err, params.Tasks.StopServices(""))
			params.Tasks.Cancel()
			params.Tasks.Join()
		}
		if engine != nil {
			engine.Shutdown()
		}
		projection := owner.Snapshot()
		if saved := projection.State().ExecutionCWD; saved == nil || *saved != params.CWD {
			err = errors.Join(err, owner.Append(context.Background(), session.Event{Payload: session.SessionUpdatePayload{State: &session.StatePatch{ExecutionCWD: session.SetField(params.CWD)}}}))
		}
		err = errors.Join(err, owner.Err(), owner.Close())
	}()
	result, err = runtime.RunHeadless(ctx, params, message, onText)
	return sessionID, result, err
}
