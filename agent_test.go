package main

import (
	"strings"
	"testing"
)

func TestAssistantMessage(t *testing.T) {
	msg := assistantMessage("hi", "why", "reasoning_content", nil)
	if msg["role"] != "assistant" || msg["content"] != "hi" || msg["reasoning_content"] != "why" {
		t.Errorf("msg = %v", msg)
	}
	if _, ok := msg["tool_calls"]; ok {
		t.Errorf("no calls must omit tool_calls: %v", msg)
	}
	msg = assistantMessage("", "", "reasoning", []call{{id: "c1", name: "bash", arguments: `{"command":"ls"}`}})
	if _, ok := msg["reasoning"]; ok {
		t.Errorf("empty reasoning must not be stored: %v", msg)
	}
	tcs, ok := msg["tool_calls"].([]map[string]any)
	if !ok || len(tcs) != 1 || tcs[0]["id"] != "c1" {
		t.Fatalf("tool_calls = %v", msg["tool_calls"])
	}
	fn := tcs[0]["function"].(map[string]any)
	if fn["name"] != "bash" || fn["arguments"] != `{"command":"ls"}` {
		t.Errorf("function = %v", fn)
	}
}

func TestSystemPromptCached(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	resetSystemPrompt()
	defer resetSystemPrompt()

	first := systemPrompt()
	if !strings.Contains(first, "Working directory: "+dir) {
		t.Fatalf("prompt misses the working directory: %q", first)
	}
	other := t.TempDir()
	t.Chdir(other)
	if got := systemPrompt(); got != first {
		t.Errorf("prompt was rebuilt without a reset:\n%q\n%q", first, got)
	}
	resetSystemPrompt()
	if got := systemPrompt(); !strings.Contains(got, "Working directory: "+other) {
		t.Errorf("prompt was not rebuilt after the reset: %q", got)
	}
}
