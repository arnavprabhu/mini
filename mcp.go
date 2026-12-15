package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// mcpServerCfg describes one stdio MCP server in mcp.json.
type mcpServerCfg struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

type mcpFile struct {
	MCPServers map[string]mcpServerCfg `json:"mcpServers"`
}

type mcpToolEntry struct {
	tool   tool
	schema map[string]any
}

type mcpRPCResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// mcpClient manages one running stdio MCP server process.
type mcpClient struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	mu     sync.Mutex
	nextID int64
	closed bool
}

var (
	mcpMu       sync.Mutex
	mcpClients  map[string]*mcpClient
	mcpToolList []mcpToolEntry
)

// mcpSanitize replaces characters not allowed in function tool names with '_'.
func mcpSanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	return b.String()
}

// mcpConfigPaths returns the mcp.json paths to read: global, then project (if trusted).
func mcpConfigPaths(cwd string, trusted bool) []string {
	var paths []string
	if h := homeDir(); h != "" {
		p := filepath.Join(h, ".config", "mini", "mcp.json")
		if isFile(p) {
			paths = append(paths, p)
		}
	}
	if !trusted || cwd == "" {
		return paths
	}
	seen := map[string]bool{}
	var dirs []string
	if root := gitRoot(cwd); root != "" {
		dirs = append(dirs, root)
	}
	dirs = append(dirs, cwd)
	for _, d := range dirs {
		c := canonicalDir(d)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		p := filepath.Join(c, ".mini", "mcp.json")
		if isFile(p) {
			paths = append(paths, p)
		}
	}
	return paths
}

// mcpLoadConfigs reads and merges mcp.json files; project entries override global ones.
func mcpLoadConfigs(cwd string, trusted bool) map[string]mcpServerCfg {
	merged := map[string]mcpServerCfg{}
	for _, p := range mcpConfigPaths(cwd, trusted) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var f mcpFile
		if err := json.Unmarshal(b, &f); err != nil {
			fmt.Fprintf(os.Stderr, "warning: invalid mcp config %s: %v\n", p, err)
			continue
		}
		for name, sc := range f.MCPServers {
			if strings.TrimSpace(sc.Command) == "" {
				continue
			}
			merged[name] = sc
		}
	}
	return merged
}

func mcpStartClient(ctx context.Context, name string, sc mcpServerCfg) (*mcpClient, error) {
	cmd := exec.Command(sc.Command, sc.Args...)
	if len(sc.Env) > 0 {
		env := append([]string{}, os.Environ()...)
		for k, v := range sc.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &mcpClient{
		name:   name,
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 1<<20),
	}
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = c.rpc(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "mini", "version": version},
	})
	if err != nil {
		c.close()
		return nil, fmt.Errorf("initialize: %w", err)
	}
	_ = c.notify("notifications/initialized", map[string]any{})
	return c, nil
}

func (c *mcpClient) notify(method string, params any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("mcp server closed")
	}
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = c.stdin.Write(append(b, '\n'))
	return err
}

func (c *mcpClient) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errors.New("mcp server closed")
	}
	c.nextID++
	id := c.nextID
	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := c.stdin.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	type readResult struct {
		raw json.RawMessage
		err error
	}
	ch := make(chan readResult, 1)
	go func() {
		wantID := fmt.Sprintf("%d", id)
		for {
			line, rerr := c.stdout.ReadString('\n')
			if rerr != nil && len(strings.TrimSpace(line)) == 0 {
				ch <- readResult{err: rerr}
				return
			}
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			var resp mcpRPCResp
			if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
				if rerr != nil {
					ch <- readResult{err: rerr}
					return
				}
				continue
			}
			gotID := strings.TrimSpace(string(resp.ID))
			if gotID == "" || gotID == "null" {
				// Server notification; ignore and keep reading.
				continue
			}
			if gotID != wantID {
				continue
			}
			if resp.Error != nil {
				ch <- readResult{err: fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)}
				return
			}
			ch <- readResult{raw: resp.Result}
			return
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		return res.raw, res.err
	}
}

