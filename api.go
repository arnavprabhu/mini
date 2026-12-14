package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type call struct {
	id, name, arguments string
}

type usage struct {
	prompt, completion, cached, last int
	cost                             float64
}

// parseStream consumes server-sent events, calling onText/onReason as they arrive.
func parseStream(r io.Reader, onText, onReason func(string)) (string, []call, usage, error) {
	var text string
	var tcs []call
	var u usage
	br := bufio.NewReader(r)
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return text, nil, u, rerr // read error: the stream is not complete
		}
		if !strings.HasPrefix(line, "data:") {
			if rerr != nil {
				break
			}
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "[DONE]" {
			break
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string
					Reasoning        *string `json:"reasoning"`
					ReasoningContent *string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int
						ID       string
						Function struct {
							Name      string
							Arguments string
						}
					} `json:"tool_calls"`
				}
			}
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
				Cost *float64
			}
			Error *struct {
				Message string
			}
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return text, nil, u, err
		}
		if ev.Error != nil {
			return text, nil, u, errors.New(ev.Error.Message)
		}
		if ev.Usage != nil {
			u.prompt, u.completion = ev.Usage.PromptTokens, ev.Usage.CompletionTokens
			u.last = ev.Usage.PromptTokens
			if ev.Usage.PromptTokensDetails != nil {
				u.cached = ev.Usage.PromptTokensDetails.CachedTokens
			}
			if ev.Usage.Cost != nil {
				u.cost = *ev.Usage.Cost
			}
		}
		for _, ch := range ev.Choices {
			if ch.Delta.Content != "" {
				text += ch.Delta.Content
				onText(ch.Delta.Content)
			}
			for _, rc := range []*string{ch.Delta.Reasoning, ch.Delta.ReasoningContent} {
				if rc != nil && *rc != "" {
					onReason(*rc)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				for len(tcs) <= tc.Index {
					tcs = append(tcs, call{})
				}
				c := &tcs[tc.Index]
				if tc.ID != "" {
					c.id = tc.ID
				}
				if tc.Function.Name != "" {
					c.name = tc.Function.Name
				}
				c.arguments += tc.Function.Arguments
			}
		}
		if rerr != nil {
			break
		}
	}
	return text, tcs, u, nil
}

// apiClient is shared so connections stay alive; no timeout, cancellation comes from the context.
var apiClient = &http.Client{}

func streamChat(ctx context.Context, cfg config, history []map[string]any, onText, onReason func(string)) (string, []call, usage, error) {
	msgs := append([]map[string]any{{"role": "system", "content": systemPrompt()}}, history...)
	var schemas []map[string]any
	for _, t := range offered() {
		props := map[string]any{}
		var req []string
		for _, p := range t.params {
			props[p.name] = map[string]any{"type": p.typ, "description": p.desc}
			if p.req {
				req = append(req, p.name)
			}
		}
		schemas = append(schemas, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.name,
				"description": t.desc,
				"parameters": map[string]any{
					"type":       "object",
					"properties": props,
					"required":   req,
				},
			},
		})
	}
	body := map[string]any{
		"model":    cfg.model,
		"messages": msgs,
		"tools":    schemas,
		"stream":   true,
		"stream_options": map[string]any{
			"include_usage": true,
		},
	}
	if e := os.Getenv("MINI_EFFORT"); e != "" {
		body["reasoning_effort"] = e
	}
	b, err := json.Marshal(body)
	if err != nil {
		return "", nil, usage{}, err
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		r, err := http.NewRequestWithContext(ctx, "POST", cfg.baseURL+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return "", nil, usage{}, err
		}
		r.Header.Set("Authorization", "Bearer "+cfg.key)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("User-Agent", "mini/0.1")
		r.Header.Set("X-Title", "mini")
		r.Header.Set("x-opencode-session", cfg.session)
		resp, err := apiClient.Do(r)
		if err != nil {
			lastErr = err // network error before any chunk: retry
		} else if resp.StatusCode != 200 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, clip(string(b), 500))
			if resp.StatusCode != 429 && resp.StatusCode < 500 {
				return "", nil, usage{}, lastErr
			}
		} else {
			text, calls, u, err := parseStream(resp.Body, onText, onReason)
			resp.Body.Close()
			return text, calls, u, err
		}
		if attempt >= 3 {
			break
		}
		d := time.Duration(1<<uint(attempt)) * time.Second // 1s, 2s, 4s
		select {
		case <-ctx.Done():
			return "", nil, usage{}, ctx.Err()
		case <-time.After(d):
		}
	}
	return "", nil, usage{}, lastErr
}
