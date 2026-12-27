package mcp

import (
	"context"
	"sync"
	"testing"
	"time"

	sdkmcp "github.com/genai-io/sdk-go/pkg/agent/mcp"

	"github.com/genai-io/san/internal/core"
)

// fakeSession stands in for a running MCP server: alive until Close.
//
// The registry's tests are about leases, epochs and replacement, and none of
// them is about the protocol. Standing a real server up per case would test
// the SDK's transport over and over — it has its own tests for that, against a
// real child process — while making these ones slow and flaky.
type fakeSession struct {
	// closeDelay is how long a teardown takes, for the tests about not
	// blocking on one.
	closeDelay        time.Duration
	resources         []sdkmcp.Resource
	resourceTemplates []sdkmcp.ResourceTemplate
	resourceBodies    map[string][]sdkmcp.ResourceContent
	prompts           []sdkmcp.Prompt
	promptResults     map[string]*sdkmcp.PromptResult
	skills            []sdkmcp.Skill
	skillBodies       map[string]string
	skillReadErr      map[string]error

	mu       sync.Mutex
	closed   bool
	closedCh chan struct{}
}

func newFakeSession() *fakeSession { return &fakeSession{closedCh: make(chan struct{})} }

func newSlowSession(d time.Duration) *fakeSession {
	s := newFakeSession()
	s.closeDelay = d
	return s
}

func (s *fakeSession) Tools(context.Context) ([]core.Tool, error) { return nil, nil }

func (s *fakeSession) Resources(context.Context) ([]sdkmcp.Resource, error) { return s.resources, nil }

func (s *fakeSession) ResourceTemplates(context.Context) ([]sdkmcp.ResourceTemplate, error) {
	return s.resourceTemplates, nil
}

func (s *fakeSession) ReadResource(_ context.Context, uri string) ([]sdkmcp.ResourceContent, error) {
	if s.resourceBodies != nil {
		if body, ok := s.resourceBodies[uri]; ok {
			return body, nil
		}
	}
	return nil, nil
}

func (s *fakeSession) Prompts(context.Context) ([]sdkmcp.Prompt, error) { return s.prompts, nil }

func (s *fakeSession) GetPrompt(_ context.Context, name string, _ map[string]string) (*sdkmcp.PromptResult, error) {
	if s.promptResults != nil {
		if res, ok := s.promptResults[name]; ok {
			return res, nil
		}
	}
	return &sdkmcp.PromptResult{}, nil
}

func (s *fakeSession) SupportsSkills() bool { return len(s.skills) > 0 }

func (s *fakeSession) Skills(context.Context) ([]sdkmcp.Skill, error) { return s.skills, nil }

func (s *fakeSession) GetSkill(_ context.Context, uri string) (*sdkmcp.Skill, error) {
	for i := range s.skills {
		if s.skills[i].URI == uri {
			cp := s.skills[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *fakeSession) ReadVerifiedResource(_ context.Context, res sdkmcp.SkillResource) (*sdkmcp.ResourceContent, error) {
	if s.skillReadErr != nil {
		if err, ok := s.skillReadErr[res.URI]; ok && err != nil {
			return nil, err
		}
	}
	if s.resourceBodies != nil {
		if items, ok := s.resourceBodies[res.URI]; ok && len(items) > 0 {
			cp := items[0]
			return &cp, nil
		}
	}
	if s.skillBodies != nil {
		if body, ok := s.skillBodies[res.URI]; ok {
			return &sdkmcp.ResourceContent{URI: res.URI, Text: body}, nil
		}
	}
	return &sdkmcp.ResourceContent{URI: res.URI}, nil
}

func (s *fakeSession) ReadSkillInstructions(_ context.Context, sk sdkmcp.Skill) (string, error) {
	if s.skillReadErr != nil {
		if err, ok := s.skillReadErr[sk.URI]; ok && err != nil {
			return "", err
		}
	}
	if s.skillBodies != nil {
		return s.skillBodies[sk.URI], nil
	}
	return "", nil
}

func (s *fakeSession) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}

func (s *fakeSession) Close() error {
	time.Sleep(s.closeDelay)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		if s.closedCh != nil {
			close(s.closedCh)
		}
	}
	return nil
}

// done closes when this session is torn down, for the tests about a teardown
// that outlives the call that started it.
func (s *fakeSession) done() <-chan struct{} { return s.closedCh }

func (s *fakeSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// dialing is the seam: a client that reaches this session instead of a server.
func dialing(s *fakeSession) func(context.Context, func()) (conn, error) {
	return func(context.Context, func()) (conn, error) { return s, nil }
}

// connectedClient is a client that has been through Connect, so the state it
// holds is the state connecting actually produces.
func connectedClient(t *testing.T, cfg ServerConfig, s *fakeSession) *Client {
	t.Helper()
	c := NewClient(cfg)
	c.dial = dialing(s)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("Connect(%s): %v", cfg.Name, err)
	}
	return c
}
