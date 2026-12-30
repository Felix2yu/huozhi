package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"huozhi/internal/handlers"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolHandler 工具实现。uid 由鉴权中间件注入，工具内部无需再关心身份来源。
// 返回 (结果数据, error)：error 非空时转成 isError=true 的工具结果，
// 让错误文本进入模型上下文而非直接中断会话。
type ToolHandler func(ctx context.Context, uid uint, args map[string]any) (any, error)

// Server MCP 服务端：持有工具注册表，并据此构建官方 go-sdk 的 MCP Server。
//
// 协议帧、传输与协议版本协商统一交给官方 SDK
// （github.com/modelcontextprotocol/go-sdk），本项目只保留工具注册表与业务实现。
// 按密钥 scope 区分读写时准备两个 SDK Server：
//   - sdkWrite 注册全部工具（读 + 写）；
//   - sdkRead 只注册只读工具，tools/list 天然不暴露写工具。
//
// 写工具在 handler 内仍会再次校验 scope（失败关闭），不只依赖列表隐藏。
type Server struct {
	mu       sync.RWMutex
	tools    map[string]Tool
	handlers map[string]ToolHandler
	order    []string

	buildOnce   sync.Once
	sdkWrite    *mcp.Server
	sdkRead     *mcp.Server
	httpHandler http.Handler
}

// New 创建一个尚未注册任何工具的 MCP 服务端
func New() *Server {
	return &Server{
		tools:    make(map[string]Tool),
		handlers: make(map[string]ToolHandler),
	}
}

// Register 注册工具。同名重复注册直接报错，避免部署期静默覆盖。
func (s *Server) Register(t Tool, h ToolHandler) error {
	if t.Name == "" || h == nil {
		return errors.New("mcp: 工具名与处理函数均不能为空")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tools[t.Name]; ok {
		return fmt.Errorf("mcp: 工具 %q 重复注册", t.Name)
	}
	s.tools[t.Name] = t
	s.handlers[t.Name] = h
	s.order = append(s.order, t.Name)
	return nil
}

// Tools 按注册顺序返回工具清单
func (s *Server) Tools() []Tool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Tool, 0, len(s.order))
	for _, n := range s.order {
		out = append(out, s.tools[n])
	}
	return out
}

func (s *Server) toolNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, len(s.order))
	copy(out, s.order)
	return out
}

func (s *Server) toolSpec(name string) (Tool, ToolHandler, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tools[name]
	if !ok {
		return Tool{}, nil, false
	}
	return t, s.handlers[name], true
}

// initSDK 按注册表构建读写两个官方 SDK Server，并创建无状态 Streamable HTTP 处理器。
func (s *Server) initSDK() {
	s.sdkWrite = s.buildSDK(true)
	s.sdkRead = s.buildSDK(false)
	s.httpHandler = s.wrapHTTP(mcp.NewStreamableHTTPHandler(s.mcpServerFor, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        maxRequestBodyBytes,
	}))
}

func (s *Server) buildSDK(includeWrite bool) *mcp.Server {
	srv := mcp.NewServer(
		&mcp.Implementation{Name: ServerName, Title: ServerTitle, Version: ServerVersion},
		&mcp.ServerOptions{
			Instructions:              serverInstructions,
			SupportedProtocolVersions: SupportedProtocolVersions,
			Capabilities: &mcp.ServerCapabilities{
				Tools:     &mcp.ToolCapabilities{},
				Resources: &mcp.ResourceCapabilities{},
				Prompts:   &mcp.PromptCapabilities{},
				Logging:   &mcp.LoggingCapabilities{},
			},
		},
	)

	s.mu.RLock()
	order := append([]string(nil), s.order...)
	specs := make([]Tool, 0, len(order))
	handlers := make([]ToolHandler, 0, len(order))
	for _, n := range order {
		specs = append(specs, s.tools[n])
		handlers = append(handlers, s.handlers[n])
	}
	s.mu.RUnlock()

	for i, spec := range specs {
		if !includeWrite && toolRequiresWrite(spec) {
			continue
		}
		// 使用 SDK 的底层 AddTool：本仓工具的参数解析刻意兼容宽松类型
		// （金额可写 "35元"、id 可传数字或字符串、布尔可写 "true"），
		// 严格 schema 校验会在进入业务层前误拒这些历史兼容写法，
		// 因此入参校验仍由业务层完成，工具 schema 原样对外展示。
		srv.AddTool(toSDKTool(spec), s.makeHandler(spec, handlers[i]))
	}
	return srv
}

