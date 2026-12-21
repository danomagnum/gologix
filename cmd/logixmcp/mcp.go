package main

// A minimal Model Context Protocol server: JSON-RPC 2.0 messages, one per
// line, over stdin/stdout, offering tools only.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
)

const protocolVersion = "2025-06-18"

var supportedVersions = map[string]bool{
	"2024-11-05": true, "2025-03-26": true, "2025-06-18": true, "2025-11-25": true,
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Tool is an MCP tool.
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	// Handler runs the tool. Its result is sent to the client as JSON text
	// (or as is, if it is a string).
	Handler func(ctx context.Context, args json.RawMessage) (any, error) `json:"-"`
}

type mcpServer struct {
	name, version, instructions string
	tools                       []*Tool
	byName                      map[string]*Tool
	out                         io.Writer
	mu                          sync.Mutex // guards out
	log                         *slog.Logger
}

func newMCPServer(name, version, instructions string, log *slog.Logger) *mcpServer {
	return &mcpServer{name: name, version: version, instructions: instructions, byName: map[string]*Tool{}, log: log}
}

// add registers a tool that only reads, from files or from the controller.
func (s *mcpServer) add(t *Tool) {
	if t.Annotations == nil {
		t.Annotations = map[string]any{}
	}
	t.Annotations["readOnlyHint"] = true
	t.Annotations["destructiveHint"] = false
	s.tools = append(s.tools, t)
	s.byName[t.Name] = t
}

// addWrite registers a tool that writes to the controller, so clients ask
// before running it.
func (s *mcpServer) addWrite(t *Tool) {
	if t.Annotations == nil {
		t.Annotations = map[string]any{}
	}
	t.Annotations["readOnlyHint"] = false
	t.Annotations["destructiveHint"] = true
	t.Annotations["idempotentHint"] = false
	t.Annotations["openWorldHint"] = true
	s.tools = append(s.tools, t)
	s.byName[t.Name] = t
}

func (s *mcpServer) send(m rpcMessage) {
	m.JSONRPC = "2.0"
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		s.log.Error("marshal response", "err", err)
		return
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out.Write(append(b, '\n'))
}

// serve reads requests until in closes. Tool calls run concurrently.
func (s *mcpServer) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = out
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var wg sync.WaitGroup
	defer wg.Wait()
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m rpcMessage
		if err := json.Unmarshal(line, &m); err != nil {
			s.send(rpcMessage{ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			continue
		}
		if m.Method == "" {
			continue // a response to something we never send
		}
		if len(m.ID) == 0 {
			continue // notification: initialized, cancelled, ...
		}
		if m.Method == "tools/call" {
			wg.Add(1)
			go func(m rpcMessage) {
				defer wg.Done()
				s.handle(ctx, m)
			}(m)
			continue
		}
		s.handle(ctx, m)
	}
	return sc.Err()
}

func (s *mcpServer) handle(ctx context.Context, m rpcMessage) {
	reply := rpcMessage{ID: m.ID}
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(m.Params, &p)
		v := protocolVersion
		if supportedVersions[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		reply.Result = map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.name, "version": s.version},
			"instructions":    s.instructions,
		}
	case "ping":
		reply.Result = map[string]any{}
	case "tools/list":
		reply.Result = map[string]any{"tools": s.tools}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			reply.Error = &rpcError{-32602, "invalid params"}
			break
		}
		t, ok := s.byName[p.Name]
		if !ok {
			reply.Error = &rpcError{-32602, "unknown tool " + p.Name}
			break
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		reply.Result = s.call(ctx, t, p.Arguments)
	default:
		reply.Error = &rpcError{-32601, "method not found: " + m.Method}
	}
	s.send(reply)
}

func (s *mcpServer) call(ctx context.Context, t *Tool, args json.RawMessage) (res map[string]any) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("tool panic", "tool", t.Name, "panic", r)
			res = toolText(fmt.Sprintf("internal error in %s: %v", t.Name, r), true)
		}
	}()
	v, err := t.Handler(ctx, args)
	if err != nil {
		return toolText(err.Error(), true)
	}
	if str, ok := v.(string); ok {
		return toolText(str, false)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep "->" and "<" readable in tool text
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return toolText(err.Error(), true)
	}
	return toolText(strings.TrimSuffix(buf.String(), "\n"), false)
}

func toolText(s string, isErr bool) map[string]any {
	r := map[string]any{"content": []map[string]any{{"type": "text", "text": s}}}
	if isErr {
		r["isError"] = true
	}
	return r
}

// schema helpers

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func integer(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func num(desc string) map[string]any { return map[string]any{"type": "number", "description": desc} }
func strList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}
func enum(desc string, vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": vals, "description": desc}
}

// bind decodes tool arguments, rejecting unknown fields.
func bind(args json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
