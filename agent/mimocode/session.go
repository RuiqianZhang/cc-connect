package mimocode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/chenhg5/cc-connect/core"
)

// mimoSession manages multi-turn conversations with MiMo Code CLI.
// Each Send() launches a new `mimo run --format json` process
// with --resume for conversation continuity.
type mimoSession struct {
	cmd      string
	workDir  string
	model    string
	mode     string
	timeout  time.Duration
	extraEnv []string
	events   chan core.Event
	chatID   atomic.Value // stores string — MiMo session ID
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	alive    atomic.Bool
}

func newMimoSession(ctx context.Context, cmd, workDir, model, mode, resumeID string, extraEnv []string, timeout time.Duration) (*mimoSession, error) {
	sessionCtx, cancel := context.WithCancel(ctx)

	ms := &mimoSession{
		cmd:      cmd,
		workDir:  workDir,
		model:    model,
		mode:     mode,
		timeout:  timeout,
		extraEnv: extraEnv,
		events:   make(chan core.Event, 64),
		ctx:      sessionCtx,
		cancel:   cancel,
	}
	ms.alive.Store(true)

	if resumeID != "" && resumeID != core.ContinueSession {
		ms.chatID.Store(resumeID)
	}

	return ms, nil
}

func (ms *mimoSession) Send(prompt string, images []core.ImageAttachment, files []core.FileAttachment) (err error) {
	if !ms.alive.Load() {
		return fmt.Errorf("session is closed")
	}

	// Save attachments into workspace
	attachDir := filepath.Join(ms.workDir, ".cc-connect", "attachments")
	if (len(images) > 0 || len(files) > 0) && os.MkdirAll(attachDir, 0o755) != nil {
		attachDir = os.TempDir()
	}

	var fileRefs []string
	for i, f := range files {
		fname := filepath.Base(f.FileName)
		if fname == "" || fname == "." || fname == ".." {
			fname = fmt.Sprintf("file_%d_%d", time.Now().UnixMilli(), i)
		}
		fpath := filepath.Join(attachDir, fname)
		if err := os.WriteFile(fpath, f.Data, 0o644); err != nil {
			slog.Warn("mimoSession: failed to save file", "error", err)
			continue
		}
		fileRefs = append(fileRefs, fpath)
	}

	for i, img := range images {
		ext := ".png"
		switch img.MimeType {
		case "image/jpeg":
			ext = ".jpg"
		case "image/gif":
			ext = ".gif"
		case "image/webp":
			ext = ".webp"
		}
		fname := fmt.Sprintf("img_%d_%d%s", time.Now().UnixMilli(), i, ext)
		fpath := filepath.Join(attachDir, fname)
		if err := os.WriteFile(fpath, img.Data, 0o644); err != nil {
			slog.Warn("mimoSession: failed to save image", "error", err)
			continue
		}
		fileRefs = append(fileRefs, fpath)
	}

	chatID := ms.CurrentSessionID()
	isResume := chatID != ""

	args := []string{"run", "--format", "json"}

	if ms.mode == "yolo" {
		args = append(args, "--dangerously-skip-permissions")
	}

	if isResume {
		args = append(args, "--session", chatID)
	}
	if ms.model != "" {
		args = append(args, "-m", ms.model)
	}

	// Build prompt with file references
	fullPrompt := prompt
	if len(fileRefs) > 0 {
		if fullPrompt == "" {
			fullPrompt = "Please analyze the attached file(s)."
		}
		fullPrompt += "\n\n[Attached files saved at: " + strings.Join(fileRefs, ", ") + "]"
	}

	args = append(args, fullPrompt)

	// Add timeout
	var cancel context.CancelFunc
	var ctx context.Context
	if ms.timeout > 0 {
		ctx, cancel = context.WithTimeout(ms.ctx, ms.timeout)
	} else {
		ctx, cancel = context.WithCancel(ms.ctx)
	}

	started := false
	defer func() {
		if !started {
			cancel()
		}
	}()

	slog.Debug("mimoSession: launching", "resume", isResume, "args", core.RedactArgs(args))
	cmd := exec.CommandContext(ctx, ms.cmd, args...)
	cmd.WaitDelay = 1 * time.Second
	cmd.Dir = ms.workDir
	env := os.Environ()
	if len(ms.extraEnv) > 0 {
		env = core.MergeEnv(env, ms.extraEnv)
	}
	cmd.Env = env

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("mimoSession: stdout pipe: %w", err)
	}

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("mimoSession: start: %w", err)
	}

	started = true
	ms.wg.Add(1)
	go func() {
		defer cancel()
		ms.readLoop(ctx, cmd, stdout, &stderrBuf, fileRefs)
	}()

	return nil
}