func (c *mcpClient) listTools(ctx context.Context) ([]mcpToolEntry, error) {
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := c.rpc(listCtx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var entries []mcpToolEntry
	for _, t := range payload.Tools {
		if t.Name == "" {
			continue
		}
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		if _, ok := schema["type"]; !ok {
			schema["type"] = "object"
		}
		remoteName := t.Name
		fullName := "mcp_" + mcpSanitize(c.name) + "_" + mcpSanitize(remoteName)
		desc := t.Description
		if desc == "" {
			desc = fmt.Sprintf("MCP tool %s from %s", remoteName, c.name)
		}
		client := c
		entries = append(entries, mcpToolEntry{
			tool: tool{
				name: fullName,
				desc: desc,
				fn: func(ctx context.Context, a map[string]any) (string, error) {
					return client.callTool(ctx, remoteName, a)
				},
			},
			schema: schema,
		})
	}
	return entries, nil
}

func (c *mcpClient) callTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	raw, err := c.rpc(callCtx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return "", err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return string(raw), nil
	}
	var parts []string
	for _, item := range res.Content {
		if item.Text != "" {
			parts = append(parts, item.Text)
		}
	}
	out := strings.Join(parts, "\n")
	if res.IsError {
		if out == "" {
			out = "mcp tool error"
		}
		return "", errors.New(out)
	}
	return out, nil
}

func (c *mcpClient) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.stdin.Close()
	if c.cmd != nil && c.cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = c.cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			_ = c.cmd.Process.Kill()
			<-done
		}
	}
}

// mcpInit closes any active MCP servers and starts those configured for cwd.
func mcpInit(ctx context.Context, cwd string, trusted bool) {
	mcpCloseAll()
	cfgs := mcpLoadConfigs(cwd, trusted)
	if len(cfgs) == 0 {
		return
	}
	names := make([]string, 0, len(cfgs))
	for name := range cfgs {
		names = append(names, name)
	}
	sort.Strings(names)

	clients := map[string]*mcpClient{}
	var entries []mcpToolEntry
	for _, name := range names {
		cl, err := mcpStartClient(ctx, name, cfgs[name])
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: mcp server %s failed to start: %v\n", name, err)
			continue
		}
		ts, err := cl.listTools(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: mcp server %s tools/list failed: %v\n", name, err)
			cl.close()
			continue
		}
		clients[name] = cl
		entries = append(entries, ts...)
	}

	mcpMu.Lock()
	mcpClients = clients
	mcpToolList = entries
	mcpMu.Unlock()
}

// mcpCloseAll shuts down all running MCP servers and clears discovered tools.
func mcpCloseAll() {
	mcpMu.Lock()
	clients := mcpClients
	mcpClients = nil
	mcpToolList = nil
	mcpMu.Unlock()
	for _, cl := range clients {
		cl.close()
	}
}

// mcpTools returns all currently discovered MCP tools.
func mcpTools() []tool {
	mcpMu.Lock()
	defer mcpMu.Unlock()
	if len(mcpToolList) == 0 {
		return nil
	}
	out := make([]tool, len(mcpToolList))
	for i, e := range mcpToolList {
		out[i] = e.tool
	}
	return out
}

// mcpFindTool looks up an MCP tool by name and returns it along with its JSON schema.
func mcpFindTool(name string) (*tool, map[string]any) {
	mcpMu.Lock()
	defer mcpMu.Unlock()
	for i := range mcpToolList {
		if mcpToolList[i].tool.name == name {
			t := mcpToolList[i].tool
			return &t, mcpToolList[i].schema
		}
	}
	return nil, nil
}

// mcpToolSchema returns the raw JSON inputSchema for an MCP tool, or nil for built-in tools.
func mcpToolSchema(name string) map[string]any {
	_, schema := mcpFindTool(name)
	return schema
}
