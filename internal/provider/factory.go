package provider

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
)

// EnvConfig 汇总四大协议的环境变量配置，便于 CLI 启动与 /model 热切换。
type EnvConfig struct {
	OpenAIChatBaseURL      string
	OpenAIChatAPIKey       string
	OpenAIChatModel        string
	OpenAIResponsesBaseURL string
	OpenAIResponsesAPIKey  string
	OpenAIResponsesModel   string
	AnthropicBaseURL       string
	AnthropicAPIKey        string
	AnthropicModel         string
	GeminiBaseURL          string
	GeminiAPIKey           string
	GeminiModel            string
}

// LoadEnvFile 从简单的 KEY=VALUE 格式 .env 文件加载配置（不覆盖进程已显式设置的环境变量）。
func LoadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
	return scanner.Err()
}

// ReadEnvConfig 从当前进程环境变量读取四大协议配置。
func ReadEnvConfig() EnvConfig {
	return EnvConfig{
		OpenAIChatBaseURL:      os.Getenv("OPENAI_CHAT_BASE_URL"),
		OpenAIChatAPIKey:       os.Getenv("OPENAI_CHAT_API_KEY"),
		OpenAIChatModel:        os.Getenv("OPENAI_CHAT_MODEL"),
		OpenAIResponsesBaseURL: os.Getenv("OPENAI_RESPONSES_BASE_URL"),
		OpenAIResponsesAPIKey:  os.Getenv("OPENAI_RESPONSES_API_KEY"),
		OpenAIResponsesModel:   os.Getenv("OPENAI_RESPONSES_MODEL"),
		AnthropicBaseURL:       os.Getenv("ANTHROPIC_BASE_URL"),
		AnthropicAPIKey:        os.Getenv("ANTHROPIC_API_KEY"),
		AnthropicModel:         os.Getenv("ANTHROPIC_MODEL"),
		GeminiBaseURL:          os.Getenv("GEMINI_BASE_URL"),
		GeminiAPIKey:           os.Getenv("GEMINI_API_KEY"),
		GeminiModel:            os.Getenv("GEMINI_MODEL"),
	}
}

// DefaultModel is shared by provider construction and the interactive picker.
func (env EnvConfig) DefaultModel(kind string) string {
	switch kind {
	case "chat", "openai_chat":
		return firstNonEmpty(env.OpenAIChatModel, "deepseek-chat")
	case "responses", "response", "openai_responses":
		return firstNonEmpty(env.OpenAIResponsesModel, "gpt-4.1")
	case "claude", "anthropic":
		return firstNonEmpty(env.AnthropicModel, "claude-sonnet-4-5")
	case "gemini":
		return firstNonEmpty(env.GeminiModel, "gemini-2.5-flash")
	}
	return ""
}

// NewFromSpec accepts a protocol name with an optional model override.
func NewFromSpec(ctx context.Context, spec string, env EnvConfig) (Provider, error) {
	kind, modelOverride, _ := strings.Cut(strings.TrimSpace(spec), ":")
	kind = strings.ToLower(strings.TrimSpace(kind))
	model := firstNonEmpty(modelOverride, env.DefaultModel(kind))

	switch kind {
	case "chat", "openai_chat":
		return NewOpenAIChatProvider(OpenAIChatConfig{
			APIKey:  env.OpenAIChatAPIKey,
			BaseURL: env.OpenAIChatBaseURL,
			Model:   model,
		})
	case "responses", "response", "openai_responses":
		// Match an explicitly configured shared gateway as a URL/key pair.
		base, key := env.OpenAIResponsesBaseURL, env.OpenAIResponsesAPIKey
		if env.ResponsesViaChat(model) {
			base, key = env.OpenAIChatBaseURL, env.OpenAIChatAPIKey
		}
		return NewOpenAIResponsesProvider(OpenAIResponsesConfig{
			APIKey:  key,
			BaseURL: base,
			Model:   model,
		})
	case "claude", "anthropic":
		// 如果使用自定义中转 BaseURL（如 llmapi.devart.ai），默认使用 Bearer AuthToken；官方直连使用 x-api-key
		useAuthToken := strings.TrimSpace(env.AnthropicBaseURL) != "" &&
			!strings.Contains(env.AnthropicBaseURL, "api.anthropic.com")
		return NewAnthropicProvider(AnthropicConfig{
			APIKey:       env.AnthropicAPIKey,
			BaseURL:      env.AnthropicBaseURL,
			Model:        model,
			UseAuthToken: useAuthToken,
		})
	case "gemini":
		return NewGeminiProvider(ctx, GeminiConfig{
			APIKey:  env.GeminiAPIKey,
			BaseURL: env.GeminiBaseURL,
			Model:   model,
		})
	default:
		return nil, fmt.Errorf("unknown provider %q (supported: chat, responses, claude, gemini)", kind)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// A model explicitly configured on the chat gateway can also be requested
// via Responses. A dedicated Responses mapping always takes precedence.
func (env EnvConfig) ResponsesViaChat(model string) bool {
	return model != "" && env.OpenAIResponsesModel != model && env.OpenAIChatModel == model && env.OpenAIChatBaseURL != ""
}

func (env EnvConfig) PolicyKey(name, model string) string {
	switch name {
	case "openai_chat":
		return "OPENAI_CHAT_API_KEY"
	case "openai_responses":
		if env.ResponsesViaChat(model) {
			return "OPENAI_CHAT_API_KEY"
		}
		return "OPENAI_RESPONSES_API_KEY"
	case "anthropic":
		return "ANTHROPIC_API_KEY"
	case "gemini":
		return "GEMINI_API_KEY"
	}
	return ""
}
