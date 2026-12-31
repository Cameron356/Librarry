// Package mcp implements a Model Context Protocol (MCP) server for Librarry
// over stdio.
//
// Transport: JSON-RPC 2.0 messages, one per line on stdin/stdout (the MCP
// stdio transport). LSP-style Content-Length framing is also accepted on
// input for robustness, but responses are always newline-delimited JSON.
// Nothing except JSON-RPC responses is ever written to stdout; diagnostics go
// to the logger (stderr).
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/apiclient"
)

const (
	// ProtocolVersion is the MCP protocol revision this server implements and
	// answers with when the client asks for a version it does not know.
	ProtocolVersion = "2025-06-18"
	// ServerName is the MCP serverInfo.name.
	ServerName = "librarry"
	// maxMessageBytes caps a single request/response message.
	maxMessageBytes = 16 << 20
)

// supportedProtocolVersions are the protocol revisions we can negotiate.
var supportedProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// JSON-RPC 2.0 error codes used by the server.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// ErrInvalidParams marks a tool argument error that must be reported as a
// JSON-RPC -32602 protocol error (per the MCP tools specification) rather than
// as a tool execution error (isError:true).
var ErrInvalidParams = errors.New("invalid params")

const instructions = "Librarry is a Radarr-for-books service: it monitors book series, searches " +
	"indexers and lending sources, grabs releases, downloads, verifies and imports them. " +
	"Start with system_status or system_health to confirm the daemon is reachable, then use " +
	"series_list, wanted_missing, search, queue_list and history_list to inspect state. " +
	"State-changing tools: search_grab, series_add, series_update, queue_delete, queue_retry, " +
	"queue_sync and command_run — confirm intent before deleting queue items or running jobs. " +
	"Credentials and indexers are always returned with secrets masked; never ask for or print " +
	"raw API keys, passwords or secret file contents."

// Options configures a Server.
type Options struct {
	// Client talks to the Librarry API. Required for tools/call.
	Client *apiclient.Client
	// Version is reported in serverInfo.version.
	Version string
	// Log receives diagnostics. It must write to stderr (or be discarded);
	// stdout is reserved for JSON-RPC.
	Log *slog.Logger
}

// Server is an MCP server: it handles JSON-RPC messages and dispatches MCP
// methods plus the registered Librarry tools.
type Server struct {
	client  *apiclient.Client
	version string
	log     *slog.Logger
	tools   []Tool
	byName  map[string]*Tool
}

// NewServer builds an MCP server with the Librarry tool set.
func NewServer(opts Options) *Server {
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "0.0.0-dev"
	}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	s := &Server{client: opts.Client, version: version, log: log}
	s.tools = s.buildTools()
	s.byName = make(map[string]*Tool, len(s.tools))
	for i := range s.tools {
		s.byName[s.tools[i].Name] = &s.tools[i]
	}
	return s
}

// Tools returns the registered tools in listing order.
func (s *Server) Tools() []Tool {
	out := make([]Tool, len(s.tools))
	copy(out, s.tools)
	return out
}

// --- JSON-RPC envelope types ---

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func nullID() json.RawMessage { return json.RawMessage("null") }

func errorResponse(id json.RawMessage, code int, message string, data any) *rpcResponse {
	if len(bytes.TrimSpace(id)) == 0 {
		id = nullID()
	}
	return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message, Data: data}}
}

func resultResponse(id json.RawMessage, result any) *rpcResponse {
	if len(bytes.TrimSpace(id)) == 0 {
		id = nullID()
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return errorResponse(id, CodeInternalError, "failed to encode result", nil)
	}
	return &rpcResponse{JSONRPC: "2.0", ID: id, Result: raw}
}

// --- stdio transport ---

// Serve reads newline-delimited JSON-RPC messages from in until EOF or context
// cancellation and writes responses to out, one JSON message per line. It
// returns nil on clean EOF.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	type frame struct {
		raw []byte
		err error
	}
	frames := make(chan frame, 1)
	go func() {
		br := bufio.NewReaderSize(in, 64*1024)
		for {
			raw, err := readMessage(br)
			if err != nil {
				select {
				case frames <- frame{err: err}:
				case <-ctx.Done():
				}
				return
			}
			if raw == nil {
				continue // blank line
			}
			select {
			case frames <- frame{raw: raw}:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case f := <-frames:
			if f.err != nil {
				if errors.Is(f.err, io.EOF) {
					return nil
				}
				return f.err
			}
			resp := s.handleRaw(ctx, f.raw)
			if resp == nil {
				continue
			}
			line, err := json.Marshal(resp)
			if err != nil {
				s.log.Error("mcp: encode response", "err", err)
				continue
			}
			line = append(line, '\n')
			if _, err := out.Write(line); err != nil {
				return err
			}
		}
	}
}

