package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

type staticCandidateSelector struct {
	candidates []*ChannelModelsCandidate
}

func (s staticCandidateSelector) Select(context.Context, *llm.Request) ([]*ChannelModelsCandidate, error) {
	return s.candidates, nil
}

func TestChannelCooldownFilterSelector_ExcludesActiveCooldownInProduction(t *testing.T) {
	until := time.Now().Add(30 * time.Minute)
	cooling := &biz.Channel{Channel: &ent.Channel{ID: 1, CooldownUntil: &until}}
	available := &biz.Channel{Channel: &ent.Channel{ID: 2}}
	selector := WithChannelCooldownFilterSelector(staticCandidateSelector{candidates: []*ChannelModelsCandidate{
		{Channel: cooling},
		{Channel: available},
	}})

	candidates, err := selector.Select(context.Background(), &llm.Request{Model: "gpt-4"})
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, 2, candidates[0].Channel.ID)
}

func TestChannelCooldownFilterSelector_BypassesCooldownForTests(t *testing.T) {
	until := time.Now().Add(30 * time.Minute)
	cooling := &biz.Channel{Channel: &ent.Channel{ID: 1, CooldownUntil: &until}}
	selector := WithChannelCooldownFilterSelector(staticCandidateSelector{candidates: []*ChannelModelsCandidate{{Channel: cooling}}})
	ctx := contexts.WithSource(context.Background(), request.SourceTest)

	candidates, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, 1, candidates[0].Channel.ID)
}

func TestQuotaFallbackDoesNotReintroduceCoolingChannels(t *testing.T) {
	for _, balanced := range []bool{false, true} {
		t.Run(map[bool]string{false: "quota selector", true: "load balanced"}[balanced], func(t *testing.T) {
			until := time.Now().Add(time.Hour)
			cooling := quotaRoutingCandidate(1, "")
			cooling.Channel.CooldownUntil = &until
			wrapped := WithChannelCooldownFilterSelector(staticCandidateSelector{candidates: []*ChannelModelsCandidate{
				cooling, quotaRoutingCandidate(2, ""), quotaRoutingCandidate(3, ""),
			}})
			gate := NewQuotaRoutingGate(&mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
				1: quotaStickyOnlyStatus(), 2: quotaRoutingStatus("available"), 3: quotaStickyOnlyStatus(),
			}}, biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeBackpressure})
			var selector CandidateSelector = WithQuotaRoutingSelector(wrapped, gate)
			if balanced {
				selector = WithRoutingPolicyLoadBalancedSelector(wrapped, nil,
					&biz.RetryPolicy{Enabled: true, MaxChannelRetries: 2}, nil, nil, nil, gate)
			}
			candidates, err := selector.Select(context.Background(), &llm.Request{Model: "gpt-4"})
			require.NoError(t, err)
			require.Equal(t, []int{2, 3}, quotaRoutingIDs(candidates), "healthy channel first, non-cooling pressured channel last")
		})
	}
}
