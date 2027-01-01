package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

type stubMCPToolset struct {
	specs    []mcpcontract.ToolSpec
	lastCall mcpcontract.ToolCall
	result   mcpcontract.ToolResult
	err      error
}

func (s *stubMCPToolset) ListTools() []mcpcontract.ToolSpec {
	return s.specs
}

func (s *stubMCPToolset) Call(_ context.Context, call mcpcontract.ToolCall) (mcpcontract.ToolResult, error) {
	s.lastCall = call
	return s.result, s.err
}

func TestAdaptMCPToolset(t *testing.T) {
	if got := engine.AdaptMCPToolset(nil); got != nil {
		t.Fatalf("expected nil for nil input, got %v", got)
	}

	schema := json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)
	args := json.RawMessage(`{"text":"hello"}`)
	stub := &stubMCPToolset{
		specs: []mcpcontract.ToolSpec{{
			Name:        "im__send",
			Description: "send message",
			InputSchema: schema,
		}},
		result: mcpcontract.ToolResult{
			ToolCallID: "call-1",
			Name:       "im__send",
			Content:    "sent",
			IsError:    true,
		},
	}

	adapted := engine.AdaptMCPToolset(stub)
	tools := adapted.ListTools()
	if len(tools) != 1 || tools[0].Name != "im__send" || tools[0].Description != "send message" || string(tools[0].InputSchema) != string(schema) || tools[0].Timeout != nil {
		t.Fatalf("unexpected converted specs: %+v", tools)
	}

	res, err := adapted.Call(context.Background(), llmcontract.ToolCall{
		ID:        "call-1",
		Name:      "im__send",
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stub.lastCall.ID != "call-1" || stub.lastCall.Name != "im__send" || string(stub.lastCall.Arguments) != string(args) {
		t.Fatalf("unexpected forwarded call: %+v", stub.lastCall)
	}
	if res.ToolCallID != "call-1" || res.Name != "im__send" || res.Content != "sent" || !res.IsError {
		t.Fatalf("unexpected converted result: %+v", res)
	}

	wantErr := errors.New("boom")
	stub.err = wantErr
	if _, err := adapted.Call(context.Background(), llmcontract.ToolCall{ID: "call-2"}); !errors.Is(err, wantErr) {
		t.Fatalf("expected error %v, got %v", wantErr, err)
	}
}