func (s *Server) mcpServerFor(r *http.Request) *mcp.Server {
	if canWrite(r.Context()) {
		return s.sdkWrite
	}
	return s.sdkRead
}

// HTTPHandler 返回无状态 Streamable HTTP 处理器；身份与 scope 从请求 context 读取，
// 由传输层（HandleHTTP / 测试辅助）注入。
func (s *Server) HTTPHandler() http.Handler {
	s.buildOnce.Do(s.initSDK)
	return s.httpHandler
}

func (s *Server) makeHandler(spec Tool, h ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// 权限闸门：不管走哪条传输、哪个客户端，写工具都要在这里再校验一次，
		// 以工具错误返回而非 JSON-RPC 错误，让模型能把「密钥权限不够」讲给用户听。
		if toolRequiresWrite(spec) && !canWrite(ctx) {
			return toolErrorResult(writeDeniedText(spec.Name)), nil
		}
		args := map[string]any{}
		if raw := req.Params.Arguments; len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &args); err != nil {
				return toolErrorResult("参数解析失败：" + err.Error()), nil
			}
		}
		data, err := h(ctx, uidFromContext(ctx), args)
		if err != nil {
			return toolErrorResult(toolErrorText(err)), nil
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: mustJSON(data)}},
			StructuredContent: data,
		}, nil
	}
}

// toSDKTool 把本地工具定义转成 SDK 工具定义，保留 schema 与行为注解。
func toSDKTool(t Tool) *mcp.Tool {
	out := &mcp.Tool{
		Name:        t.Name,
		Description: t.Description,
		InputSchema: t.InputSchema,
	}
	ann := t.Annotations
	if ann == nil {
		ann = &ToolAnnotations{}
	}
	destructive := ann.DestructiveHint
	openWorld := ann.OpenWorldHint
	out.Annotations = &mcp.ToolAnnotations{
		Title:           ann.Title,
		ReadOnlyHint:    ann.ReadOnlyHint,
		DestructiveHint: &destructive,
		IdempotentHint:  ann.IdempotentHint,
		OpenWorldHint:   &openWorld,
	}
	return out
}

func toolErrorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: true,
	}
}

// writeDeniedText 只读密钥硬调写工具时的提示：告诉用户该去哪里换一把读写密钥。
func writeDeniedText(name string) string {
	return fmt.Sprintf(
		"当前密钥只有只读权限，不能执行写操作 %q。若确需写入，请在货殖「设置 → API 密钥」为这个客户端新建一把「读写」密钥，或改用账号登录的 JWT。",
		name)
}

func mustJSON(v any) string {
	if v == nil {
		return "{}"
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// toolErrorText 把工具执行错误渲染成给模型看的文本。
// 关键：错误信息要带「下一步怎么做」，而不是干巴巴一句失败——
// 模型只能依据这段文本决定重试策略，纯 "not found" 会让它原地打转。
func toolErrorText(err error) string {
	if err == nil {
		return ""
	}
	var ce *handlers.CoreError
	if errors.As(err, &ce) {
		switch ce.Status {
		case 404:
			return "未找到：" + ce.Message + "。请先用 search_transactions 定位账单并确认 id。"
		case 403:
			return "无权限：" + ce.Message
		default:
			return ce.Message
		}
	}
	return err.Error()
}

// ==================== 请求身份 ====================

type uidCtxKey struct{}

// withUID 把鉴权中间件解析出的用户 ID 注入 ctx，由 SDK 工具 handler 读取。
func withUID(ctx context.Context, uid uint) context.Context {
	return context.WithValue(ctx, uidCtxKey{}, uid)
}

func uidFromContext(ctx context.Context) uint {
	v, _ := ctx.Value(uidCtxKey{}).(uint)
	return v
}