func (ms *mimoSession) readLoop(ctx context.Context, cmd *exec.Cmd, stdout io.ReadCloser, stderrBuf *bytes.Buffer, tempFiles []string) {
	defer ms.wg.Done()
	defer func() {
		for _, f := range tempFiles {
			os.Remove(f)
		}
		if err := cmd.Wait(); err != nil {
			stderrMsg := strings.TrimSpace(stderrBuf.String())
			if stderrMsg != "" {
				slog.Error("mimoSession: process failed", "error", err, "stderr", stderrMsg)
				evt := core.Event{Type: core.EventError, Error: fmt.Errorf("%s", stderrMsg)}
				select {
				case ms.events <- evt:
				case <-ms.ctx.Done():
					return
				}
			}
		}
	}()

	// Unblock scanner if context is canceled
	go func() {
		<-ctx.Done()
		stdout.Close()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		slog.Debug("mimoSession: raw", "line", truncate(line, 500))

		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			slog.Debug("mimoSession: non-JSON line", "line", line)
			continue
		}

		ms.handleEvent(raw)
	}

	if err := scanner.Err(); err != nil {
		slog.Error("mimoSession: scanner error", "error", err)
		evt := core.Event{Type: core.EventError, Error: fmt.Errorf("read stdout: %w", err)}
		select {
		case ms.events <- evt:
		case <-ms.ctx.Done():
			return
		}
	}
}

// MiMo Code --format json event types (verified from actual output):
//
//	step_start  — sessionID, part (id, messageID, type="step-start")
//	text        — sessionID, part (type="text", text)
//	tool_use    — sessionID, part (type="tool", tool, callID, state)
//	step_finish — sessionID, part (type="step-finish", reason, tokens, cost)
//
// NOTE: tool_use events contain BOTH the call AND result in part.state.
// There is NO separate tool_result event type.
func (ms *mimoSession) handleEvent(raw map[string]any) {
	eventType, _ := raw["type"].(string)
	part, _ := raw["part"].(map[string]any)
	if part == nil {
		return
	}

	switch eventType {
	case "step_start":
		ms.handleStepStart(raw)
	case "text":
		ms.handleText(part)
	case "tool_use":
		ms.handleToolUse(part)
	case "step_finish":
		ms.handleStepFinish(raw, part)
	default:
		slog.Debug("mimoSession: unhandled event", "type", eventType)
	}
}

func (ms *mimoSession) handleStepStart(raw map[string]any) {
	sid, _ := raw["sessionID"].(string)
	if sid != "" {
		ms.chatID.Store(sid)
		slog.Debug("mimoSession: session started", "session_id", sid)
	}
}

func (ms *mimoSession) handleText(part map[string]any) {
	text, _ := part["text"].(string)
	if text == "" {
		return
	}

	evt := core.Event{Type: core.EventText, Content: text}
	select {
	case ms.events <- evt:
	case <-ms.ctx.Done():
	}
}

