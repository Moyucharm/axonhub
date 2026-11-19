package biz

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
)

// innerProvider unwraps the context provider that getAPIKeyProvider always
// returns, so a test can tell which strategy provider was selected.
func innerProvider(t *testing.T, ch *Channel) any {
	t.Helper()

	provider, err := getAPIKeyProvider(ch)
	require.NoError(t, err)

	wrapped, ok := provider.(*channelAPIKeyContextProvider)
	require.True(t, ok, "getAPIKeyProvider must wrap the selected provider")

	return wrapped.inner
}

func TestGetAPIKeyProvider_ExcludesAttemptedKeys(t *testing.T) {
	for _, strategy := range []string{"", objects.APIKeyStrategySticky, objects.APIKeyStrategyRandom,
		objects.APIKeyStrategyRoundRobin, objects.APIKeyStrategyRoundRobinSuccess,
		objects.APIKeyStrategyPriority, objects.APIKeyStrategyFixed} {
		for _, withTrace := range []bool{false, true} {
			t.Run(strategy+"/trace="+fmt.Sprint(withTrace), func(t *testing.T) {
				svc := &ChannelService{}
				ch := withStrategy(newKeyChannel(1, []string{"k1", "k2", "k3", "disabled"}, "disabled"), strategy, 2)
				ch.apiKeyState = svc.apiKeySelectionStateFor(ch)
				svc.publishAPIKeySelectionSnapshot(ch)
				provider, err := getAPIKeyProvider(ch)
				require.NoError(t, err)
				ctx := contexts.EnsureContainer(context.Background())
				if withTrace {
					ctx = contexts.WithTrace(ctx, &ent.Trace{TraceID: "retry-trace"})
				}
				seen := map[string]bool{}
				for range 3 {
					key := provider.Get(ctx)
					require.Contains(t, []string{"k1", "k2", "k3"}, key)
					require.False(t, seen[key], "must not authenticate with an attempted key")
					actual, ok := contexts.GetChannelAPIKey(ctx)
					require.True(t, ok)
					require.Equal(t, key, actual)
					seen[key] = true
					contexts.ExcludeChannelAPIKey(ctx, key)
				}
			})
		}
	}
}

// A multi-key channel that temporarily drops to a single selectable key must
// keep its configured policy: a static provider would lose the fixed cursor and
// the round-robin success counter, so a re-enabled key would take traffic back
// and successes reported in the meantime would be dropped.
func TestGetAPIKeyProvider_KeepsStrategyWhenOneKeyIsSelectable(t *testing.T) {
	t.Run("fixed keeps its provider when one of two keys is disabled", func(t *testing.T) {
		ch := withStrategy(newKeyChannel(1, []string{"k1", "k2"}, "k1"), objects.APIKeyStrategyFixed)
		require.Len(t, ch.cachedEnabledAPIKeys, 1, "precondition: exactly one key is selectable")

		_, ok := innerProvider(t, ch).(*FixedKeyProvider)
		require.True(t, ok, "the fixed provider must stay active so the cursor is not lost")
	})

	t.Run("round robin success keeps its provider when one of two keys is disabled", func(t *testing.T) {
		ch := withStrategy(newKeyChannel(1, []string{"k1", "k2"}, "k1"), objects.APIKeyStrategyRoundRobinSuccess)
		require.Len(t, ch.cachedEnabledAPIKeys, 1, "precondition: exactly one key is selectable")

		_, ok := innerProvider(t, ch).(*RoundRobinSuccessKeyProvider)
		require.True(t, ok, "the success counter must stay active so successes are not dropped")
	})

	t.Run("a single-key channel keeps the static provider", func(t *testing.T) {
		ch := withStrategy(newKeyChannel(1, []string{"k1"}), objects.APIKeyStrategyFixed)

		_, ok := innerProvider(t, ch).(*FixedKeyProvider)
		require.False(t, ok, "a channel that only has one key needs no stateful provider")
	})
}
