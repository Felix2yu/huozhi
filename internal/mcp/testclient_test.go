package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// rpcEnvelope JSON-RPC 响应外壳（测试用）
type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcErrorBody   `json:"error"`
}

type rpcErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// toolResultBody 工具调用结果（测试用，字段对齐 MCP 规范）
type toolResultBody struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError           bool            `json:"isError"`
	StructuredContent json.RawMessage `json:"structuredContent"`
}

func (r toolResultBody) text() string {
	out := ""
	for _, c := range r.Content {
		out += c.Text
	}
	return out
}

// toolListItem tools/list 的单条工具定义（测试用）
type toolListItem struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
}

func rpcRequest(t *testing.T, method string, params any) []byte {
	t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// runRPC 经官方 SDK 的无状态 Streamable HTTP 处理器（含兼容包装层）发送请求，
// 把 uid 与 scope 注入请求 context，等价于 HTTP 鉴权中间件的产物。
func runRPC(t *testing.T, s *Server, uid uint, scope string, body []byte) (*httptest.ResponseRecorder, rpcEnvelope) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	ctx := withUID(WithScope(context.Background(), scope), uid)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	s.HTTPHandler().ServeHTTP(w, req)

	var env rpcEnvelope
	trimmed := bytes.TrimSpace(w.Body.Bytes())
	if w.Code == http.StatusOK && len(trimmed) > 0 && trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &env); err != nil {
			t.Fatalf("unmarshal rpc response: %v; body=%s", err, w.Body.String())
		}
	}
	return w, env
}

func runRPCMust(t *testing.T, s *Server, uid uint, scope, method string, params any) rpcEnvelope {
	t.Helper()
	w, env := runRPC(t, s, uid, scope, rpcRequest(t, method, params))
	if w.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", method, w.Code, w.Body.String())
	}
	if env.Error != nil {
		t.Fatalf("%s: rpc error: %+v", method, env.Error)
	}
	return env
}

func callToolRPC(t *testing.T, s *Server, uid uint, scope, name string, args map[string]any) toolResultBody {
	t.Helper()
	env := runRPCMust(t, s, uid, scope, "tools/call", map[string]any{"name": name, "arguments": args})
	var res toolResultBody
	if err := json.Unmarshal(env.Result, &res); err != nil {
		t.Fatalf("unmarshal tool result: %v; result=%s", err, string(env.Result))
	}
	return res
}

func listToolsFor(t *testing.T, s *Server, uid uint, scope string) []toolListItem {
	t.Helper()
	env := runRPCMust(t, s, uid, scope, "tools/list", nil)
	var list struct {
		Tools []toolListItem `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &list); err != nil {
		t.Fatalf("unmarshal tools/list: %v; result=%s", err, string(env.Result))
	}
	return list.Tools
}
