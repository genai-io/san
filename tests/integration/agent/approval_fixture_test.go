package subagent_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/genai-io/san/internal/app/ask"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
)

var errTestUIUnavailable = errors.New("session UI is closed or unavailable")

// testInteractionBridge implements tool.AgentInteractionHandler and ask.Owner
// directly over a buffered channel for integration tests without coupling to
// any UI framework.
type testInteractionBridge struct {
	ctx      context.Context
	cancel   context.CancelFunc
	seq      atomic.Uint64
	requests chan *ask.Request
}

func newTestInteractionBridge(buffer int) *testInteractionBridge {
	if buffer <= 0 {
		buffer = 8
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &testInteractionBridge{
		ctx:      ctx,
		cancel:   cancel,
		requests: make(chan *ask.Request, buffer),
	}
}

func (b *testInteractionBridge) Closed() bool { return b == nil || b.ctx.Err() != nil }
func (b *testInteractionBridge) Close() {
	if b != nil {
		b.cancel()
	}
}

func (b *testInteractionBridge) begin(ctx context.Context) (*ask.Request, func(), error) {
	if b.Closed() {
		return nil, nil, errTestUIUnavailable
	}
	reqCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(b.ctx, cancel)
	return &ask.Request{ID: b.seq.Add(1), Context: reqCtx, Owner: b}, func() { stop(); cancel() }, nil
}

func (b *testInteractionBridge) send(req *ask.Request) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}
	select {
	case b.requests <- req:
		return nil
	case <-req.Context.Done():
		return req.Context.Err()
	}
}

func (b *testInteractionBridge) Approve(ctx context.Context, source tool.AgentInteractionSource, view *perm.PermissionRequest, input map[string]any) (bool, string) {
	resolved := b.ResolveApproval(ctx, source, view, input)
	return resolved.Decision == "allow", resolved.Reason
}

func (b *testInteractionBridge) ResolveApproval(ctx context.Context, source tool.AgentInteractionSource, view *perm.PermissionRequest, input map[string]any) perm.Resolution {
	cancelled := func(err error, asked *perm.Asked) perm.Resolution {
		return perm.Resolution{Decision: "cancelled", By: perm.ByUser, Reason: err.Error(), Asked: asked}
	}
	req, cancel, err := b.begin(ctx)
	if err != nil {
		return cancelled(err, nil)
	}
	defer cancel()
	req.Source = source
	req.PermissionView = view
	req.Permission = &runtime.PermGateRequest{
		Context: req.Context, RequestID: view.ID, ToolCallID: source.ToolCallID,
		ToolName: view.ToolName, Description: view.Description, Input: input,
		Response: make(chan runtime.PermGateResponse, 1),
	}
	if err := b.send(req); err != nil {
		return cancelled(err, req.Permission.AskedSnapshot())
	}
	select {
	case resp := <-req.Permission.Response:
		asked := resp.Asked
		if asked == nil {
			asked = req.Permission.AskedSnapshot()
		}
		if err := b.ctx.Err(); err != nil {
			return cancelled(err, asked)
		}
		if err := req.Context.Err(); err != nil {
			return cancelled(err, asked)
		}
		decision := "deny"
		if resp.Cancelled {
			decision = "cancelled"
		} else if resp.Allow {
			decision = "allow"
		}
		return perm.Resolution{Decision: decision, By: resp.By, Scope: resp.Scope, Reason: resp.Reason, Asked: asked}
	case <-req.Context.Done():
		return cancelled(req.Context.Err(), req.Permission.AskedSnapshot())
	}
}

func (b *testInteractionBridge) Ask(ctx context.Context, source tool.AgentInteractionSource, question *tool.QuestionRequest) (*tool.QuestionResponse, error) {
	req, cancel, err := b.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	copied := *question
	req.Source = source
	req.Question = &ask.Question{Request: &copied, Reply: make(chan *tool.QuestionResponse, 1)}
	if err := b.send(req); err != nil {
		return nil, err
	}
	select {
	case resp := <-req.Question.Reply:
		if err := b.ctx.Err(); err != nil {
			return nil, err
		}
		if err := req.Context.Err(); err != nil {
			return nil, err
		}
		if resp == nil {
			return nil, errors.New("question prompt closed without a response")
		}
		return resp, nil
	case <-req.Context.Done():
		return nil, req.Context.Err()
	}
}

