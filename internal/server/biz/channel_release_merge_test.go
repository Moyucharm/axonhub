package biz

import (
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
)

func TestReleaseSettingsPatchPreservesSelfHostedChannelState(t *testing.T) {
	svc, client := setupTestChannelService(t)
	defer client.Close()
	ctx := channelAutoPriceTestContext(client)
	created, err := svc.CreateChannel(ctx, ent.CreateChannelInput{
		Type:            channel.TypeOpenaiResponses,
		Name:            "release-pool-simulation",
		BaseURL:         lo.ToPtr("https://relay.example.com/v1"),
		Credentials:     objects.ChannelCredentials{Mode: objects.APIKeyModePool, APIKeys: []string{"key-a", "key-b"}},
		SupportedModels: []string{"gpt-test"},
		Policies: &objects.ChannelPolicies{ChannelAutoDisable: &objects.ChannelAutoDisablePolicy{
			Mode: AutoDisableModeAny, Times: 3, Action: "cooldown", CooldownDurationMinutes: 10,
		}},
		Settings: &objects.ChannelSettings{
			APIKeyPool:      &objects.APIKeyPoolSettings{RetryCount: lo.ToPtr(3)},
			CodexSimulation: &objects.CodexSimulationSettings{Enabled: true},
			RateLimit:       &objects.ChannelRateLimit{RPM: lo.ToPtr(int64(60))},
		},
	})
	require.NoError(t, err)

	credentials := created.Credentials
	credentials.APIKeyStates[0].FailureCount = 2
	cooldown := time.Now().Add(time.Hour).Truncate(time.Second)
	created = client.Channel.UpdateOneID(created.ID).SetCredentials(credentials).SetCooldownUntil(cooldown).SaveX(ctx)

	updated, err := svc.UpdateChannelSettings(ctx, created.ID, &UpdateChannelSettingsInput{
		MaxSingleChannelRetries: lo.ToPtr(7),
		ResponseTimeout: &objects.ChannelResponseTimeoutSettings{
			Mode: objects.ChannelResponseTimeoutModeCustom, StreamFirstEventTimeoutSeconds: lo.ToPtr(20),
		},
		APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyRoundRobin),
	})
	require.NoError(t, err)
	require.Equal(t, created.Credentials, updated.Credentials)
	require.Equal(t, created.Policies, updated.Policies)
	require.True(t, updated.CooldownUntil.Equal(cooldown))
	require.Equal(t, created.Settings.APIKeyPool, updated.Settings.APIKeyPool)
	require.Equal(t, created.Settings.CodexSimulation, updated.Settings.CodexSimulation)
	require.Equal(t, created.Settings.RateLimit, updated.Settings.RateLimit)
	require.Equal(t, 7, *updated.Settings.MaxSingleChannelRetries)
	require.Equal(t, 20, *updated.Settings.ResponseTimeout.StreamFirstEventTimeoutSeconds)

	updated, err = svc.UpdateChannelSettings(ctx, created.ID, &UpdateChannelSettingsInput{
		APIKeyPool: &objects.APIKeyPoolSettings{RetryCount: lo.ToPtr(2)},
	})
	require.NoError(t, err)
	require.Equal(t, 2, *updated.Settings.APIKeyPool.RetryCount)
	require.Equal(t, created.Settings.CodexSimulation, updated.Settings.CodexSimulation)
	require.Equal(t, 7, *updated.Settings.MaxSingleChannelRetries)
	require.Equal(t, created.Credentials, updated.Credentials)
}

func TestReleaseVertexKeyMutationPreservesProjectBindings(t *testing.T) {
	svc, client := setupTestChannelService(t)
	defer client.Close()
	ctx := channelAutoPriceTestContext(client)
	bindings := []objects.VertexAPIKey{
		{APIKey: "vertex-a", ProjectID: "project-alpha", Region: "global"},
		{APIKey: "vertex-b", ProjectID: "project-beta", Region: "us-central1"},
	}
	created, err := svc.CreateChannel(ctx, ent.CreateChannelInput{
		Type:            channel.TypeGeminiVertex,
		Name:            "release-vertex-bindings",
		BaseURL:         lo.ToPtr("https://aiplatform.googleapis.com/v1"),
		Credentials:     objects.ChannelCredentials{Mode: objects.APIKeyModePool, VertexAPIKeys: bindings},
		SupportedModels: []string{"gemini-test"},
	})
	require.NoError(t, err)
	require.Empty(t, created.Credentials.APIKeys, "typed credentials must not be flattened")
	require.Equal(t, bindings, created.Credentials.VertexAPIKeys)
	created, err = svc.UpdateChannelStatus(ctx, created.ID, channel.StatusEnabled)
	require.NoError(t, err)

	_, err = svc.ImportChannelAPIKeys(ctx, created.ID, "unbound-key")
	require.ErrorContains(t, err, "project and region bindings")
	require.Equal(t, bindings, client.Channel.GetX(ctx, created.ID).Credentials.VertexAPIKeys)

	require.NoError(t, svc.DisableSelectedAPIKeys(ctx, created.ID, []string{"vertex-a", "vertex-b"}))
	result, err := svc.RemoveChannelAPIKeys(ctx, created.ID, []string{"vertex-a", "vertex-b"})
	require.NoError(t, err)
	require.Equal(t, "ONE_KEY_PRESERVED", result.Message)
	updated := client.Channel.GetX(ctx, created.ID)
	require.Equal(t, bindings[:1], updated.Credentials.VertexAPIKeys)
	require.Empty(t, updated.Credentials.APIKeys)
	require.Empty(t, updated.DisabledAPIKeys)
	require.Equal(t, channel.StatusEnabled, updated.Status)
}

