package tuilegacy

import (
	"context"

	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/flow"
	"github.com/genai-io/san/internal/hook"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/plugin"
	reflectskill "github.com/genai-io/san/internal/reflect/skill"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/san/internal/todo"
	"github.com/genai-io/san/internal/tool"
)

// appFeatures holds the feature handles used by the root model. Project reload
// and session changes replace the affected handles in place.
type appFeatures struct {
	Setting      *setting.Settings
	LLM          *llm.Conn
	Tool         *tool.Registry
	Hook         *hook.Engine
	Session      *session.Session
	SessionStore *session.Store
	sessionID    string
	Skill        *skill.Registry
	Subagent     *subagent.Registry
	Command      *command.Registry
	Task         *task.RunSet
	Flow         *flow.Scheduler
	Tracker      *todo.Store
	Cron         *cron.Scheduler
	MCP          *mcp.ServerSet
	Plugin       *plugin.Registry
	Agent        *runtime.Runtime
	Persona      *persona.Registry
	Reminder     *reminder.Queue

	// AutoSkill owns the reviewer for the current conversation session.
	AutoSkill autoSkillReviewState
}

type autoSkillReviewState struct {
	session *autoSkillSession
	wired   bool
	enabled bool
	config  setting.AutoSkillSettings
}

type autoSkillSession struct {
	reviewer *reflectskill.Reviewer
	cancel   context.CancelFunc
}

func newAppFeatures() appFeatures {
	tasks := task.Default()
	return appFeatures{
		Setting:      setting.Default(),
		LLM:          llm.Default(),
		Tool:         tool.Default(),
		Hook:         hook.DefaultEngine(),
		SessionStore: appSessionStore,
		sessionID:    appSessionID,
		Skill:        skill.Default(),
		Subagent:     subagent.Default(),
		Command:      command.Default(),
		Task:         tasks,
		Flow:         flow.NewScheduler(tasks),
		Tracker:      todo.NewStoreWithTasks(tasks),
		Cron:         cron.Default(),
		MCP:          mcp.Default(),
		Plugin:       plugin.Default(),
		Agent:        runtime.Default(),
		Persona:      persona.Default(),
		Reminder:     reminder.NewQueue(),
	}
}
