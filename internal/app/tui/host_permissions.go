package tui

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/genai-io/san/internal/app/ask"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/tui-go"
)

func (h *Host) startPermissionPump(gate *runtime.PermissionGate) {
	if h.permCancel != nil {
		h.permCancel()
	}
	if gate == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.permCancel = cancel

	go func() {
		for {
			req, ok := gate.WaitRequest(ctx)
			if !ok {
				return
			}
			if req.Context.Err() != nil {
				continue
			}
			h.engine.Update(func() {
				h.presentApproval(req)
			})
		}
	}()
}

func (h *Host) enqueueDockedPrompt(present func()) {
	if h.promptActive() {
		h.pendingPrompts = append(h.pendingPrompts, present)
		return
	}
	present()
}

func (h *Host) presentApproval(req *runtime.PermGateRequest) {
	if req == nil || req.Context.Err() != nil {
		return
	}
	h.enqueueDockedPrompt(func() {
		if req.Context.Err() != nil {
			h.clearDockedPrompt()
			return
		}
		h.showApprovalNow(req)
	})
}

func (h *Host) showApprovalNow(req *runtime.PermGateRequest) {
	if req == nil || req.Context.Err() != nil {
		return
	}
	view, err := ask.PreparePermission(req, h.cwd, h.mode.PersistenceName(), h.settings, h.sessionPerms)
	if err != nil {
		select {
		case req.Response <- runtime.PermGateResponse{Reason: err.Error()}:
		case <-req.Context.Done():
		}
		return
	}
	if tc, ok := h.activeTools[req.ToolCallID]; ok {
		tc.SetAwaitingApproval(true)
	}

	rawInput, _ := json.Marshal(req.Input)
	asked := perm.Asked{
		Options: []string{"allow_once", "allow_session", "reject"},
		Detail:  rawInput,
		At:      time.Now().UnixMilli(),
	}
	req.MarkAsked(asked)

	var once sync.Once
	var prompt *overlay.Approval
	doneCh := make(chan struct{})
	resolveChoice := func(choice overlay.ApprovalChoice) {
		once.Do(func() {
			close(doneCh)
			h.clearDeskApproval(view.ID)
			h.dismissDockedPromptIf(prompt)
			if tc, ok := h.activeTools[req.ToolCallID]; ok {
				tc.SetAwaitingApproval(false)
			}

			resp := runtime.PermGateResponse{
				By:    perm.ByUser,
				Asked: &asked,
			}
			switch choice {
			case overlay.ApprovalAllowOnce:
				resp.Allow = true
				resp.Scope = "once"
				resp.Reason = "user approved once"
			case overlay.ApprovalAllowAlways:
				resp.Allow = true
				resp.Scope = "session"
				resp.Reason = "user approved for session"
				if h.sessionPerms != nil {
					if len(view.AllowRules) > 0 {
						for _, rule := range view.AllowRules {
							h.sessionPerms.AllowPattern(rule)
						}
					} else if req.ToolName != "" {
						h.sessionPerms.AllowTool(req.ToolName)
					}
				}
			case overlay.ApprovalAllowProject:
				resp.Allow = true
				resp.Scope = "project"
				resp.Reason = "user approved for project"
				if h.sessionPerms != nil {
					for _, rule := range view.AllowRules {
						h.sessionPerms.AllowPattern(rule)
					}
				}
				if h.settings != nil && len(view.AllowRules) > 0 {
					if path, err := h.settings.AddLocalAllowRules(h.cwd, view.AllowRules); err != nil {
						h.addAnnotation(chat.AnnotationWarning, "Approved once; could not save project allow rule: "+err.Error())
					} else {
						h.addAnnotation(chat.AnnotationSuccess, "Always allowed "+strings.Join(view.AllowRules, ", ")+" in "+chat.ShortenPathForProject(path, h.cwd))
					}
				}
			default:
				resp.Allow = false
				resp.Scope = "once"
				resp.Reason = "user rejected"
			}
			select {
			case req.Response <- resp:
			case <-req.Context.Done():
			}
			h.engine.RequestRender()
		})
	}
	prompt = overlay.NewApproval(view, resolveChoice)
	prompt.SetPendingCount(len(h.pendingPrompts) + 1)

	h.publishDeskApproval(view, resolveChoice)
	h.showDockedPrompt(prompt)
	go func() {
		select {
		case <-doneCh:
		case <-req.Context.Done():
			once.Do(func() {
				h.engine.Update(func() {
					h.clearDeskApproval(view.ID)
					if tc, ok := h.activeTools[req.ToolCallID]; ok {
						tc.SetAwaitingApproval(false)
					}
					h.dismissDockedPromptIf(prompt)
				})
			})
		}
	}()
}