func (b *testInteractionBridge) RequestSecret(ctx context.Context, prompt string) (string, bool, error) {
	req, cancel, err := b.begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer cancel()
	req.Secret = &ask.Secret{Prompt: prompt, Reply: make(chan ask.SecretResponse, 1)}
	if err := b.send(req); err != nil {
		return "", false, err
	}
	select {
	case resp := <-req.Secret.Reply:
		if err := b.ctx.Err(); err != nil {
			return "", false, err
		}
		if err := req.Context.Err(); err != nil {
			return "", false, err
		}
		return resp.Value, !resp.Cancelled, nil
	case <-req.Context.Done():
		return "", false, req.Context.Err()
	}
}

func (b *testInteractionBridge) waitRequest(t *testing.T, timeout time.Duration) *ask.Request {
	t.Helper()
	select {
	case req := <-b.requests:
		return req
	case <-time.After(timeout):
		t.Fatal("worker interaction did not reach transport")
		return nil
	}
}

type integrationApprovalResolver struct {
	bridge *testInteractionBridge
	source tool.AgentInteractionSource
}

func (r integrationApprovalResolver) Resolve(ctx context.Context, name string, input map[string]any, _ bool, _ string) perm.Resolution {
	view := &perm.PermissionRequest{ToolName: name, Description: "Execute " + name}
	if registered, ok := tool.Get(name); ok {
		if aware, ok := registered.(tool.PermissionAwareTool); ok {
			prepared, err := aware.PreparePermission(ctx, input, r.source.WorkingDirectory)
			if err != nil {
				return perm.Resolution{Decision: "deny", By: perm.ByPolicy, Reason: err.Error()}
			}
			if prepared != nil {
				view = prepared
			}
		}
	}
	view.ID, view.ToolName = tool.GenerateRequestID(), name
	view.CallerAgent, view.WorkingDirectory = r.source.Label(), r.source.WorkingDirectory
	view.PermissionMode, view.OnceOnly, view.AllowRules = r.source.PermissionMode, true, nil
	return r.bridge.ResolveApproval(ctx, r.source, view, input)
}

// The factory receives real executor-owned invocation metadata. Human decisions
// cross the native ask contract, so audit authority and displayed questions survive.
func configureIntegrationApprovals(t *testing.T, executor *subagent.Executor, decide func(context.Context, tool.AgentInteractionSource, *perm.PermissionRequest, map[string]any) ask.PermissionDecision) {
	t.Helper()
	bridge := newTestInteractionBridge(8)
	ctx, cancel := context.WithCancel(t.Context())
	var requests sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case req := <-bridge.requests:
				requests.Add(1)
				go func(req *ask.Request) {
					defer requests.Done()
					displayed := ask.NewPermission(req, bridge, req.PermissionView, func(*perm.PermissionRequest) []string { return []string{"Allow once", "Deny"} })
					if displayed == nil {
						t.Error("native approval was not displayed")
						return
					}
					decision := decide(req.Context, req.Source, req.PermissionView, req.Permission.Input)
					if req.Context.Err() != nil {
						return
					}
					if !displayed.Resolve(bridge, decision, nil, nil) {
						t.Error("native approval reply rejected")
					}
				}(req)
			}
		}
	}()
	t.Cleanup(func() { cancel(); bridge.Close(); <-done; requests.Wait() })
	executor.ConfigureOwner(nil, nil, func(_ *session.Session, _ bool, source tool.AgentInteractionSource) tool.Resolver {
		return integrationApprovalResolver{bridge: bridge, source: source}
	}, nil)
}
