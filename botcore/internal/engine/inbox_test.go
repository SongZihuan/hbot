package engine

import (
	"context"
	"encoding/json"
	"testing"
)

func TestInboxLifecycleAndTools(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	svc := newInboxService(st, 2)

	id, newly, err := svc.receive(ctx, Observation{EndpointID: "im", EventID: "e1", Text: "hi"})
	if err != nil || !newly || id != 1 {
		t.Fatalf("receive 1: id=%d newly=%v err=%v", id, newly, err)
	}
	if _, newlyDup, _ := svc.receive(ctx, Observation{EndpointID: "im", EventID: "e1", Text: "dup"}); newlyDup {
		t.Fatal("expected duplicate event ignored")
	}
	if len(svc.unreadIDs()) != 1 || len(svc.pendingObs()) != 1 {
		t.Fatalf("expected 1 unread and 1 pending")
	}

	res, err := svc.Call(ctx, ToolCall{ID: "c1", Name: ToolInboxList, Arguments: json.RawMessage(`{"status":"unread"}`)})
	if err != nil || res.IsError {
		t.Fatalf("inbox__list failed: %+v err=%v", res, err)
	}
	res, err = svc.Call(ctx, ToolCall{ID: "c2", Name: ToolInboxMarkRead, Arguments: json.RawMessage(`{"event_ids":[1]}`)})
	if err != nil || res.IsError {
		t.Fatalf("inbox__mark_read failed: %+v err=%v", res, err)
	}
	if len(svc.unreadIDs()) != 0 {
		t.Fatalf("expected 0 unread after mark_read, got %v", svc.unreadIDs())
	}

	svc.clearPending()
	if len(svc.pendingObs()) != 0 {
		t.Fatal("expected pending cleared")
	}

	// 验证重置与重新装载未读事件。
	id2, _, _ := svc.receive(ctx, Observation{EndpointID: "im", EventID: "e2", Text: "flaky"})
	_ = svc.recordFailure(ctx, "boom")
	if st.rows[id2].Attempts != 1 {
		t.Fatalf("expected attempts=1, got %d", st.rows[id2].Attempts)
	}
	svc.reset()
	n, err := svc.loadUnread(ctx)
	if err != nil || n != 1 {
		t.Fatalf("loadUnread: n=%d err=%v", n, err)
	}
}
