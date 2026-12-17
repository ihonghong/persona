package outboundcomposeadapt

import (
	"context"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/outboundcompose"
)

type aiCompleter struct {
	modelFn func(context.Context) *ai.Client
}

func newAICompleter(modelFn func(context.Context) *ai.Client) outboundcompose.Completer {
	return aiCompleter{modelFn: modelFn}
}

func (a aiCompleter) Complete(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
	if a.modelFn == nil {
		return outboundcompose.CompletionResponse{}, outboundcompose.ErrModelUnconfigured
	}
	client := a.modelFn(ctx)
	if client == nil {
		return outboundcompose.CompletionResponse{}, outboundcompose.ErrModelUnconfigured
	}
	temp := req.Temperature()
	reply, err := client.Chat(ctx, ai.Request{
		System:          req.System(),
		Messages:        []ai.Message{{Role: ai.RoleUser, Content: req.User()}},
		MaxTokens:       req.MaxTokens(),
		Temperature:     &temp,
		DisableThinking: req.DisableThinking(),
		BoundOutput:     true,
	})
	if err != nil {
		if ai.IsNotConfigured(err) {
			return outboundcompose.CompletionResponse{}, outboundcompose.ErrModelUnconfigured
		}
		return outboundcompose.CompletionResponse{}, err
	}
	return outboundcompose.NewCompletionResponse(
		reply.Text,
		reply.Model,
		reply.Usage.InputTokens,
		reply.Usage.OutputTokens,
	), nil
}
