// 职责: 在不改写渠道长期选取状态的前提下，为请求重试选择未尝试的 Key。
// 关联文件:
//
//	internal/server/biz/channel_apikey_provider.go
//	internal/server/biz/channel_apikey_strategies.go
//	internal/server/orchestrator/outbound.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	只读取当前渠道快照，不借用共享状态中的新快照凭证。
//	编排层必须在转换请求前检查候选耗尽，不能将防御性空结果作为凭证发送。
package biz

import (
	"context"
	"math/rand/v2"
	"slices"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/objects"
)

// HasUntriedAPIKey reports whether this snapshot can authenticate another pool
// attempt. Exclusions belong to the current request's candidate, not the pool.
// Explicit key tests bypass selection and must keep testing that key.
func (ch *Channel) HasUntriedAPIKey(ctx context.Context) bool {
	if ch.apiKeyOverride != "" {
		return true
	}
	for _, key := range ch.Credentials.GetEnabledCredentialRefs(ch.DisabledAPIKeys) {
		if !contexts.IsChannelAPIKeyExcluded(ctx, key) {
			return true
		}
	}
	return false
}

// retryAPIKey substitutes a request-local alternative for an excluded normal
// selection. It never calls Get again or writes the sticky/fixed/success cursor.
func (ch *Channel) retryAPIKey(ctx context.Context, preferred string) string {
	enabled := ch.cachedEnabledAPIKeys
	available := make([]string, 0, len(enabled))
	for _, key := range enabled {
		if !contexts.IsChannelAPIKeyExcluded(ctx, key) {
			available = append(available, key)
		}
	}
	if len(available) == 0 {
		// The orchestrator stops before transformation when the pool is exhausted.
		// Never defensively fall back to an already attempted credential.
		return ""
	}

	switch channelAPIKeyStrategy(ch) {
	case objects.APIKeyStrategyPriority:
		return available[0]
	case objects.APIKeyStrategyFixed, objects.APIKeyStrategyRoundRobin, objects.APIKeyStrategyRoundRobinSuccess:
		start := slices.Index(enabled, preferred)
		for step := 1; step <= len(enabled); step++ {
			key := enabled[(start+step)%len(enabled)]
			if !contexts.IsChannelAPIKeyExcluded(ctx, key) {
				return key
			}
		}
	case objects.APIKeyStrategyRandom:
		//nolint:gosec // Scheduling, not cryptographic randomness.
		return available[rand.IntN(len(available))]
	default:
		if trace, ok := contexts.GetTrace(ctx); ok && trace != nil {
			return rendezvousSelect(available, trace.TraceID)
		}
	}

	//nolint:gosec // Match sticky's no-trace random selection.
	return available[rand.IntN(len(available))]
}
