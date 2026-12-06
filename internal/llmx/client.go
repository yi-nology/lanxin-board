// Package llmx 封装 P2 日报所需的 OpenAI 兼容 LLM 调用。
//
// 设计边界：
//   - 只做「请求 → 解析 markdown」这一层；预算、缓存、降级由 service 负责。
//   - 请求/响应正文绝不写日志；错误只带状态码/分类，不带响应体。
//   - 无 API key 时构造成功但 Enabled()==false，调用方走规则摘要。
package llmx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cloudwego/hertz/pkg/protocol"
	retry "github.com/oekit/concurrency/retry"
	retryhttp "github.com/oekit/concurrency/retry/httpx"
	oekithttp "github.com/oekit/httpx"
	"github.com/oekit/pkg/jsonrepair"
	"github.com/oekit/pkg/urlguard"

	"lanxin-board/internal/appconf"
)

const (
	// DefaultBaseURL 是公司内网 OpenAI 兼容网关的默认地址。
	DefaultBaseURL = "https://tokens.kylinos.cn/v1"
	// DefaultModel 是默认模型名。
	DefaultModel = "cec-ds-flash"
	// DefaultAPIKeyEnv 是默认的 API key 环境变量名。
	DefaultAPIKeyEnv = "LANXIN_BOARD_LLM_KEY"

	requestTimeout    = 30 * time.Second
	digestMaxTokens   = 900
	digestTemperature = 0.2
	// 分诊/建议回复的采样参数：分诊要稳定，建议可以略高温度。
	triageMaxTokens    = 900
	triageTemperature  = 0.1
	suggestMaxTokens   = 600
	suggestTemperature = 0.5
	maxAttempts        = 3
	initialBackoff     = 1 * time.Second
	maxBackoff         = 4 * time.Second
)

var (
	// ErrDisabled 表示未配置 API key，调用方应直接走规则摘要。
	ErrDisabled = errors.New("llm: LLM 未启用（缺少 API key）")
	// ErrEmptyResponse 表示网关返回空响应或空 choices。
	ErrEmptyResponse = errors.New("llm: 响应为空")
	// ErrInvalidResponse 表示网关内容不是可解析的 JSON/markdown。
	ErrInvalidResponse = errors.New("llm: 响应格式非法")
)

// Client 是单个 OpenAI 兼容网关的调用器。构造后只读，可并发使用。
type Client struct {
	model  string
	key    string
	budget int
	hz     *oekithttp.Client
	// retryCfg 允许同包测试缩短退避；生产由 New 固定为 1s/4s 指数退避。
	retryCfg retry.Config
}

// New 按配置构造客户端。API key 从 cfg.APIKeyEnv（默认
// LANXIN_BOARD_LLM_KEY）读取；未设置时返回可用但禁用的客户端。
// 网络客户端构造失败（如 base_url 非法）才返回 error。
func New(cfg appconf.LLM) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultModel
	}
	keyEnv := strings.TrimSpace(cfg.APIKeyEnv)
	if keyEnv == "" {
		keyEnv = DefaultAPIKeyEnv
	}
	domains := cfg.AllowDomains
	if len(domains) == 0 {
		domains = []string{"kylinos.cn"}
	}
	key := strings.TrimSpace(os.Getenv(keyEnv))

	opts := []oekithttp.ClientOption{
		oekithttp.WithBaseURL(base),
		oekithttp.WithTimeout(requestTimeout),
		// 公司内网 LLM 网关解析为私网地址；只放行配置里的域名，不放开整个私网。
		oekithttp.WithSafeDial(urlguard.WithAllowDomains(domains...)),
	}
	if key != "" {
		opts = append(opts, oekithttp.WithHeader("Authorization", "Bearer "+key))
	}
	hz, err := oekithttp.NewClient("lanxin-llm", opts...)
	if err != nil {
		return nil, fmt.Errorf("llm: 初始化客户端失败: %w", err)
	}
	return &Client{
		model:  model,
		key:    key,
		budget: cfg.DailyCallBudget,
		hz:     hz,
		retryCfg: retry.Config{
			Attempts:    maxAttempts,
			Delay:       initialBackoff,
			MaxDelay:    maxBackoff,
			Exponential: true,
			JitterRatio: 0.2,
			Retryable:   retryhttp.Classifier(),
			DelayHint:   retryhttp.RetryAfterHint(),
		},
	}, nil
}

// Enabled 表示是否配置了 API key。空 key 时调用方必须走规则摘要。
func (c *Client) Enabled() bool { return c != nil && c.key != "" }

// Model 返回当前模型名（nil 客户端回退默认值）。
func (c *Client) Model() string {
	if c == nil || c.model == "" {
		return DefaultModel
	}
	return c.model
}

