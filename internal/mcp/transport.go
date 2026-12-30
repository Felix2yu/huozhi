package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"huozhi/internal/middleware"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 本文件把 MCP 的 Streamable HTTP 传输接到 gin 上。
//
// 协议帧与无状态 Streamable HTTP（JSON 响应）由官方 go-sdk 提供：
//   - POST /mcp 单条 JSON-RPC 请求；无状态，不分配 Mcp-Session-Id；
//   - GET / DELETE 在无状态模式下由 SDK 返回 405（Allow: POST）。
//
// 鉴权交给上游中间件完成：本文件只从 gin 上下文读取 uid 与密钥 scope，
// 注入请求 context 后交给 SDK——API Key / JWT 两种接入方式共用同一套工具实现。
// 不是靠 tools/list 隐藏写工具来限权：只读密钥硬调写工具时，这里与工具 handler
// 各有一道失败关闭的校验。

const maxRequestBodyBytes = 4 << 20

// HandleHTTP MCP 传输入口，挂在 /mcp 与 /api/mcp 上。
func (s *Server) HandleHTTP(c *gin.Context) {
	uid := uidOf(c)
	if uid == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "未认证"})
		return
	}
	ctx := withUID(mcpContext(c), uid)
	s.HTTPHandler().ServeHTTP(c.Writer, c.Request.WithContext(ctx))
}

// wrapHTTP 在 SDK 传输处理器外包一层：
//   - 兼容旧客户端 / 手工 curl：没写 Content-Type / Accept 时补成 SDK 要求的形态；
//   - 拦截 tools/call 的「未知工具」「只读密钥硬调写工具」两种场景，保持迁移前
//     以 isError 工具结果返回（而非协议错误）的体验。
func (s *Server) wrapHTTP(sdkHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if r.Header.Get("Content-Type") == "" {
				r.Header.Set("Content-Type", "application/json")
			}
			if r.Header.Get("Accept") == "" {
				r.Header.Set("Accept", "application/json, text/event-stream")
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
			if err != nil {
				http.Error(w, "读取请求体失败", http.StatusBadRequest)
				return
			}
			if len(body) <= maxRequestBodyBytes {
				if s.interceptToolCall(w, r.Context(), body) {
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			} else {
				// 超限请求体交给 SDK 统一返回 413。
				r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
			}
		}
		sdkHandler.ServeHTTP(w, r)
	})
}

// rpcToolCallProbe 只抽取 tools/call 的工具名与 id，用于在进入 SDK 前做兼容处理：
//   - 未知工具：以 isError 结果返回（而非协议错误），模型能看到可用工具提示；
//   - 只读密钥硬调写工具：以 isError 结果说明为什么被拒、该换哪把密钥。
//
// 两者都在工具级返回，不中断会话，与迁移前行为一致。
type rpcToolCallProbe struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Name string `json:"name"`
	} `json:"params"`
}

func (s *Server) interceptToolCall(w http.ResponseWriter, ctx context.Context, body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var probe rpcToolCallProbe
	if err := json.Unmarshal(trimmed, &probe); err != nil || probe.Method != "tools/call" {
		return false
	}
	spec, _, known := s.toolSpec(probe.Params.Name)
	var res *mcp.CallToolResult
	switch {
	case !known:
		res = toolErrorResult(fmt.Sprintf("未知工具 %q。可用工具：%v", probe.Params.Name, s.toolNames()))
	case toolRequiresWrite(spec) && !canWrite(ctx):
		res = toolErrorResult(writeDeniedText(spec.Name))
	default:
		return false
	}
	out, err := json.Marshal(struct {
		JSONRPC string              `json:"jsonrpc"`
		ID      json.RawMessage     `json:"id"`
		Result  *mcp.CallToolResult `json:"result"`
	}{JSONRPC: "2.0", ID: probe.ID, Result: res})
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
	return true
}

// mcpContext 把中间件解析出的密钥权限带进工具分发层。
// 这里是「鉴权」与「是否允许写」之间唯一的接头：漏了这行，所有密钥都会被
// 当成只读（失败关闭），写工具对 MCP 客户端整体失效。
func mcpContext(c *gin.Context) context.Context {
	return WithScope(c.Request.Context(), c.GetString(middleware.CtxScope))
}

func uidOf(c *gin.Context) uint {
	v, ok := c.Get("uid")
	if !ok {
		return 0
	}
	switch x := v.(type) {
	case uint:
		return x
	case int:
		if x > 0 {
			return uint(x)
		}
	case int64:
		if x > 0 {
			return uint(x)
		}
	case float64:
		if x > 0 {
			return uint(x)
		}
	}
	return 0
}
