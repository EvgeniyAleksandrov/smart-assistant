package providerfactory

import (
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/kimicode"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/llmmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

type LLMConfig struct {
	Provider     string
	BaseURL      string
	APIKey       string
	Model        string
	OutputTokens int64
	Scenario     string
	ResultDelay  time.Duration
	RetryAfter   time.Duration
}

func NewLLM(config LLMConfig) (ports.LLMClient, error) {
	if config.Provider == "kimi_code" {
		return kimicode.New(kimicode.Config{
			BaseURL:      config.BaseURL,
			APIKey:       config.APIKey,
			Model:        config.Model,
			OutputTokens: config.OutputTokens,
		})
	}
	if config.Provider != "mock" {
		return nil, fmt.Errorf("unsupported LLM provider %q", config.Provider)
	}
	result := llmmock.Scenario{Result: ports.TextResult{
		Text:     "Краткая выжимка: релиз новой версии запланирован на 15 мая. Иван подготовит релизные заметки до 10 мая, Анна проведёт финальное тестирование 12 мая, а контрольный созвон состоится 13 мая.",
		Provider: config.Provider,
		Model:    config.Model,
	}, Answer: "Команда решила выпустить новую версию 15 мая. Иван подготовит релизные заметки до 10 мая, Анна проведёт финальное тестирование 12 мая; контрольный созвон назначен на 13 мая.", Delay: config.ResultDelay}
	scenarios := []llmmock.Scenario{result}
	switch config.Scenario {
	case "", "success":
	case "unavailable_once":
		scenarios = append([]llmmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: config.RetryAfter}}}, scenarios...)
	case "unavailable_twice":
		scenarios = append([]llmmock.Scenario{
			{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: config.RetryAfter}},
			{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: config.RetryAfter}},
		}, scenarios...)
	case "rate_limit_once":
		scenarios = append([]llmmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderRateLimited, RetryAfter: config.RetryAfter}}}, scenarios...)
	case "permanent":
		scenarios = []llmmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderPermanent}}}
	case "transient_always":
		scenarios = []llmmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderTransient, RetryAfter: config.RetryAfter}}}
	case "unavailable_always":
		scenarios = []llmmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: config.RetryAfter}}}
	case "misconfigured":
		scenarios = []llmmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderMisconfigured}}}
	case "timeout_once":
		scenarios = []llmmock.Scenario{{Delay: config.ResultDelay}, {Result: result.Result, Answer: result.Answer}}
	case "timeout_part":
		scenarios = []llmmock.Scenario{{Result: result.Result, Answer: result.Answer}, {Delay: config.ResultDelay}, {Result: result.Result, Answer: result.Answer}}
	default:
		return nil, fmt.Errorf("unsupported LLM scenario %q", config.Scenario)
	}
	return llmmock.New(scenarios...), nil
}