// readMessage reads one JSON-RPC message from r. MCP stdio delimits messages
// by newlines; Content-Length framed messages are also accepted. A blank line
// returns (nil, nil).
func readMessage(r *bufio.Reader) ([]byte, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				if trimmed := strings.TrimSpace(line); trimmed != "" {
					if len(trimmed) > maxMessageBytes {
						return nil, fmt.Errorf("mcp: message exceeds %d bytes", maxMessageBytes)
					}
					return []byte(trimmed), nil
				}
				return nil, io.EOF
			}
			return nil, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if isHeaderLine(trimmed) {
			return readContentLengthBody(r, trimmed)
		}
		if len(trimmed) > maxMessageBytes {
			return nil, fmt.Errorf("mcp: message exceeds %d bytes", maxMessageBytes)
		}
		return []byte(trimmed), nil
	}
}

func isHeaderLine(line string) bool {
	l := strings.ToLower(line)
	return strings.HasPrefix(l, "content-length:") || strings.HasPrefix(l, "content-type:")
}

// readContentLengthBody reads an LSP-style framed message: headers terminated
// by a blank line, followed by exactly Content-Length bytes.
func readContentLengthBody(r *bufio.Reader, first string) ([]byte, error) {
	length := -1
	parse := func(h string) {
		parts := strings.SplitN(h, ":", 2)
		if len(parts) != 2 {
			return
		}
		if strings.EqualFold(strings.TrimSpace(parts[0]), "Content-Length") {
			if n, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil && n >= 0 {
				length = n
			}
		}
	}
	parse(first)
	for length < 0 {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		t := strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(t) == "" {
			return nil, errors.New("mcp: invalid Content-Length framing (no Content-Length header)")
		}
		parse(t)
	}
	// Consume remaining headers up to the blank line.
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(line) == "" {
			break
		}
	}
	if length > maxMessageBytes {
		return nil, fmt.Errorf("mcp: message exceeds %d bytes", maxMessageBytes)
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// --- message handling ---

// HandleMessage processes one raw JSON-RPC message and returns the encoded
// response, or nil for notifications (which must not be answered).
func (s *Server) HandleMessage(ctx context.Context, raw []byte) []byte {
	resp := s.handleRaw(ctx, raw)
	if resp == nil {
		return nil
	}
	out, err := json.Marshal(resp)
	if err != nil {
		s.log.Error("mcp: encode response", "err", err)
		return nil
	}
	return out
}

func (s *Server) handleRaw(ctx context.Context, raw []byte) *rpcResponse {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		return errorResponse(nil, CodeInvalidRequest, "batch requests are not supported by MCP stdio", nil)
	}
	var req rpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return errorResponse(nil, CodeParseError, "parse error: "+err.Error(), nil)
	}
	isNotification := len(bytes.TrimSpace(req.ID)) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null"))
	if req.JSONRPC != "2.0" {
		if isNotification {
			s.log.Debug("mcp: ignoring notification with invalid jsonrpc version", "method", req.Method)
			return nil
		}
		return errorResponse(req.ID, CodeInvalidRequest, `jsonrpc must be "2.0"`, nil)
	}
	if strings.TrimSpace(req.Method) == "" {
		if isNotification {
			return nil
		}
		return errorResponse(req.ID, CodeInvalidRequest, "method is required", nil)
	}
	if isNotification {
		s.handleNotification(&req)
		return nil
	}
	result, rerr := s.dispatch(ctx, &req)
	if rerr != nil {
		return errorResponse(req.ID, rerr.Code, rerr.Message, rerr.Data)
	}
	return resultResponse(req.ID, result)
}

func (s *Server) handleNotification(req *rpcRequest) {
	switch req.Method {
	case "notifications/initialized":
		s.log.Debug("mcp: client initialized")
	case "notifications/cancelled":
		s.log.Debug("mcp: client cancelled a request")
	default:
		s.log.Debug("mcp: ignoring notification", "method", req.Method)
	}
}

func (s *Server) dispatch(ctx context.Context, req *rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return s.handleInitialize(req.Params), nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return s.handleToolsList(), nil
	case "tools/call":
		return s.handleToolsCall(ctx, req.Params)
	case "notifications/initialized":
		// Tolerated if sent with an id.
		return map[string]any{}, nil
	default:
		return nil, &rpcError{Code: CodeMethodNotFound, Message: "method not found: " + req.Method}
	}
}

