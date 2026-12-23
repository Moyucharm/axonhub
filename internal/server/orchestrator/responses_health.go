package orchestrator

import (
	"context"

	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type responsesHealthMiddleware struct{ pipeline.Middleware }

func withoutResponsesRecoveryPenalty(m pipeline.Middleware) pipeline.Middleware {
	return &responsesHealthMiddleware{Middleware: m}
}

type probeLeaseReleaser interface {
	releaseProbeLease()
}

func (m *responsesHealthMiddleware) OnOutboundRawError(ctx context.Context, err error) {
	if shared.IsResponsesRecoveryError(err) {
		if releaser, ok := m.Middleware.(probeLeaseReleaser); ok {
			releaser.releaseProbeLease()
		}
		return
	}
	m.Middleware.OnOutboundRawError(ctx, err)
}
