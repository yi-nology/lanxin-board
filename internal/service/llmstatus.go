package service

import (
	"context"
	"strconv"
	"strings"
	"time"

	"lanxin-board/internal/llmx"
)

// LLMStatus 是 GET /api/llm/status 的返回体：只报告能力开关与当日用量，
// 绝不包含 API key 或请求/响应正文。字段名保持 snake_case 供 UI 直接消费。
type LLMStatus struct {
	Enabled         bool   `json:"enabled"`
	Model           string `json:"model"`
	BaseURL         string `json:"base_url"`
	DailyCallBudget int    `json:"daily_call_budget"`
	UsedToday       int    `json:"used_today"`
}

// LLMStatus 汇总当前 LLM 能力状态。used_today 读取日报预算使用的同一 meta
// 键（llm_calls:<YYYY-MM-DD>）；缺失或读取失败按 0 处理，不影响接口可用性。
func (s *Service) LLMStatus(ctx context.Context) LLMStatus {
	st := LLMStatus{
		Enabled: s.LLMEnabled(),
		Model:   s.llmModel(),
		BaseURL: llmx.DefaultBaseURL,
	}
	if s.cfg != nil {
		if model := strings.TrimSpace(s.cfg.LLM.Model); model != "" {
			st.Model = model
		}
		if base := strings.TrimRight(strings.TrimSpace(s.cfg.LLM.BaseURL), "/"); base != "" {
			st.BaseURL = base
		}
	}
	if s.llm != nil {
		st.DailyCallBudget = s.llm.DailyCallBudget()
	} else if s.cfg != nil {
		st.DailyCallBudget = s.cfg.LLM.DailyCallBudget
	}
	if s.st != nil {
		key := digestBudgetKeyPrefix + time.Now().Format("2006-01-02")
		if raw, err := s.st.MetaGet(ctx, key); err == nil {
			if n, cerr := strconv.Atoi(strings.TrimSpace(raw)); cerr == nil && n > 0 {
				st.UsedToday = n
			}
		}
	}
	return st
}
