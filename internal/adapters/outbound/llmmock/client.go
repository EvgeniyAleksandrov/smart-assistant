package llmmock

import (
	"context"
	"sync"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/ports"
)

type Scenario struct {
	Result ports.TextResult
	Answer string
	Delay  time.Duration
	Err    error
}

type Client struct {
	mu        sync.Mutex
	scenarios []Scenario
	calls     int
}

func New(scenarios ...Scenario) *Client {
	return &Client{scenarios: scenarios}
}

func (c *Client) Summarize(ctx context.Context, _ string) (ports.TextResult, error) {
	scenario := c.next()
	if scenario.Delay > 0 {
		timer := time.NewTimer(scenario.Delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ports.TextResult{}, ctx.Err()
		case <-timer.C:
		}
	}
	if scenario.Err != nil {
		return ports.TextResult{}, scenario.Err
	}
	if scenario.Result.Provider == "" {
		scenario.Result.Provider = "mock-llm"
	}
	if scenario.Result.Model == "" {
		scenario.Result.Model = "mock-llm-v1"
	}
	return scenario.Result, nil
}

func (c *Client) Calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *Client) next() Scenario {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if len(c.scenarios) == 0 {
		return Scenario{}
	}
	scenario := c.scenarios[0]
	if len(c.scenarios) > 1 {
		c.scenarios = c.scenarios[1:]
	}
	return scenario
}

var _ ports.LLMClient = (*Client)(nil)

func (c *Client) Answer(ctx context.Context, _, _ string) (string, error) {
	scenario := c.next()
	if scenario.Delay > 0 {
		timer := time.NewTimer(scenario.Delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	if scenario.Err != nil {
		return "", scenario.Err
	}
	if scenario.Answer != "" {
		return scenario.Answer, nil
	}
	return scenario.Result.Text, nil
}
