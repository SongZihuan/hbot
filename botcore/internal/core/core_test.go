package core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

func TestBudgetTracker(t *testing.T) {
	bt := NewBudgetTracker(Budget{MaxSteps: 2, MaxTokens: 100, Timeout: time.Second})
	if err := bt.CheckStep(context.Background()); err != nil {
		t.Fatalf("step 1 unexpected err: %v", err)
	}
	if err := bt.AddTokens(60); err != nil {
		t.Fatalf("tokens 60 unexpected err: %v", err)
	}
	if err := bt.CheckStep(context.Background()); err != nil {
		t.Fatalf("step 2 unexpected err: %v", err)
	}
	if err := bt.CheckStep(context.Background()); !errors.Is(err, contract.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on step 3, got %v", err)
	}
	if err := bt.AddTokens(50); !errors.Is(err, contract.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on tokens 110, got %v", err)
	}
}

func TestCapabilityRegistry(t *testing.T) {
	reg := NewCapabilityRegistry()
	reg.ReplaceEndpointTools("tg", []contract.ToolSpec{
		{Name: "send_message", Description: "send", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "ping", Description: "ping"},
	})

	specs := reg.ToolSpecs()
	if len(specs) != 2 || specs[0].Name != "tg__ping" || specs[1].Name != "tg__send_message" {
		t.Fatalf("unexpected specs: %+v", specs)
	}

	b, err := reg.Resolve("tg__send_message")
	if err != nil || b.EndpointID != "tg" || b.OriginalName != "send_message" {
		t.Fatalf("unexpected binding: %+v, err=%v", b, err)
	}

	// Replacing tools removes stale ones.
	reg.ReplaceEndpointTools("tg", []contract.ToolSpec{
		{Name: "reply", Description: "reply"},
	})
	if _, err := reg.Resolve("tg__send_message"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for removed tool, got %v", err)
	}
	if _, err := reg.Resolve("tg__reply"); err != nil {
		t.Fatalf("expected tg__reply to exist, got %v", err)
	}
}