func TestRC5KeyPoolFailureRuleTakesOverQuotaDisable(t *testing.T) {
	env := setupQuotaKeyTestEnv(t)
	ch := env.createOpenCodeChannel(t, quotaTestKeyA, quotaTestKeyB)

	// Poll 1: key A is parked by proactive quota exhaustion.
	env.server.usage(quotaTestKeyA, 100, 20, 20)
	env.server.usage(quotaTestKeyB, 10, 20, 20)
	env.poll(t)
	require.Equal(t, []string{quotaTestKeyA}, quotaOwnedKeys(env.reload(t, ch.ID)))

	// An in-flight request failure hits self-hosted recordAPIKeyFailure threshold on key A:
	// ownership must transfer away from quota so a subsequent quota reset cannot re-enable it.
	count, acted, err := env.channels.recordAPIKeyFailure(
		env.ctx,
		ch.ID,
		quotaTestKeyA,
		401,
		"invalid key",
		apiKeyFailurePolicy{
			Key:       "rule:401",
			Threshold: 1,
			Reason:    "HTTP 401 rule",
		},
	)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.True(t, acted)

	afterRule := env.reload(t, ch.ID)
	require.Empty(t, quotaOwnedKeys(afterRule), "error rule must take over quota ownership")
	require.Len(t, afterRule.DisabledAPIKeys, 1)
	require.False(t, afterRule.DisabledAPIKeys[0].QuotaDisabled)
	require.Equal(t, 1, afterRule.DisabledAPIKeys[0].FailureCount)

	// Poll 2: upstream reports key A recovered, but key A must stay disabled under rule ownership.
	env.server.usage(quotaTestKeyA, 0, 0, 0)
	env.server.usage(quotaTestKeyB, 15, 20, 20)
	env.poll(t)

	afterRecovery := env.reload(t, ch.ID)
	require.Equal(t, []string{quotaTestKeyB}, enabledKeysOf(afterRecovery))
	require.Len(t, afterRecovery.DisabledAPIKeys, 1)
	require.Equal(t, quotaTestKeyA, afterRecovery.DisabledAPIKeys[0].Key)
	require.False(t, afterRecovery.DisabledAPIKeys[0].QuotaDisabled)
}

func TestRC5ScheduledDisableClearsSelfHostedCooldownAndResistsAllKeysTakeover(t *testing.T) {
	svc, client := setupTestChannelService(t)
	defer client.Close()
	ctx := channelAutoPriceTestContext(client)

	created, err := svc.CreateChannel(ctx, ent.CreateChannelInput{
		Type:            channel.TypeOpenai,
		Name:            "rc5-scheduled-cooldown",
		BaseURL:         lo.ToPtr("https://relay.example.com/v1"),
		Credentials:     objects.ChannelCredentials{Mode: objects.APIKeyModePool, APIKeys: []string{"key-1", "key-2"}},
		SupportedModels: []string{"gpt-test"},
		Policies: &objects.ChannelPolicies{
			ScheduledDisable: &objects.ChannelScheduledDisable{
				DisableCron:  "0 2 * * *",
				ReenableMode: "opposite",
			},
		},
	})
	require.NoError(t, err)

	cooldownUntil := time.Date(2026, 12, 4, 2, 30, 0, 0, time.UTC)
	created = client.Channel.UpdateOneID(created.ID).
		SetStatus(channel.StatusEnabled).
		SetCooldownUntil(cooldownUntil).
		SaveX(ctx)

	// Disable sweep fires at 02:00 UTC: channel enters scheduled downtime and drops stale cooldown.
	disableTick := time.Date(2026, 12, 4, 2, 0, 15, 0, time.UTC)
	changed, err := svc.sweepChannelScheduledDisable(ctx, created.ID, disableTick)
	require.NoError(t, err)
	require.True(t, changed)

	duringDowntime := client.Channel.GetX(ctx, created.ID)
	require.Equal(t, channel.StatusDisabled, duringDowntime.Status)
	require.Nil(t, duringDowntime.CooldownUntil, "scheduled disable must clear stale cooldown timestamp")
	require.NotNil(t, duringDowntime.AutoDisableExpiresAt)
	plannedExpiry := *duringDowntime.AutoDisableExpiresAt

	// Disabling every key in the pool during planned downtime must not overwrite the schedule's marker/expiry.
	require.NoError(t, svc.DisableSelectedAPIKeys(ctx, created.ID, []string{"key-1", "key-2"}))
	afterKeyDisable := client.Channel.GetX(ctx, created.ID)
	require.Equal(t, scheduledDisableReason, *afterKeyDisable.ErrorMessage)
	require.NotNil(t, afterKeyDisable.AutoDisableExpiresAt)
	require.True(t, plannedExpiry.Equal(*afterKeyDisable.AutoDisableExpiresAt))

	// Re-enable one key and advance past the opposite-mode expiry (03:00 UTC): channel re-enables cleanly.
	require.NoError(t, svc.EnableAPIKey(ctx, created.ID, "key-1"))
	reenableTick := plannedExpiry.Add(time.Minute)
	changed, err = svc.sweepChannelScheduledDisable(ctx, created.ID, reenableTick)
	require.NoError(t, err)
	require.True(t, changed)

	recovered := client.Channel.GetX(ctx, created.ID)
	require.Equal(t, channel.StatusEnabled, recovered.Status)
	require.Nil(t, recovered.ErrorMessage)
	require.Nil(t, recovered.AutoDisabledAt)
	require.Nil(t, recovered.AutoDisableExpiresAt)
	require.Nil(t, recovered.CooldownUntil)
}

