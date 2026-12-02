package runtime

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCodebuddyStreamParserThinkingAndReconcile(t *testing.T) {
	ch := make(chan BackendMessage, 32)
	var stdinBuf bytes.Buffer
	p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, &stdinBuf, nil)

	lines := []string{
		`{"type":"system","subtype":"init","session_id":"cb-sess-1"}`,
		// Duplicate status with same session_id must not re-emit status spam
		`{"type":"system","subtype":"status","session_id":"cb-sess-1"}`,
		// Streaming thinking deltas + text deltas
		`{"type":"stream_event","event":{"type":"message_start"}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"First "}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"thought."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop"}}`,
		// Final assistant block carrying full thinking string (must NOT duplicate already delivered prefix, only tail if any!)
		`{"type":"assistant","message":{"id":"m1","model":"glm-5.3-flash","content":[{"type":"thinking","thinking":"First thought.","signature":""}]}}`,
		// Second turn with tool_use & fallback non-partial thinking block
		`{"type":"assistant","message":{"id":"m2","model":"glm-5.3-flash","content":[{"type":"thinking","thinking":"Second block without stream_event."},{"type":"tool_use","id":"call-1","name":"DeferExecuteTool","input":{"toolName":"mcp__agentplatform-gate__read_knowledge","params":{"id":"k1"}}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":[{"type":"text","text":"Knowledge detail text"}]}]}}`,
		`{"type":"assistant","message":{"id":"m3","model":"glm-5.3-flash","content":[{"type":"text","text":"Final answer."}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"Final answer.","session_id":"cb-sess-1","modelUsage":{"glm-5.3-flash":{"inputTokens":120,"outputTokens":45}}}`,
	}

	for _, ln := range lines {
		p.ConsumeLine([]byte(ln))
	}
	p.Flush()
	close(ch)

	var msgs []BackendMessage
	for m := range ch {
		msgs = append(msgs, m)
	}

	var statusCount int
	var combinedThinking string
	var toolUseSeen, toolResultSeen bool
	for _, m := range msgs {
		switch m.Type {
		case "status":
			statusCount++
		case "thinking":
			combinedThinking += m.Content
		case "tool-use":
			toolUseSeen = m.CallID == "call-1"
		case "tool-result":
			toolResultSeen = m.CallID == "call-1" && m.Output == "Knowledge detail text"
		}
	}
	if statusCount != 1 {
		t.Fatalf("expected exactly 1 initial status event, got %d", statusCount)
	}
	if combinedThinking != "First thought.Second block without stream_event." {
		t.Fatalf("unexpected combined thinking: %q", combinedThinking)
	}
	if !toolUseSeen || !toolResultSeen {
		t.Fatalf("expected tool-use and unwrapped tool-result, got msgs=%+v", msgs)
	}

	res := p.Finalize(nil, 0, nil, nil, nil, "", 1500*time.Millisecond)
	if res.Status != "completed" || res.Output != "Final answer." || res.SessionID != "cb-sess-1" {
		t.Fatalf("unexpected finalize result: %+v", res)
	}
	if u, ok := res.Usage["glm-5.3-flash"]; !ok || u.InputTokens != 120 || u.OutputTokens != 45 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
}

func TestCodebuddyStreamParserControlRequestAndError(t *testing.T) {
	ch := make(chan BackendMessage, 8)
	var stdinBuf bytes.Buffer
	p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, &stdinBuf, nil)

	p.ConsumeLine([]byte(`{"type":"control_request","request_id":"req-99","request":{"subtype":"can_use_tool","tool_name":"Read","input":{"file_path":"a.go"}}}`))
	close(ch)

	var ctrl map[string]any
	if err := json.Unmarshal(stdinBuf.Bytes(), &ctrl); err != nil {
		t.Fatalf("expected valid control_response JSON on stdin, got %q err=%v", stdinBuf.String(), err)
	}
	resp := ctrl["response"].(map[string]any)
	if resp["request_id"] != "req-99" {
		t.Fatalf("expected request_id=req-99, got %+v", resp)
	}
}

func TestCodebuddyStreamParserErrorDetailsAndAuthHint(t *testing.T) {
	t.Run("assistant 401 fallback with empty result text preserves the provider error", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-401"}`))
		p.ConsumeLine([]byte(`{"type":"assistant","message":{"id":"m1","model":"glm-5.3-flash","content":[{"type":"text","text":"401 Unauthorized"}]}}`))
		p.ConsumeLine([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"","session_id":"cb-401"}`))
		p.Flush()
		close(ch)

		res := p.Finalize(nil, 0, nil, nil, nil, "", 500*time.Millisecond)
		if res.Status != "failed" {
			t.Fatalf("expected failed status, got %q", res.Status)
		}
		if !strings.Contains(res.Error, "401 Unauthorized") {
			t.Fatalf("expected error to include 401 Unauthorized, got %q", res.Error)
		}
		if strings.Contains(strings.ToLower(res.Error), "codebuddy") {
			t.Fatalf("unexpected CodeBuddy hint, got %q", res.Error)
		}
	})

	t.Run("errors and errors_info extracted when result text is empty", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-429"}`))
		p.ConsumeLine([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"","errors":["rate limit exceeded"],"errors_info":[{"status":429,"details":"too many requests"}],"session_id":"cb-429"}`))
		p.Flush()
		close(ch)

		res := p.Finalize(nil, 0, nil, nil, nil, "", 300*time.Millisecond)
		if res.Status != "failed" {
			t.Fatalf("expected failed status, got %q", res.Status)
		}
		for _, want := range []string{"rate limit exceeded", "HTTP 429", "too many requests"} {
			if !strings.Contains(res.Error, want) {
				t.Fatalf("expected error to contain %q, got %q", want, res.Error)
			}
		}
	})

	t.Run("user tool_result with is_error emits failed status", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-err","is_error":true,"content":[{"type":"text","text":"permission denied"}]}]}}`))
		p.Flush()
		close(ch)

		var got *BackendMessage
		for m := range ch {
			if m.Type == "tool-result" && m.CallID == "call-err" {
				mc := m
				got = &mc
			}
		}
		if got == nil {
			t.Fatalf("expected tool-result message for call-err")
		}
		if got.Status != "failed" || got.Output != "permission denied" {
			t.Fatalf("expected failed tool-result with output, got %+v", *got)
		}
	})
}

func TestCodebuddyStreamParserEmitsRuntimeInit(t *testing.T) {
	t.Run("bare init emits no runtime-init", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-bare"}`))
		close(ch)
		for m := range ch {
			if m.Type == "runtime-init" {
				t.Fatalf("unexpected runtime-init for bare init payload: %+v", m)
			}
		}
	})

	t.Run("enriched init extracts mcp skills tools and slash commands", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-rich","model":"glm-5.3","permissionMode":"bypassPermissions","tools":["Read","Edit"],"mcp_servers":[{"name":"agentplatform-gate","status":"connected"}],"skills":[{"name":"custom-skill","description":"helper"}],"slash_commands":["/compact"],"plugins":["p1"]}`))
		close(ch)

		var got *BackendMessage
		for m := range ch {
			if m.Type == "runtime-init" {
				mc := m
				got = &mc
			}
		}
		if got == nil {
			t.Fatalf("expected runtime-init BackendMessage, got nil")
		}
		raw, _ := json.Marshal(got.Input)
		s := string(raw)
		for _, want := range []string{"bypassPermissions", "agentplatform-gate", "connected", "custom-skill", "/compact", "Read", "p1"} {
			if !strings.Contains(s, want) {
				t.Fatalf("expected runtime-init to include %q, got %s", want, s)
			}
		}
	})
}