func (s *Server) handleInitialize(params json.RawMessage) any {
	version := ProtocolVersion
	if len(bytes.TrimSpace(params)) > 0 {
		var p struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		if err := json.Unmarshal(params, &p); err == nil {
			for _, v := range supportedProtocolVersions {
				if p.ProtocolVersion == v {
					version = v
					break
				}
			}
			s.log.Info("mcp: initialize",
				"client", p.ClientInfo.Name,
				"client_version", p.ClientInfo.Version,
				"requested_protocol", p.ProtocolVersion,
				"protocol", version)
		}
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    ServerName,
			"version": s.version,
		},
		"instructions": instructions,
	}
}

type toolDescriptor struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

type toolsListResult struct {
	Tools []toolDescriptor `json:"tools"`
}

func (s *Server) handleToolsList() any {
	out := make([]toolDescriptor, 0, len(s.tools))
	for i := range s.tools {
		t := &s.tools[i]
		out = append(out, toolDescriptor{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
			Annotations: t.Annotations,
		})
	}
	return toolsListResult{Tools: out}
}

func (s *Server) handleToolsCall(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 {
		return nil, &rpcError{Code: CodeInvalidParams, Message: "tools/call requires params with a tool name"}
	}
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: CodeInvalidParams, Message: "invalid tools/call params: " + err.Error()}
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return nil, &rpcError{Code: CodeInvalidParams, Message: "missing tool name"}
	}
	tool := s.byName[name]
	if tool == nil {
		return nil, &rpcError{Code: CodeInvalidParams, Message: "unknown tool: " + name}
	}
	args, err := decodeArgs(p.Arguments)
	if err != nil {
		return nil, &rpcError{Code: CodeInvalidParams, Message: err.Error()}
	}
	if err := validateRequired(tool, args); err != nil {
		return nil, &rpcError{Code: CodeInvalidParams, Message: err.Error()}
	}
	start := time.Now()
	raw, cerr := s.callTool(ctx, tool, args)
	elapsed := time.Since(start)
	if cerr != nil {
		if errors.Is(cerr, ErrInvalidParams) {
			return nil, &rpcError{Code: CodeInvalidParams, Message: cerr.Error()}
		}
		s.log.Info("mcp: tool failed", "tool", name, "dur_ms", elapsed.Milliseconds(), "err", cerr.Error())
		return toolErrorResult(cerr), nil
	}
	s.log.Info("mcp: tool ok", "tool", name, "dur_ms", elapsed.Milliseconds())
	text := compactJSONText(raw)
	if text == "" {
		text = "{}"
	}
	return toolContentResult(text, false), nil
}

func (s *Server) callTool(ctx context.Context, tool *Tool, args Args) (res json.RawMessage, err error) {
	if s.client == nil {
		return nil, errors.New("no Librarry API client configured")
	}
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error("mcp: tool panicked", "tool", tool.Name, "panic", fmt.Sprint(rec))
			err = fmt.Errorf("internal error in tool %s", tool.Name)
		}
	}()
	return tool.Call(ctx, args)
}

func toolContentResult(text string, isError bool) map[string]any {
	out := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if isError {
		out["isError"] = true
	}
	return out
}

// toolErrorResult formats a tool execution failure as an MCP tool result with
// isError:true and a JSON body describing the error.
func toolErrorResult(err error) map[string]any {
	e := map[string]any{"message": err.Error()}
	var apiErr *apiclient.APIError
	if errors.As(err, &apiErr) {
		if apiErr.Message != "" {
			e["message"] = apiErr.Message
		}
		e["status"] = apiErr.Status
		if apiErr.Code != "" {
			e["code"] = apiErr.Code
		}
		if len(bytes.TrimSpace(apiErr.Details)) > 0 && !bytes.Equal(bytes.TrimSpace(apiErr.Details), []byte("null")) {
			var details any
			if json.Unmarshal(apiErr.Details, &details) == nil {
				e["details"] = details
			}
		}
		if apiErr.RequestID != "" {
			e["request_id"] = apiErr.RequestID
		}
	}
	payload := map[string]any{"ok": false, "error": e}
	raw, _ := json.Marshal(payload)
	return toolContentResult(string(raw), true)
}

// compactJSONText normalizes raw JSON output into compact single-line text.
func compactJSONText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if !json.Valid(trimmed) {
		return string(trimmed)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return string(trimmed)
	}
	return buf.String()
}
