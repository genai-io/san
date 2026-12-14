package tui2

import (
	"context"
	"encoding/json"
	"time"

	"github.com/genai-io/san/internal/app/ask"
	"github.com/genai-io/san/internal/app/tui2/overlay"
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

func (h *Host) presentApproval(req *runtime.PermGateRequest) {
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

	modal := overlay.NewApproval(view, func(choice overlay.ApprovalChoice) {
		h.dismissOverlay()
		if tc, ok := h.activeTools[req.ToolCallID]; ok {
			tc.SetAwaitingApproval(false)
		}

		resp := runtime.PermGateResponse{
			By:    "user",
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
				for _, rule := range view.AllowRules {
					h.sessionPerms.AllowPattern(rule)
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

	h.showOverlay(modal, tui.OverlayOptions{
		Anchor:      tui.AnchorBottomCenter,
		Width:       tui.Percent(86),
		MinWidth:    48,
		MaxWidth:    88,
		MaxHeight:   tui.Percent(70),
		Margin:      tui.Margin{Top: 1, Right: 1, Bottom: 4, Left: 1},
		BackdropDim: true,
	})
}

func (h *Host) askUserQuestion(ctx context.Context, req *tool.QuestionRequest) (*tool.QuestionResponse, error) {
	if req == nil {
		return nil, nil
	}
	replyCh := make(chan *tool.QuestionResponse, 1)
	h.engine.Update(func() {
		modal := overlay.NewQuestion(req, func(resp *tool.QuestionResponse) {
			h.dismissOverlay()
			select {
			case replyCh <- resp:
			default:
			}
			h.engine.RequestRender()
		})
		h.showOverlay(modal, tui.OverlayOptions{
			Anchor:      tui.AnchorBottomCenter,
			Width:       tui.Percent(86),
			MinWidth:    48,
			MaxWidth:    88,
			MaxHeight:   tui.Percent(70),
			Margin:      tui.Margin{Top: 1, Right: 1, Bottom: 4, Left: 1},
			BackdropDim: true,
		})
	})

	select {
	case resp := <-replyCh:
		return resp, nil
	case <-ctx.Done():
		h.engine.Update(func() { h.dismissOverlay() })
		return &tool.QuestionResponse{RequestID: req.ID, Cancelled: true}, ctx.Err()
	}
}
