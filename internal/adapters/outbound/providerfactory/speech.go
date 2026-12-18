package providerfactory

import (
	"fmt"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/speechmock"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/whispercpp"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

type SpeechConfig struct {
	Provider    string
	BaseURL     string
	Model       string
	Language    string
	Scenario    string
	ResultDelay time.Duration
	RetryAfter  time.Duration
}

func NewSpeech(config SpeechConfig) (ports.SpeechClient, error) {
	if config.Provider == "whispercpp" {
		return whispercpp.New(whispercpp.Config{BaseURL: config.BaseURL, Model: config.Model, Language: config.Language})
	}
	if config.Provider != "mock" {
		return nil, fmt.Errorf("unsupported speech provider %q", config.Provider)
	}
	result := speechmock.Scenario{Result: ports.TextResult{
		Text:     "Анна: на демонстрационной встрече команда решила выпустить новую версию продукта 15 мая. Борис: Иван подготовит релизные заметки до 10 мая, а Анна проведёт финальное тестирование 12 мая. Команда договорилась проверить готовность на контрольном созвоне 13 мая.",
		Language: "ru",
		Provider: config.Provider,
		Model:    config.Model,
	}, Delay: config.ResultDelay}
	scenarios := []speechmock.Scenario{result}
	switch config.Scenario {
	case "", "success":
	case "rate_limit_once":
		scenarios = append([]speechmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderRateLimited, RetryAfter: config.RetryAfter}}}, scenarios...)
	case "unavailable_once":
		scenarios = append([]speechmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: config.RetryAfter}}}, scenarios...)
	case "permanent":
		scenarios = []speechmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderPermanent}}}
	case "transient_always":
		scenarios = []speechmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderTransient, RetryAfter: config.RetryAfter}}}
	case "unavailable_always":
		scenarios = []speechmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderUnavailable, RetryAfter: config.RetryAfter}}}
	case "misconfigured":
		scenarios = []speechmock.Scenario{{Err: &ports.ProviderError{Kind: ports.ProviderMisconfigured}}}
	case "timeout_once":
		scenarios = []speechmock.Scenario{{Delay: config.ResultDelay}, {Result: result.Result}}
	default:
		return nil, fmt.Errorf("unsupported speech scenario %q", config.Scenario)
	}
	return speechmock.New(scenarios...), nil
}