func TestRC6RealtimeAndPoolSettingsRoundTrip(t *testing.T) {
	base := &objects.ChannelSettings{
		APIKeyPool:              &objects.APIKeyPoolSettings{RetryCount: lo.ToPtr(4)},
		CodexSimulation:         &objects.CodexSimulationSettings{Enabled: true},
		MaxSingleChannelRetries: lo.ToPtr(2),
		ResponseTimeout:         &objects.ChannelResponseTimeoutSettings{Mode: objects.ChannelResponseTimeoutModeCustom, StreamFirstEventTimeoutSeconds: lo.ToPtr(15)},
	}
	realtime := &objects.ChannelRealtimeConfig{Enabled: true, Protocol: "openai/realtime-ws", BaseURL: "wss://example.invalid", Path: "/v1/realtime"}
	added := (&UpdateChannelSettingsInput{Realtime: realtime, PreferResponsesWebSocket: lo.ToPtr(true)}).Apply(base)
	require.Equal(t, base.APIKeyPool, added.APIKeyPool)
	require.Equal(t, base.CodexSimulation, added.CodexSimulation)
	require.Equal(t, base.MaxSingleChannelRetries, added.MaxSingleChannelRetries)
	require.Equal(t, base.ResponseTimeout, added.ResponseTimeout)
	require.Nil(t, base.Realtime)
	patched := (&UpdateChannelSettingsInput{APIKeyPool: &objects.APIKeyPoolSettings{RetryCount: lo.ToPtr(3)}}).Apply(&added)
	require.Equal(t, realtime, patched.Realtime)
	require.True(t, patched.PreferResponsesWebSocket)
	require.Equal(t, 3, *patched.APIKeyPool.RetryCount)
}

func TestRC6MixedVertexPoolPreservesRefsAndExcludesFailedCredentials(t *testing.T) {
	account := syntheticVertexAccount(t, "mixed-pool")
	ref := account.CredentialRef()
	require.NotEmpty(t, ref)
	creds := objects.ChannelCredentials{
		VertexAPIKeys:         []objects.VertexAPIKey{{APIKey: "key-1", ProjectID: "mock-project", Region: "global"}},
		VertexServiceAccounts: []objects.GCPCredential{account},
		APIKeyStates:          []objects.ChannelAPIKeyState{{Key: ref, FailureCount: 2}},
	}
	require.NoError(t, NormalizeChannelCredentials(&creds))
	require.True(t, creds.IsAPIKeyPool())
	require.Equal(t, []string{"key-1"}, creds.GetAllAPIKeys())
	require.Empty(t, creds.APIKeys)
	require.Len(t, creds.APIKeyStates, 2)
	require.Equal(t, ref, creds.APIKeyStates[1].Key)
	require.Equal(t, 2, creds.APIKeyStates[1].FailureCount)
	ch := withStrategy(buildChannel(&ent.Channel{ID: 1, Type: channel.TypeGeminiVertex, Credentials: creds}, nil), objects.APIKeyStrategyPriority)
	provider, err := getAPIKeyProvider(ch)
	require.NoError(t, err)
	ctx := contexts.EnsureContainer(t.Context())
	require.Equal(t, "key-1", provider.Get(ctx))
	contexts.ExcludeChannelAPIKey(ctx, "key-1")
	require.True(t, ch.HasUntriedAPIKey(ctx))
	require.Equal(t, ref, provider.Get(ctx))
	contexts.ExcludeChannelAPIKey(ctx, ref)
	require.False(t, ch.HasUntriedAPIKey(ctx))
	require.Empty(t, provider.Get(ctx))
}
