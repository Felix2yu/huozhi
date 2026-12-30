package mcp

import (
	"bytes"
	"context"
	"huozhi/internal/database"
	"huozhi/internal/middleware"
	"huozhi/internal/models"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newMCPEngine 搭一个只挂 MCP 端点的最小 gin 引擎（含鉴权中间件）
func newMCPEngine(t *testing.T) (*gin.Engine, *Server) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	s := newTestServer(t)
	r := gin.New()
	h := func(c *gin.Context) { s.HandleHTTP(c) }
	r.GET("/mcp", middleware.MCPAuth(), h)
	r.POST("/mcp", middleware.MCPAuth(), h)
	r.DELETE("/mcp", middleware.MCPAuth(), h)
	return r, s
}

func apiKeyOf(t *testing.T, uid uint) string {
	t.Helper()
	var u models.User
	if err := database.DB.First(&u, uid).Error; err != nil {
		t.Fatal(err)
	}
	if u.APIKey == nil {
		t.Fatal("user has no api key")
	}
	return *u.APIKey
}

// readKeyOf 为指定用户建一把只读 API 密钥（64 位十六进制）
func readKeyOf(t *testing.T, uid uint, seed string) string {
	t.Helper()
	key := strings.Repeat(seed, 64/len(seed))[:64]
	k := models.APIKey{UserID: uid, Name: "read-test", Key: key, Scope: models.ScopeRead, Enabled: true}
	if err := database.DB.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	return key
}

func TestMCPHTTPUnauthorized(t *testing.T) {
	r, _ := newMCPEngine(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("未带凭据应 401，got %d", w.Code)
	}
	if w.Header().Get("WWW-Authenticate") == "" {
		t.Error("401 应带 WWW-Authenticate 头")
	}
}

func TestMCPHTTPInitializeStateless(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_http")
	key := apiKeyOf(t, uid)

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"t","version":"1"}}}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get(mcpSessionIDHeader) != "" {
		t.Error("无状态模式不应返回 Mcp-Session-Id")
	}
	if !strings.Contains(w.Body.String(), `"protocolVersion":"2025-06-18"`) {
		t.Errorf("响应缺少协议版本: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "search_transactions") || !strings.Contains(w.Body.String(), "instructions") {
		t.Errorf("initialize 应包含工具清单说明: %s", w.Body.String())
	}
}

const mcpSessionIDHeader = "Mcp-Session-Id"

func TestMCPHTTPJSONResponse(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_json")
	key := apiKeyOf(t, uid)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Accept", "application/json, text/event-stream")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("无状态 JSON 模式应回 application/json，got %s", ct)
	}
	if !strings.Contains(w.Body.String(), "search_transactions") {
		t.Errorf("tools/list 响应缺少工具: %s", w.Body.String())
	}
}

func TestMCPHTTPReadScopeHidesWriteTools(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_read_http")
	key := readKeyOf(t, uid, "abcdef01")

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Accept", "application/json, text/event-stream")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, `"name":"create_transaction"`) {
		t.Errorf("只读密钥不应看到写工具: %s", body)
	}
	if !strings.Contains(body, `"name":"search_transactions"`) {
		t.Errorf("只读密钥应看到只读工具: %s", body)
	}

	// 硬调写工具也必须被拒（工具级 isError，而非协议错误）
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_transaction","arguments":{"amount":1}}}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-API-Key", key)
	req2.Header.Set("Accept", "application/json, text/event-stream")
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("tools/call code=%d body=%s", w2.Code, w2.Body.String())
	}
	if !strings.Contains(w2.Body.String(), `"isError":true`) || !strings.Contains(w2.Body.String(), "只读") {
		t.Errorf("只读密钥硬调写工具应返回只读提示: %s", w2.Body.String())
	}
}

func TestMCPHTTPNotificationReturns202(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_notif")
	key := apiKeyOf(t, uid)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp",
		bytes.NewBufferString(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("通知应回 202，got %d body=%s", w.Code, w.Body.String())
	}
	if w.Body.Len() != 0 {
		t.Errorf("通知不应有响应体，got %q", w.Body.String())
	}
}

func TestMCPHTTPBatchRequest(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_batch_http")
	key := apiKeyOf(t, uid)

	body := `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(strings.TrimSpace(w.Body.String()), "[") {
		t.Errorf("批量请求应回数组，got %s", w.Body.String())
	}
}

func TestMCPHTTPGetAndDeleteReturn405(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_get")
	key := apiKeyOf(t, uid)

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/mcp", nil)
		req.Header.Set("X-API-Key", key)
		req.Header.Set("Accept", "application/json, text/event-stream")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s 无状态模式应 405，got %d body=%s", method, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("Allow"), "POST") {
			t.Errorf("%s 405 应带 Allow: POST，got %q", method, w.Header().Get("Allow"))
		}
	}
}

func TestMCPHTTPBadJSON(t *testing.T) {
	r, _ := newMCPEngine(t)
	uid, _ := newTestUser(t, "u_badjson")
	key := apiKeyOf(t, uid)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{not json`))
	req.Header.Set("X-API-Key", key)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400，got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(strings.ToLower(w.Body.String()), "json") {
		t.Errorf("应返回解析失败说明: %s", w.Body.String())
	}
}

// TestSDKInMemoryClient 用官方 SDK 内存传输连上读写 Server，验证清单、注解与工具调用。
func TestSDKInMemoryClient(t *testing.T) {
	s := newTestServer(t)
	s.HTTPHandler() // 触发构建 sdkWrite / sdkRead

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx := withUID(WithScope(context.Background(), models.ScopeWrite), 1)
	if _, err := s.sdkWrite.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatalf("server Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "huozhi-test", Version: "test"}, nil)
	cs, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatalf("client Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(list.Tools) != len(toolHandlers) {
		t.Fatalf("tools = %d, handlers = %d", len(list.Tools), len(toolHandlers))
	}
	for _, tl := range list.Tools {
		if tl.Annotations == nil {
			t.Errorf("%s: annotations 缺失", tl.Name)
			continue
		}
		spec, _, _ := s.toolSpec(tl.Name)
		if tl.Annotations.ReadOnlyHint != !toolRequiresWrite(spec) {
			t.Errorf("%s: readOnlyHint=%v 与工具读写属性不一致", tl.Name, tl.Annotations.ReadOnlyHint)
		}
	}

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_books", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_books 不应失败: %+v", res.Content)
	}
}