func (h *Host) requestWorkerApproval(ctx context.Context, taskID string, view *perm.PermissionRequest) (bool, string) {
	if view == nil {
		return false, "invalid permission request"
	}
	if ctx.Err() != nil {
		return false, ctx.Err().Error()
	}
	type result struct {
		allow  bool
		reason string
	}
	replyCh := make(chan result, 1)
	var activePrompt tui.Component
	h.engine.Update(func() {
		if taskID != "" {
			h.awaitingTaskApprovals[taskID] = true
			h.refreshTracker()
			h.engine.RequestRender()
		}
		h.enqueueDockedPrompt(func() {
			if ctx.Err() != nil {
				if taskID != "" {
					delete(h.awaitingTaskApprovals, taskID)
					h.refreshTracker()
				}
				return
			}
			var prompt *overlay.Approval
			prompt = overlay.NewApproval(view, func(choice overlay.ApprovalChoice) {
				if taskID != "" {
					delete(h.awaitingTaskApprovals, taskID)
					h.refreshTracker()
				}
				h.dismissDockedPromptIf(prompt)
				res := result{reason: "user rejected"}
				if choice == overlay.ApprovalAllowOnce || choice == overlay.ApprovalAllowAlways || choice == overlay.ApprovalAllowProject {
					res.allow = true
					res.reason = "user approved once"
				}
				select {
				case replyCh <- res:
				default:
				}
				h.engine.RequestRender()
			})
			prompt.SetPendingCount(len(h.pendingPrompts) + 1)
			activePrompt = prompt
			h.showDockedPrompt(prompt)
		})
	})

	select {
	case res := <-replyCh:
		return res.allow, res.reason
	case <-ctx.Done():
		h.engine.Update(func() {
			if taskID != "" {
				delete(h.awaitingTaskApprovals, taskID)
				h.refreshTracker()
			}
			if activePrompt != nil {
				h.dismissDockedPromptIf(activePrompt)
			}
			h.engine.RequestRender()
		})
		return false, ctx.Err().Error()
	}
}

func (h *Host) askUserQuestion(ctx context.Context, req *tool.QuestionRequest) (*tool.QuestionResponse, error) {
	return h.askUserQuestionWithCaller(ctx, req, "")
}

func (h *Host) askUserQuestionWithCaller(ctx context.Context, req *tool.QuestionRequest, caller string) (*tool.QuestionResponse, error) {
	if req == nil {
		return nil, nil
	}
	if resp, ok := h.tryAutopilotAnswerQuestion(ctx, req); ok {
		return resp, nil
	}
	replyCh := make(chan *tool.QuestionResponse, 1)
	var activePrompt tui.Component
	h.engine.Update(func() {
		h.enqueueDockedPrompt(func() {
			if ctx.Err() != nil {
				return
			}
			var q *overlay.Question
			q = overlay.NewQuestion(req, func(resp *tool.QuestionResponse) {
				h.dismissDockedPromptIf(q)
				select {
				case replyCh <- resp:
				default:
				}
				h.engine.RequestRender()
			})
			if caller == "" && h.isDeskHost() && h.deskMode != nil && h.deskMode.autoWakeActive {
				caller = "Desk AI"
			}
			if caller != "" {
				q.SetCaller(caller)
			}
			activePrompt = q
			h.showDockedPrompt(q)
		})
	})

	select {
	case resp := <-replyCh:
		return resp, nil
	case <-ctx.Done():
		h.engine.Update(func() {
			if activePrompt != nil {
				h.dismissDockedPromptIf(activePrompt)
			}
		})
		return &tool.QuestionResponse{RequestID: req.ID, Cancelled: true}, ctx.Err()
	}
}

func (h *Host) requestSecret(ctx context.Context, promptText string) (string, bool) {
	if ctx.Err() != nil {
		return "", false
	}
	type secretRes struct {
		value string
		ok    bool
	}
	replyCh := make(chan secretRes, 1)
	var activePrompt tui.Component
	h.engine.Update(func() {
		h.enqueueDockedPrompt(func() {
			if ctx.Err() != nil {
				return
			}
			var prompt tui.Component
			prompt = overlay.NewSecretPrompt(promptText, func(val string, ok bool) {
				h.dismissDockedPromptIf(prompt)
				select {
				case replyCh <- secretRes{value: val, ok: ok}:
				default:
				}
				h.engine.RequestRender()
			})
			activePrompt = prompt
			h.showDockedPrompt(prompt)
		})
	})

	select {
	case res := <-replyCh:
		return res.value, res.ok
	case <-ctx.Done():
		h.engine.Update(func() {
			if activePrompt != nil {
				h.dismissDockedPromptIf(activePrompt)
			}
		})
		return "", false
	}
}