// DailyCallBudget 返回每日真实调用预算。0 表示不允许真实调用。
func (c *Client) DailyCallBudget() int {
	if c == nil {
		return 0
	}
	return c.budget
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Temperature float64       `json:"temperature"`
	MaxTokens   int           `json:"max_tokens"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// Digest 生成日报 markdown。in 会先经化名与截断处理（见 BuildPrompt），
// 原始会话名不会离开本机。
func (c *Client) Digest(ctx context.Context, in DigestInput) (string, error) {
	if !c.Enabled() {
		return "", ErrDisabled
	}
	prompt, err := BuildPrompt(in)
	if err != nil {
		return "", err
	}
	content, err := c.chat(ctx, prompt, digestTemperature, digestMaxTokens)
	if err != nil {
		return "", err
	}
	return parseDigestContent(content)
}

// Triage 对一批待回复条目做分诊。输入先经化名/截断；返回的结论只包含
// 合法枚举且 item_id 必须命中入参集合。空输入不发请求。
func (c *Client) Triage(ctx context.Context, in TriageInput) ([]TriageVerdict, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	if len(in.Items) == 0 {
		return []TriageVerdict{}, nil
	}
	prompt, err := BuildTriagePrompt(in)
	if err != nil {
		return nil, err
	}
	content, err := c.chat(ctx, prompt, triageTemperature, triageMaxTokens)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(in.Items))
	for _, it := range in.Items {
		allowed[it.ID] = struct{}{}
	}
	return parseTriageVerdicts(content, allowed)
}

// Suggest 为单条待回复消息生成 1-3 条建议回复。草稿只返回给调用方展示，
// 本方法不发送任何消息。
func (c *Client) Suggest(ctx context.Context, item TriageItem) ([]string, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	prompt, err := BuildSuggestPrompt(item)
	if err != nil {
		return nil, err
	}
	content, err := c.chat(ctx, prompt, suggestTemperature, suggestMaxTokens)
	if err != nil {
		return nil, err
	}
	return parseSuggestions(content)
}

// chat 执行一次 chat/completions 并返回首个 choice 的文本。请求/响应正文
// 不写日志；错误只保留状态码/分类（由 do 构造）。
func (c *Client) chat(ctx context.Context, prompt Prompt, temperature float64, maxTokens int) (string, error) {
	payload, err := json.Marshal(chatRequest{
		Model: c.Model(),
		Messages: []chatMessage{
			{Role: "system", Content: prompt.System},
			{Role: "user", Content: prompt.User},
		},
		Temperature: temperature,
		MaxTokens:   maxTokens,
	})
	if err != nil {
		return "", fmt.Errorf("llm: 序列化请求失败: %w", err)
	}
	body, err := c.do(ctx, payload)
	if err != nil {
		return "", fmt.Errorf("llm: 调用失败: %w", err)
	}

	var resp chatResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", ErrInvalidResponse
	}
	if len(resp.Choices) == 0 {
		return "", ErrEmptyResponse
	}
	content := strings.TrimSpace(resp.Choices[0].Message.Content)
	if content == "" {
		return "", ErrEmptyResponse
	}
	return content, nil
}

// do 执行一次 POST /chat/completions，内部按 429/5xx/超时重试。
// 每次尝试都新建请求对象；响应体只在成功路径交给调用方。
func (c *Client) do(ctx context.Context, payload []byte) ([]byte, error) {
	return retry.DoValue(ctx, c.retryCfg, func(int) ([]byte, error) {
		req := protocol.AcquireRequest()
		defer protocol.ReleaseRequest(req)
		resp := protocol.AcquireResponse()
		defer protocol.ReleaseResponse(resp)

		req.SetMethod(http.MethodPost)
		req.SetRequestURI("/chat/completions")
		req.Header.SetContentTypeBytes([]byte("application/json"))
		req.SetBody(payload)

		if err := c.hz.Hertz().Do(ctx, req, resp); err != nil {
			// Status 0 = 传输层失败（含超时）；Classifier 会重试。
			return nil, &retryhttp.HTTPError{Status: 0, Err: err}
		}
		status := resp.StatusCode()
		if status < 200 || status >= 300 {
			if d, ok := retryhttp.ParseRetryAfter(string(resp.Header.Peek("Retry-After")), time.Now()); ok {
				return nil, retryhttp.NewRetryAfterError(status, d, nil)
			}
			return nil, &retryhttp.HTTPError{Status: status}
		}
		return append([]byte(nil), resp.Body()...), nil
	})
}

// parseDigestContent 解码模型输出 {"markdown":"..."}，容忍围栏与前后散文。
func parseDigestContent(content string) (string, error) {
	raw := strings.TrimSpace(content)
	if obj := jsonrepair.ExtractObject(raw); obj != "" {
		raw = obj
	}
	var out struct {
		Markdown string `json:"markdown"`
	}
	if _, err := jsonrepair.UnmarshalLenient(raw, &out); err != nil {
		return "", ErrInvalidResponse
	}
	md := strings.TrimSpace(out.Markdown)
	if md == "" {
		return "", ErrInvalidResponse
	}
	return md, nil
}
