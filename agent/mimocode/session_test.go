package mimocode

import (
	"context"
	"strings"
	"testing"

	"github.com/chenhg5/cc-connect/core"
)

// TestHandleToolUseErrorSurfacesAsEventText verifies that when a tool call
// is rejected (status="error"), the error message is emitted as an EventText
// so the engine has something meaningful to deliver instead of "(空响应)".
func TestHandleToolUseErrorSurfacesAsEventText(t *testing.T) {
	part := map[string]any{
		"tool":   "bash",
		"callID": "call-123",
		"state": map[string]any{
			"status": "error",
			"error":  "The user rejected permission to use this tool.",
			"input":  map[string]any{"command": "ls"},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ms := &mimoSession{events: make(chan core.Event, 8), ctx: ctx}

	ms.handleToolUse(part)

	var events []core.Event
	for len(ms.events) > 0 {
		events = append(events, <-ms.events)
	}

	if len(events) < 2 {
		t.Fatalf("expected at least 2 events (EventToolUse + EventText), got %d: %v", len(events), events)
	}
	if events[0].Type != core.EventToolUse {
		t.Errorf("events[0].Type = %v, want EventToolUse", events[0].Type)
	}
	if events[1].Type != core.EventText {
		t.Errorf("events[1].Type = %v, want EventText (error text so engine has content)", events[1].Type)
	}
	if !strings.Contains(events[1].Content, "rejected permission") {
		t.Errorf("EventText.Content = %q, want it to contain the rejection reason", events[1].Content)
	}
}

// TestHandleToolUseDeniedSurfacesAsEventText verifies that status="denied"
// also surfaces the error as EventText.
func TestHandleToolUseDeniedSurfacesAsEventText(t *testing.T) {
	part := map[string]any{
		"tool":   "write",
		"callID": "call-456",
		"state": map[string]any{
			"status":  "denied",
			"message": "Permission denied by user",
			"input":   map[string]any{"filePath": "/etc/passwd"},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ms := &mimoSession{events: make(chan core.Event, 8), ctx: ctx}

	ms.handleToolUse(part)

	var events []core.Event
	for len(ms.events) > 0 {
		events = append(events, <-ms.events)
	}

	if len(events) < 2 {
		t.Fatalf("expected at least 2 events, got %d: %v", len(events), events)
	}
	if events[1].Type != core.EventText {
		t.Errorf("events[1].Type = %v, want EventText", events[1].Type)
	}
	if !strings.Contains(events[1].Content, "Permission denied") {
		t.Errorf("EventText.Content = %q, want it to contain the denial message", events[1].Content)
	}
}

// TestHandleToolUseErrorNoErrorMsgUsesFallback verifies that when status="error"
// but no error/message field is present, a fallback message is generated.
func TestHandleToolUseErrorNoErrorMsgUsesFallback(t *testing.T) {
	part := map[string]any{
		"tool":   "bash",
		"callID": "call-789",
		"state": map[string]any{
			"status": "error",
			"input":  map[string]any{"command": "rm -rf /"},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ms := &mimoSession{events: make(chan core.Event, 8), ctx: ctx}

	ms.handleToolUse(part)

	var events []core.Event
	for len(ms.events) > 0 {
		events = append(events, <-ms.events)
	}

	if len(events) < 2 {
		t.Fatalf("expected at least 2 events, got %d: %v", len(events), events)
	}
	if events[1].Type != core.EventText {
		t.Errorf("events[1].Type = %v, want EventText", events[1].Type)
	}
	if !strings.Contains(events[1].Content, "bash") || !strings.Contains(events[1].Content, "error") {
		t.Errorf("EventText.Content = %q, want fallback message containing tool name and status", events[1].Content)
	}
}

// TestHandleToolUseCompletedDoesNotEmitExtraText verifies that a successfully
// completed tool call does NOT emit an EventText (regression guard).
func TestHandleToolUseCompletedDoesNotEmitExtraText(t *testing.T) {
	part := map[string]any{
		"tool":   "bash",
		"callID": "call-001",
		"state": map[string]any{
			"status": "completed",
			"output": "file1.txt file2.txt",
			"input":  map[string]any{"command": "ls"},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ms := &mimoSession{events: make(chan core.Event, 8), ctx: ctx}

	ms.handleToolUse(part)

	var events []core.Event
	for len(ms.events) > 0 {
		events = append(events, <-ms.events)
	}

	// Should emit EventToolUse + EventToolResult, but NOT EventText
	for _, evt := range events {
		if evt.Type == core.EventText {
			t.Errorf("completed tool should not emit EventText, got: %q", evt.Content)
		}
	}
}
