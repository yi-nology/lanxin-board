package service

import (
	"context"
	"testing"
	"time"

	"lanxin-board/internal/appconf"
)

func TestLLMStatusDisabledWithoutKey(t *testing.T) {
	svc, _ := newDigestService(t, appconf.LLM{}, nil)
	st := svc.LLMStatus(context.Background())
	if st.Enabled {
		t.Fatalf("enabled=true without key: %+v", st)
	}
	if st.UsedToday != 0 {
		t.Fatalf("used_today=%d, want 0", st.UsedToday)
	}
	// 未启用时如实返回空 model/base_url（不回填占位默认值）。
	if st.Model != "" || st.BaseURL != "" {
		t.Fatalf("disabled status should not carry model/base_url: %+v", st)
	}
	if st.DailyCallBudget != 0 {
		t.Fatalf("daily_call_budget=%d, want 0", st.DailyCallBudget)
	}
}

func TestLLMStatusCountsTodayMeta(t *testing.T) {
	svc, st := newDigestService(t, appconf.LLM{}, nil)
	ctx := context.Background()
	today := digestBudgetKeyPrefix + time.Now().Format("2006-01-02")
	yesterday := digestBudgetKeyPrefix + time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	if err := st.MetaSet(ctx, today, "2"); err != nil {
		t.Fatal(err)
	}
	if err := st.MetaSet(ctx, yesterday, "9"); err != nil {
		t.Fatal(err)
	}
	got := svc.LLMStatus(ctx)
	if got.UsedToday != 2 {
		t.Fatalf("used_today=%d, want 2", got.UsedToday)
	}

	// 非数字/负数/缺失都按 0 处理，不报错。
	if err := st.MetaSet(ctx, today, "not-a-number"); err != nil {
		t.Fatal(err)
	}
	if got := svc.LLMStatus(ctx); got.UsedToday != 0 {
		t.Fatalf("invalid meta used_today=%d, want 0", got.UsedToday)
	}
	if err := st.MetaSet(ctx, today, "-3"); err != nil {
		t.Fatal(err)
	}
	if got := svc.LLMStatus(ctx); got.UsedToday != 0 {
		t.Fatalf("negative meta used_today=%d, want 0", got.UsedToday)
	}
}

func TestLLMStatusEnabledReportsConfig(t *testing.T) {
	llmCfg := appconf.LLM{
		BaseURL:         "https://llm.example.test/v1/",
		Model:           "cfg-model",
		DailyCallBudget: 7,
	}
	client := newFakeLLMClient(t, "https://llm.example.test/v1", "client-model", 7)
	svc, _ := newDigestService(t, llmCfg, client)

	st := svc.LLMStatus(context.Background())
	if !st.Enabled {
		t.Fatalf("enabled=false with key: %+v", st)
	}
	if st.Model != "cfg-model" {
		t.Fatalf("model=%q, want cfg.LLM.model", st.Model)
	}
	if st.BaseURL != "https://llm.example.test/v1" {
		t.Fatalf("base_url=%q", st.BaseURL)
	}
	if st.DailyCallBudget != 7 {
		t.Fatalf("daily_call_budget=%d, want 7", st.DailyCallBudget)
	}
}
