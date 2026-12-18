package kimicode

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/shared"
)

const defaultOutputTokens int64 = 4096

type Config struct {
	BaseURL      string
	APIKey       string
	Model        string
	OutputTokens int64
	HTTPClient   *http.Client
}

type Client struct {
	client       openai.Client
	model        string
	outputTokens param.Opt[int64]
}

func New(config Config) (*Client, error) {
	endpoint, err := url.ParseRequestURI(config.BaseURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return nil, fmt.Errorf("invalid Kimi Code base URL")
	}
	if strings.TrimSpace(config.APIKey) == "" {
		return nil, fmt.Errorf("Kimi Code API key is required")
	}
	if config.Model == "" {
		return nil, fmt.Errorf("Kimi Code model is required")
	}
	if config.OutputTokens == 0 {
		config.OutputTokens = defaultOutputTokens
	}
	if config.OutputTokens < 0 {
		return nil, fmt.Errorf("Kimi Code output token limit must be positive")
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	client := openai.NewClient(
		option.WithBaseURL(config.BaseURL),
		option.WithAPIKey(config.APIKey),
		option.WithMaxRetries(0),
		option.WithHTTPClient(withErrorBodyLimit(httpClient, 64<<10)),
	)
	return &Client{client: client, model: config.Model, outputTokens: param.NewOpt(config.OutputTokens)}, nil
}

func (c *Client) Summarize(ctx context.Context, transcript string) (ports.TextResult, error) {
	return c.complete(ctx,
		"Составь свободную краткую выжимку встречи на русском языке. Передай только итоговый текст без reasoning и служебных полей.",
		transcript,
	)
}

func (c *Client) Answer(ctx context.Context, question, meetingContext string) (string, error) {
	result, err := c.complete(ctx,
		"Ответь на вопрос только по переданному контексту встречи. Если ответа в контексте нет, прямо сообщи об этом. Верни только итоговый текст без reasoning и служебных полей.",
		"Вопрос:\n"+question+"\n\nКонтекст встречи:\n"+meetingContext,
	)
	return result.Text, err
}

func (c *Client) complete(ctx context.Context, systemPrompt, userPrompt string) (ports.TextResult, error) {
	completion, err := c.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: shared.ChatModel(c.model),
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(systemPrompt),
			openai.UserMessage(userPrompt),
		},
		MaxTokens: c.outputTokens,
	})
	if err != nil {
		return ports.TextResult{}, classifyError(err)
	}
	if completion == nil || len(completion.Choices) == 0 || completion.Choices[0].Message.Content == "" {
		return ports.TextResult{}, &ports.ProviderError{Kind: ports.ProviderPermanent, Provider: ports.ProviderKimiCode}
	}
	return ports.TextResult{
		Text:     completion.Choices[0].Message.Content,
		Provider: ports.ProviderKimiCode,
		Model:    c.model,
	}, nil
}

var _ ports.LLMClient = (*Client)(nil)
