package mcp

// 本文件保留 MCP 的工具定义与协议版本约定。
//
// JSON-RPC 协议帧与传输不再自研：统一使用官方 SDK
// github.com/modelcontextprotocol/go-sdk（见 server.go / transport.go），
// 这里只留下工具注册表与业务层需要的类型。

// ==================== 协议版本 ====================

const (
	// ProtocolVersionLatest 服务端首选版本。客户端请求的版本若服务端不支持，
	// 服务端会回落到自己支持的最新版本（规范允许，且主流客户端都能接受）。
	ProtocolVersionLatest = "2025-06-18"
	protocolVersion0326   = "2025-03-26"
	protocolVersion1105   = "2024-11-05"
)

// SupportedProtocolVersions 服务端支持的协议版本（按优先级降序）
var SupportedProtocolVersions = []string{ProtocolVersionLatest, protocolVersion0326, protocolVersion1105}

// NegotiateProtocolVersion 版本协商：客户端版本在支持列表内则原样采纳，
// 否则回落到服务端最新版本（而不是报错，避免旧客户端直接连不上）。
func NegotiateProtocolVersion(client string) string {
	for _, v := range SupportedProtocolVersions {
		if v == client {
			return v
		}
	}
	return ProtocolVersionLatest
}

const (
	ServerName    = "huozhi"
	ServerTitle   = "货殖记账"
	ServerVersion = "1.0.0"
)

// ==================== 工具 ====================

// Tool 工具定义
type Tool struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema ToolInputSchema  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// ToolInputSchema JSON Schema（MCP 要求 type 固定为 object）
type ToolInputSchema struct {
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties,omitempty"`
	Required   []string       `json:"required,omitempty"`
	// AdditionalProperties 显式声明，避免某些客户端把未声明字段视为非法
	AdditionalProperties bool `json:"additionalProperties"`
}

// ToolAnnotations 行为提示（MCP 2025-03-26 引入）
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint,omitempty"`
	DestructiveHint bool   `json:"destructiveHint,omitempty"`
	IdempotentHint  bool   `json:"idempotentHint,omitempty"`
	OpenWorldHint   bool   `json:"openWorldHint,omitempty"`
}
