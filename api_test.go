package main

import (
	"strings"
	"testing"
)

func TestParseStreamReasoningContent(t *testing.T) {
	s := `data: {"choices":[{"index":0,"delta":{"reasoning_content":"think "}}]}
data: {"choices":[{"index":0,"delta":{"reasoning_content":"more","content":"answer"}}]}
data: [DONE]
`
	text, reason, field, calls, _, err := parseStream(strings.NewReader(s), func(string) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if text != "answer" || reason != "think more" || field != "reasoning_content" || len(calls) != 0 {
		t.Errorf("text=%q reason=%q field=%q calls=%v", text, reason, field, calls)
	}
}

func TestChatBodyEffortOff(t *testing.T) {
	for _, effort := range []string{"off", "none"} {
		body := chatBody(config{model: "m", effort: effort}, nil, nil, "")
		if _, ok := body["reasoning_effort"]; ok {
			t.Errorf("effort %q still sent reasoning_effort", effort)
		}
	}
	body := chatBody(config{model: "m", effort: "high"}, nil, nil, "")
	if body["reasoning_effort"] != "high" {
		t.Errorf("effort high sent %v", body["reasoning_effort"])
	}
}

func TestParseStreamReasoningLastFieldWins(t *testing.T) {
	s := `data: {"choices":[{"index":0,"delta":{"reasoning":"a","reasoning_content":"b"}}]}
data: [DONE]
`
	_, reason, field, _, _, err := parseStream(strings.NewReader(s), func(string) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if reason != "ab" || field != "reasoning_content" {
		t.Errorf("reason=%q field=%q", reason, field)
	}
}
