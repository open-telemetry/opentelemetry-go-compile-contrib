// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal Anthropic client for integration testing.
// This client is designed to be instrumented with the otelc compile-time tool.
package main

import (
	"context"
	"flag"
	"log"
	"log/slog"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

var (
	addr        = flag.String("addr", "http://localhost:8080", "The Anthropic API base URL")
	apiKey      = flag.String("api-key", "test-key", "The API key")
	model       = flag.String("model", "claude-sonnet-4-5", "The model to use")
	countTokens = flag.Bool("count-tokens", false, "Call Messages.CountTokens instead of Messages.New")
	stream      = flag.Bool("stream", false, "Call NewStreaming instead of New")
	beta        = flag.Bool("beta", false, "With -stream, use the Beta Messages API")
)

func main() {
	flag.Parse()

	client := anthropic.NewClient(
		option.WithBaseURL(*addr),
		option.WithAPIKey(*apiKey),
	)

	if *countTokens {
		count, err := client.Messages.CountTokens(context.Background(), anthropic.MessageCountTokensParams{
			Model: anthropic.Model(*model),
			Messages: []anthropic.MessageParam{
				anthropic.NewUserMessage(anthropic.NewTextBlock("Say hello in one word")),
			},
		})
		if err != nil {
			log.Fatalf("failed to count tokens: %v", err)
		}
		slog.Info("token count", "input_tokens", count.InputTokens)
		return
	}

	if *stream {
		if err := streamMessage(context.Background(), client); err != nil {
			log.Fatalf("failed to stream message: %v", err)
		}
		return
	}

	message, err := client.Messages.New(context.Background(), anthropic.MessageNewParams{
		Model:     anthropic.Model(*model),
		MaxTokens: 1024,
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock("Say hello in one word")),
		},
	})
	if err != nil {
		log.Fatalf("failed to create message: %v", err)
	}

	for _, block := range message.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			slog.Info("response", "content", text.Text)
		}
	}
}

func streamMessage(ctx context.Context, client anthropic.Client) error {
	if *beta {
		events := client.Beta.Messages.NewStreaming(ctx, anthropic.BetaMessageNewParams{
			Model:     anthropic.Model(*model),
			MaxTokens: 1024,
			// NewBetaUserMessage does not exist in v1.0.0, the oldest version tested.
			Messages: []anthropic.BetaMessageParam{{
				Role:    anthropic.BetaMessageParamRoleUser,
				Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("Say hello in one word")},
			}},
		})
		defer events.Close()
		for events.Next() {
			slog.Info("event", "type", events.Current().Type)
		}
		return events.Err()
	}

	events := client.Messages.NewStreaming(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(*model),
		MaxTokens: 1024,
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock("Say hello in one word")),
		},
	})
	defer events.Close()
	for events.Next() {
		slog.Info("event", "type", events.Current().Type)
	}
	return events.Err()
}