func (ms *mimoSession) handleToolUse(part map[string]any) {
	// MiMo Code tool_use event structure:
	// part.tool = tool name (e.g. "bash", "write")
	// part.callID = unique call ID
	// part.state.status = "completed" | "pending" | "error" | "denied"
	// part.state.input = tool input params (map)
	// part.state.output = tool output (string, when completed)
	// part.state.title = human-readable title
	toolName, _ := part["tool"].(string)
	callID, _ := part["callID"].(string)
	state, _ := part["state"].(map[string]any)
	if state == nil {
		return
	}

	status, _ := state["status"].(string)
	title, _ := state["title"].(string)
	inputMap, _ := state["input"].(map[string]any)
	output, _ := state["output"].(string)

	// Format tool input for display
	input := formatToolInput(toolName, inputMap)

	slog.Debug("mimoSession: tool_use", "tool", toolName, "callID", callID, "status", status)

	// Emit tool use event
	evt := core.Event{
		Type:     core.EventToolUse,
		ToolName: toolName,
		ToolInput: func() string {
			if title != "" {
				return title
			}
			return truncate(input, 500)
		}(),
	}
	select {
	case ms.events <- evt:
	case <-ms.ctx.Done():
		return
	}

	if status == "completed" && output != "" {
		// Emit tool result for completed tool calls
		evt := core.Event{
			Type:     core.EventToolResult,
			ToolName: callID,
			Content:  truncate(output, 500),
		}
		select {
		case ms.events <- evt:
		case <-ms.ctx.Done():
			return
		}

		// Also emit as EventText so the engine accumulates it into textParts.
		// Without this, if MiMo Code only runs tools (no assistant text),
		// the engine sees empty textParts at EventResult and shows "(空响应)".
		textEvt := core.Event{Type: core.EventText, Content: truncate(output, 500)}
		select {
		case ms.events <- textEvt:
		case <-ms.ctx.Done():
			return
		}
	} else if status == "error" || status == "denied" {
		// When a tool call is rejected (e.g. permission denied in default mode)
		// or fails, surface the error reason as EventText so the engine has
		// something meaningful to deliver rather than "(空响应)".
		errMsg, _ := state["error"].(string)
		if errMsg == "" {
			errMsg, _ = state["message"].(string)
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("tool %q %s", toolName, status)
		}
		slog.Info("mimoSession: tool call failed, surfacing error as text",
			"tool", toolName, "status", status, "error", errMsg)
		errEvt := core.Event{Type: core.EventText, Content: errMsg}
		select {
		case ms.events <- errEvt:
		case <-ms.ctx.Done():
			return
		}
	}
}

func (ms *mimoSession) handleStepFinish(raw map[string]any, part map[string]any) {
	sid, _ := raw["sessionID"].(string)
	reason, _ := part["reason"].(string)

	evt := core.Event{Type: core.EventResult, SessionID: sid, Done: true}
	if reason == "error" {
		evt.Error = fmt.Errorf("session ended with error")
	}
	select {
	case ms.events <- evt:
	case <-ms.ctx.Done():
	}
}

// formatToolInput extracts a human-readable summary from tool input params.
func formatToolInput(toolName string, input map[string]any) string {
	if input == nil {
		return ""
	}

	switch toolName {
	case "bash":
		if cmd, ok := input["command"].(string); ok {
			return cmd
		}
	case "write":
		if fp, ok := input["filePath"].(string); ok {
			return fp
		}
	case "read":
		if fp, ok := input["filePath"].(string); ok {
			return fp
		}
	}

	// Fallback: format as key: value pairs
	var parts []string
	for k, v := range input {
		switch val := v.(type) {
		case string:
			parts = append(parts, k+": "+val)
		default:
			j, _ := json.Marshal(val)
			parts = append(parts, k+": "+string(j))
		}
	}
	return strings.Join(parts, ", ")
}

func (ms *mimoSession) RespondPermission(_ string, _ core.PermissionResult) error {
	return nil
}

func (ms *mimoSession) Events() <-chan core.Event {
	return ms.events
}

func (ms *mimoSession) CurrentSessionID() string {
	v, _ := ms.chatID.Load().(string)
	return v
}

func (ms *mimoSession) Alive() bool {
	return ms.alive.Load()
}

func (ms *mimoSession) Close() error {
	ms.alive.Store(false)
	ms.cancel()
	done := make(chan struct{})
	go func() {
		ms.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		close(ms.events)
	case <-time.After(8 * time.Second):
		slog.Warn("mimoSession: close timed out, abandoning wg.Wait")
	}
	return nil
}

func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes]) + "..."
}
