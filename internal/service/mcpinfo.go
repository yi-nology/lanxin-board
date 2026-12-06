package service

import (
	"os"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/mcpserver"
)

// McpInfo 是 /api/mcp/info 的返回体：给 Web UI 展示 MCP 接入命令、
// token 路径、当前注册的工具集、资源与提示词（危险工具是否出现取决于
// allow_send）。
type McpInfo struct {
	Command       string                   `json:"command"`
	Args          []string                 `json:"args"`
	AllowSend     bool                     `json:"allow_send"`
	SendAllowlist []string                 `json:"send_allowlist"`
	TokenPath     string                   `json:"token_path"`
	Tools         []mcpserver.ToolInfo     `json:"tools"`
	Resources     []mcpserver.ResourceInfo `json:"resources"`
	Prompts       []mcpserver.PromptInfo   `json:"prompts"`
}

// McpInfo 汇总 MCP 客户端接入所需的信息。command 取当前可执行文件路径；
// os.Executable 失败时退回 "lanxin-board"，UI 仍可展示相对命令。
func (s *Service) McpInfo() McpInfo {
	cmd, err := os.Executable()
	if err != nil {
		cmd = "lanxin-board"
	}
	if s.cfg == nil {
		return McpInfo{
			Command:       cmd,
			Args:          []string{"mcp"},
			SendAllowlist: []string{},
			Tools:         mcpserver.ToolInfos(false),
			Resources:     mcpserver.ResourceInfos(),
			Prompts:       mcpserver.PromptInfos(),
		}
	}
	allowlist := append([]string{}, s.cfg.Mcp.SendAllowlist...)
	return McpInfo{
		Command:       cmd,
		Args:          []string{"mcp"},
		AllowSend:     s.cfg.Mcp.AllowSend,
		SendAllowlist: allowlist,
		TokenPath:     appconf.BoardTokenPath(s.cfg.Store.DSN),
		Tools:         mcpserver.ToolInfos(s.cfg.Mcp.AllowSend),
		Resources:     mcpserver.ResourceInfos(),
		Prompts:       mcpserver.PromptInfos(),
	}
}
