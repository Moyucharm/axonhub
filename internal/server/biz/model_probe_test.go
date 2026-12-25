// 职责: 验证模型可用性被动聚合、多渠道合并、两级路由归因、权限策略、驱动兼容、跨窗口重算与并发缓存失效。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/model_probe_internal.go
//   internal/ent/schema/model_probe.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/biz-services.md
package biz

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func newTestModelProbeFixture(t *testing.T) (*ent.Client, *SystemService, *ModelProbeService) {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	probeSvc := NewModelProbeService(ModelProbeServiceParams{
		Ent:           client,
		SystemService: sysSvc,
	})
	return client, sysSvc, probeSvc
}

// wrappedSQLDriver simulates *db.routerDriver (implements Dialect() and DB() without being *entsql.Driver).
type wrappedSQLDriver struct {
	dialect.Driver
	raw *entsql.Driver
}

func (d *wrappedSQLDriver) DB() *sql.DB {
	return d.raw.DB()
}

func TestModelProbe_PrivacyPolicyAlwaysDeniesNonBypass(t *testing.T) {
	client, _, _ := newTestModelProbeFixture(t)

	// Unprivileged / non-bypass contexts must be denied by ModelProbe.Policy().
	_, err := client.ModelProbe.Query().All(t.Context())
	assert.ErrorIs(t, err, privacy.Deny)

	_, err = client.ModelProbe.Create().
		SetProbeKey("card:1").
		SetTotalRequestCount(1).
		SetSuccessRequestCount(1).
		SetTimestamp(1000).
		Save(t.Context())
	assert.ErrorIs(t, err, privacy.Deny)
}

func TestModelProbe_FailoverFilteringAndMetrics(t *testing.T) {
	client, _, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	ch1, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("channel-a").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"claude-sonnet-4-5"}).
		SetDefaultTestModel("claude-sonnet-4-5").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	ch2, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("channel-b").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"claude-sonnet-4-5"}).
		SetDefaultTestModel("claude-sonnet-4-5").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	publicModel, err := client.Model.Create().
		SetDeveloper("anthropic").
		SetModelID("claude-sonnet-4-5").
		SetType(model.TypeChat).
		SetName("Claude Sonnet 4.5").
		SetIcon("Anthropic").
		SetGroup("claude").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
			Associations: []*objects.ModelAssociation{
				{
					Type:    "model",
					ModelID: &objects.ModelIDAssociation{ModelID: "claude-sonnet-4-5"},
				},
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	endTime := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	startTime := endTime.Add(-time.Minute)
	ts := startTime.Add(20 * time.Second)

	// 1. Failover request: failed on channel-a, succeeded on channel-b -> counts as 1 success.
	reqSuccess, err := client.Request.Create().
		SetModelID("claude-sonnet-4-5").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetChannelID(ch2.ID).
		SetStream(true).
		SetMetricsLatencyMs(2500).
		SetMetricsFirstTokenLatencyMs(500).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.RequestExecution.Create().
		SetRequestID(reqSuccess.ID).
		SetChannelID(ch1.ID).
		SetModelID("claude-sonnet-4-5").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusFailed).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.RequestExecution.Create().
		SetRequestID(reqSuccess.ID).
		SetChannelID(ch2.ID).
		SetModelID("claude-sonnet-4-5").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(reqSuccess.ID).
		SetChannelID(ch2.ID).
		SetModelID("claude-sonnet-4-5").
		SetCompletionTokens(100).
		SetTotalTokens(150).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// 2. Final failed API request -> counts as 1 failure.
	_, err = client.Request.Create().
		SetModelID("claude-sonnet-4-5").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusFailed).
		SetChannelID(ch1.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// 3. Excluded requests: test, playground, and canceled.
	_, err = client.Request.Create().
		SetModelID("claude-sonnet-4-5").
		SetSource(request.SourceTest).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusFailed).
		SetChannelID(ch1.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Request.Create().
		SetModelID("claude-sonnet-4-5").
		SetSource(request.SourcePlayground).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetChannelID(ch2.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Request.Create().
		SetModelID("claude-sonnet-4-5").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCanceled).
		SetChannelID(ch2.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))
	// Calling again for the same aligned window must remain idempotent via upsert.
	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))

	rows, err := client.ModelProbe.Query().
		Where(modelprobe.ProbeKeyEQ(modelCardProbeKey(publicModel.ID))).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	row := rows[0]
	assert.Equal(t, endTime.Unix(), row.Timestamp)
	assert.Equal(t, 2, row.TotalRequestCount)
	assert.Equal(t, 1, row.SuccessRequestCount)
	require.NotNil(t, row.AvgTimeToFirstTokenMs)
	assert.InDelta(t, 500.0, *row.AvgTimeToFirstTokenMs, 0.01)
	require.NotNil(t, row.AvgTokensPerSecond)
	// Effective latency = 2500 - 500 = 2000ms -> 100 tokens / 2s = 50 tok/s
	assert.InDelta(t, 50.0, *row.AvgTokensPerSecond, 0.01)
}

func TestModelProbe_CrossWindowRecalculationUpsert(t *testing.T) {
	client, _, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("channel-a").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"gpt-5"}).
		SetDefaultTestModel("gpt-5").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	publicModel, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-5").
		SetType(model.TypeChat).
		SetName("GPT-5").
		SetIcon("OpenAI").
		SetGroup("gpt").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	endTime := time.Date(2026, 12, 25, 10, 5, 0, 0, time.UTC)
	startTime := endTime.Add(-time.Minute)
	ts := startTime.Add(55 * time.Second)

	// One fast failed request + one slow streaming request still processing at boundary.
	_, err = client.Request.Create().
		SetModelID("gpt-5").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusFailed).
		SetChannelID(ch.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	slowReq, err := client.Request.Create().
		SetModelID("gpt-5").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusProcessing).
		SetChannelID(ch.ID).
		SetStream(true).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// First pass at window close sees only the failed request (total=1, success=0, TTFT/TPS nil).
	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))
	rows, err := client.ModelProbe.Query().Where(modelprobe.ProbeKeyEQ(modelCardProbeKey(publicModel.ID))).All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 1, rows[0].TotalRequestCount)
	assert.Equal(t, 0, rows[0].SuccessRequestCount)
	assert.Nil(t, rows[0].AvgTimeToFirstTokenMs)

	// Slow request finishes after the window closed.
	_, err = client.Request.UpdateOneID(slowReq.ID).
		SetStatus(request.StatusCompleted).
		SetMetricsLatencyMs(3000).
		SetMetricsFirstTokenLatencyMs(1000).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.UsageLog.Create().
		SetRequestID(slowReq.ID).
		SetChannelID(ch.ID).
		SetModelID("gpt-5").
		SetCompletionTokens(120).
		SetTotalTokens(200).
		SetCreatedAt(endTime.Add(3 * time.Second)).
		SetUpdatedAt(endTime.Add(3 * time.Second)).
		Save(ctx)
	require.NoError(t, err)

	// Recomputing the previous window must upsert the same row with updated counts and metrics.
	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))
	rows, err = client.ModelProbe.Query().Where(modelprobe.ProbeKeyEQ(modelCardProbeKey(publicModel.ID))).All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 2, rows[0].TotalRequestCount)
	assert.Equal(t, 1, rows[0].SuccessRequestCount)
	require.NotNil(t, rows[0].AvgTimeToFirstTokenMs)
	assert.InDelta(t, 1000.0, *rows[0].AvgTimeToFirstTokenMs, 0.01)
	require.NotNil(t, rows[0].AvgTokensPerSecond)
	assert.InDelta(t, 60.0, *rows[0].AvgTokensPerSecond, 0.01)
}

func TestModelProbe_RouterStyleDriverCompatibility(t *testing.T) {
	baseClient := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = baseClient.Close() })

	rawDrv, ok := baseClient.Driver().(*entsql.Driver)
	require.True(t, ok)

	wrapped := &wrappedSQLDriver{Driver: rawDrv, raw: rawDrv}
	client := ent.NewClient(ent.Driver(wrapped))

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	probeSvc := NewModelProbeService(ModelProbeServiceParams{
		Ent:           client,
		SystemService: sysSvc,
	})

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("router-ch").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"alias-v1"}).
		SetDefaultTestModel("alias-v1").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	m, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("canonical-v1").
		SetType(model.TypeChat).
		SetName("Canonical V1").
		SetIcon("OpenAI").
		SetGroup("gpt").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
			Associations: []*objects.ModelAssociation{
				{
					Type:         "channel_model",
					ChannelModel: &objects.ChannelModelAssociation{ChannelID: ch.ID, ModelID: "alias-v1"},
				},
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	endTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	startTime := endTime.Add(-time.Minute)
	ts := startTime.Add(10 * time.Second)

	req, err := client.Request.Create().
		SetModelID("alias-v1").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetChannelID(ch.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.RequestExecution.Create().
		SetRequestID(req.ID).
		SetChannelID(ch.ID).
		SetModelID("alias-v1").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// Must succeed against wrappedSQLDriver (which is not *entsql.Driver) for both request and execution queries.
	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))

	rows, err := client.ModelProbe.Query().Where(modelprobe.ProbeKeyEQ(modelCardProbeKey(m.ID))).All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 1, rows[0].TotalRequestCount)
	assert.Equal(t, 1, rows[0].SuccessRequestCount)
}

func TestModelProbe_AliasRoutesInheritanceDisabledChannelAndIsolation(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	// Channel 1: regex-matched dated alias, currently disabled (simulating auto-disable inside window).
	chDisabled, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("channel-disabled").
		SetStatus(channel.StatusDisabled).
		SetSupportedModels([]string{"claude-sonnet-4-5-20250929"}).
		SetDefaultTestModel("claude-sonnet-4-5-20250929").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	// Channel 2: channel-level model mapping alias -> actual upstream model.
	chMapped, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("channel-mapped").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"anthropic/claude-sonnet-4.5"}).
		SetDefaultTestModel("anthropic/claude-sonnet-4.5").
		SetSettings(&objects.ChannelSettings{
			ModelMappings: []objects.ModelMapping{
				{From: "sonnet-mapped", To: "anthropic/claude-sonnet-4.5"},
			},
		}).
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	// Channel 3: inherited via developer settings.
	chInherited, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("channel-inherited").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"claude-sonnet-4-5"}).
		SetDefaultTestModel("claude-sonnet-4-5").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	// Developer rule routes anthropic models to chInherited.
	require.NoError(t, sysSvc.SetModelSettings(ctx, SystemModelSettings{
		DeveloperSettings: []*DeveloperModelSettings{
			{
				Developer: "anthropic",
				Associations: []*objects.ModelAssociation{
					{
						Type:         "channel_model",
						ChannelModel: &objects.ChannelModelAssociation{ChannelID: chInherited.ID},
					},
				},
			},
		},
	}))

	// Public model card A covers regex + mapped channel + inherited developer route + catalog alias.
	modelA, err := client.Model.Create().
		SetDeveloper("anthropic").
		SetModelID("claude-sonnet-4-5").
		SetType(model.TypeChat).
		SetName("Claude Sonnet 4.5").
		SetIcon("Anthropic").
		SetGroup("claude").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{
			CatalogAliases: []string{"sonnet-latest"},
		}).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
			Associations: []*objects.ModelAssociation{
				{
					Type:  "regex",
					Regex: &objects.RegexAssociation{Pattern: `^claude-sonnet-4-5-.*`},
				},
				{
					Type:         "channel_model",
					ChannelModel: &objects.ChannelModelAssociation{ChannelID: chMapped.ID, ModelID: "sonnet-mapped"},
				},
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	// Non-public sibling model card B also routes to chMapped / sonnet-mapped.
	// Direct requests to model B must NOT leak into model A's stats.
	_, err = client.Model.Create().
		SetDeveloper("anthropic").
		SetModelID("claude-sonnet-4-5-internal").
		SetType(model.TypeChat).
		SetName("Claude Sonnet Internal").
		SetIcon("Anthropic").
		SetGroup("claude").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(false),
			Associations: []*objects.ModelAssociation{
				{
					Type:         "channel_model",
					ChannelModel: &objects.ChannelModelAssociation{ChannelID: chMapped.ID, ModelID: "sonnet-mapped"},
				},
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	endTime := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	startTime := endTime.Add(-time.Minute)
	ts := startTime.Add(15 * time.Second)

	// Request 1: alias fallback hitting disabled channel regex route -> failed (must count!).
	req1, err := client.Request.Create().
		SetModelID("claude-sonnet-4-5-20250929").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusFailed).
		SetChannelID(chDisabled.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.RequestExecution.Create().
		SetRequestID(req1.ID).
		SetChannelID(chDisabled.ID).
		SetModelID("claude-sonnet-4-5-20250929").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusFailed).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// Request 2: alias fallback hitting channel-mapped model (execution stores ActualModel) -> completed.
	req2, err := client.Request.Create().
		SetModelID("sonnet-mapped").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetChannelID(chMapped.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.RequestExecution.Create().
		SetRequestID(req2.ID).
		SetChannelID(chMapped.ID).
		SetModelID("anthropic/claude-sonnet-4.5").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// Request 3: pre-execution failure on catalog alias (no channel / no execution) -> failed.
	_, err = client.Request.Create().
		SetModelID("sonnet-latest").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusFailed).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	// Request 4: direct request to sibling private model B using shared route -> MUST NOT count for model A.
	req4, err := client.Request.Create().
		SetModelID("claude-sonnet-4-5-internal").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetChannelID(chMapped.ID).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.RequestExecution.Create().
		SetRequestID(req4.ID).
		SetChannelID(chMapped.ID).
		SetModelID("anthropic/claude-sonnet-4.5").
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))

	rows, err := client.ModelProbe.Query().
		Where(modelprobe.ProbeKeyEQ(modelCardProbeKey(modelA.ID))).
		All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 3, rows[0].TotalRequestCount)
	assert.Equal(t, 1, rows[0].SuccessRequestCount)
}

func TestModelProbe_GetPublicModelStatusSanitizedAndAfterCommitInvalidation(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	require.NoError(t, sysSvc.SetBrandName(ctx, "Azusa AI"))
	// Changing channel probe frequency must NOT affect public model status default range (6h).
	require.NoError(t, sysSvc.SetChannelSetting(ctx, SystemChannelSettings{
		Probe: ChannelProbeSetting{
			Enabled:   false,
			Frequency: ProbeFrequency1Min,
		},
	}))

	publicModel, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-5").
		SetType(model.TypeChat).
		SetName("GPT-5").
		SetIcon("OpenAI").
		SetGroup("gpt").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	// Private and disabled models must not appear in public response.
	_, err = client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-5-private").
		SetType(model.TypeChat).
		SetName("GPT-5 Private").
		SetIcon("OpenAI").
		SetGroup("gpt").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(false)}).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-5-disabled").
		SetType(model.TypeChat).
		SetName("GPT-5 Disabled").
		SetIcon("OpenAI").
		SetGroup("gpt").
		SetStatus(model.StatusDisabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	now := time.Now().UTC().Truncate(5 * time.Minute)
	tps := 88.5
	ttft := 420.0
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(publicModel.ID)).
		SetTotalRequestCount(10).
		SetSuccessRequestCount(9).
		SetAvgTokensPerSecond(tps).
		SetAvgTimeToFirstTokenMs(ttft).
		SetTimestamp(now.Unix()).
		Save(ctx)
	require.NoError(t, err)

	// Call with an unauthenticated background context (no user principal) to mirror /public/model-status.
	resp, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, "Azusa AI", resp.BrandName)
	assert.Equal(t, PublicStatusRange6Hours, resp.Range)
	assert.Equal(t, PublicStatusRange6Hours, resp.DefaultRange)
	assert.Equal(t, 15, resp.IntervalMinutes)
	assert.Equal(t, 360, resp.RangeMinutes)
	require.Len(t, resp.Models, 1)
	assert.Equal(t, "gpt-5", resp.Models[0].ModelID)
	assert.Len(t, resp.Models[0].Points, 24)

	lastPoint := resp.Models[0].Points[len(resp.Models[0].Points)-1]
	assert.Equal(t, 10, lastPoint.TotalRequestCount)
	assert.Equal(t, 9, lastPoint.SuccessRequestCount)
	require.NotNil(t, lastPoint.AvgTokensPerSecond)
	assert.InDelta(t, 88.5, *lastPoint.AvgTokensPerSecond, 0.01)

	raw, err := json.Marshal(resp)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "gpt-5-private")
	assert.NotContains(t, string(raw), "gpt-5-disabled")
	assert.NotContains(t, string(raw), "associations")
	assert.NotContains(t, string(raw), `"group"`)

	// Rolled-back transaction must NOT invalidate cache.
	genBeforeRollback := probeSvc.currentCacheGen()
	txRollback, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = txRollback.Model.UpdateOneID(publicModel.ID).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(false)}).
		Save(ctx)
	require.NoError(t, err)
	assert.Equal(t, genBeforeRollback, probeSvc.currentCacheGen(), "cache must not invalidate before commit")
	require.NoError(t, txRollback.Rollback())
	assert.Equal(t, genBeforeRollback, probeSvc.currentCacheGen(), "cache must not invalidate on rollback")

	// Committed transaction automatically invalidates cache via Ent hook after commit.
	txCommit, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = txCommit.Model.UpdateOneID(publicModel.ID).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(false)}).
		Save(ctx)
	require.NoError(t, err)
	assert.Equal(t, genBeforeRollback, probeSvc.currentCacheGen(), "cache must wait until commit")
	require.NoError(t, txCommit.Commit())
	assert.Greater(t, probeSvc.currentCacheGen(), genBeforeRollback)

	respAfter, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, respAfter.Models)

	// System brandName / public status default range updates also invalidate the cache automatically.
	require.NoError(t, sysSvc.SetBrandName(ctx, "New Brand"))
	respBrand, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, "New Brand", respBrand.BrandName)

	require.NoError(t, sysSvc.SetPublicStatusDefaultRange(ctx, PublicStatusRange24Hours))
	respRange, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, PublicStatusRange24Hours, respRange.Range)
	assert.Equal(t, PublicStatusRange24Hours, respRange.DefaultRange)
	assert.Equal(t, 60, respRange.IntervalMinutes)
	assert.Equal(t, 1440, respRange.RangeMinutes)
}

func TestModelProbe_CustomPublicStatusOrderAndCacheInvalidation(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	createPublicModel := func(developer, modelID, name string) {
		_, err := client.Model.Create().
			SetDeveloper(developer).
			SetModelID(modelID).
			SetType(model.TypeChat).
			SetName(name).
			SetIcon("OpenAI").
			SetGroup(developer).
			SetStatus(model.StatusEnabled).
			SetModelCard(&objects.ModelCard{}).
			SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
			Save(ctx)
		require.NoError(t, err)
	}

	createPublicModel("anthropic", "claude-alpha", "Claude Alpha")
	createPublicModel("google", "gemini-beta", "Gemini Beta")
	createPublicModel("openai", "gpt-gamma", "GPT Gamma")

	// Default order falls back to developer -> name -> model_id.
	respDefault, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, respDefault.Models, 3)
	assert.Equal(t, []string{"claude-alpha", "gemini-beta", "gpt-gamma"}, []string{
		respDefault.Models[0].ModelID,
		respDefault.Models[1].ModelID,
		respDefault.Models[2].ModelID,
	})

	// Saving a custom order deduplicates, trims, ignores unknown IDs, appends unlisted models in default order,
	// and automatically invalidates the public status cache via the System Ent hook.
	require.NoError(t, sysSvc.SetPublicStatusModelOrder(ctx, []string{
		"  gpt-gamma ",
		"",
		"non-existent-model",
		"claude-alpha",
		"gpt-gamma",
	}))

	respOrdered, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, respOrdered.Models, 3)
	assert.Equal(t, []string{"gpt-gamma", "claude-alpha", "gemini-beta"}, []string{
		respOrdered.Models[0].ModelID,
		respOrdered.Models[1].ModelID,
		respOrdered.Models[2].ModelID,
	})

	// Clearing custom order restores default alphabetical ordering immediately.
	require.NoError(t, sysSvc.SetPublicStatusModelOrder(ctx, []string{}))
	respReset, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, respReset.Models, 3)
	assert.Equal(t, []string{"claude-alpha", "gemini-beta", "gpt-gamma"}, []string{
		respReset.Models[0].ModelID,
		respReset.Models[1].ModelID,
		respReset.Models[2].ModelID,
	})
}

func TestUpdateModel_PreservesPublicAvailabilityEnabledWhenOmitted(t *testing.T) {
	client, sysSvc, _ := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	modelSvc := NewModelService(ModelServiceParams{
		Ent:           client,
		SystemService: sysSvc,
	})

	created, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-preserve").
		SetType(model.TypeChat).
		SetName("GPT Preserve").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
		}).
		Save(ctx)
	require.NoError(t, err)

	// Updating settings without specifying PublicAvailabilityEnabled (nil) must preserve true.
	updated, err := modelSvc.UpdateModel(ctx, created.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			LoadBalancerStrategy: "failover",
			Associations: []*objects.ModelAssociation{
				{Type: "model", ModelID: &objects.ModelIDAssociation{ModelID: "gpt-preserve"}},
			},
		},
	})
	require.NoError(t, err)
	assert.True(t, updated.Settings.IsPublicAvailabilityEnabled())
	assert.Equal(t, "failover", updated.Settings.LoadBalancerStrategy)

	// Explicitly passing false must turn it off.
	disabled, err := modelSvc.UpdateModel(ctx, created.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			LoadBalancerStrategy:      "failover",
			PublicAvailabilityEnabled: lo.ToPtr(false),
		},
	})
	require.NoError(t, err)
	assert.False(t, disabled.Settings.IsPublicAvailabilityEnabled())
}

func TestModelProbe_MultiRangeBucketRollupFrom5MinProbes(t *testing.T) {
	client, _, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	m, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-rollup").
		SetType(model.TypeChat).
		SetName("GPT Rollup").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	endAligned := time.Now().UTC().Truncate(5 * time.Minute)
	// Two 5-minute probes inside the latest 60-minute bucket (0m ago and 10m ago).
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(m.ID)).
		SetTotalRequestCount(10).
		SetSuccessRequestCount(10).
		SetAvgTimeToFirstTokenMs(400).
		SetAvgTokensPerSecond(60).
		SetTimestamp(endAligned.Unix()).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(m.ID)).
		SetTotalRequestCount(25).
		SetSuccessRequestCount(20).
		SetAvgTimeToFirstTokenMs(700).
		SetAvgTokensPerSecond(90).
		SetTimestamp(endAligned.Add(-10 * time.Minute).Unix()).
		Save(ctx)
	require.NoError(t, err)

	// One 5-minute probe inside the previous 60-minute bucket (65m ago).
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(m.ID)).
		SetTotalRequestCount(5).
		SetSuccessRequestCount(4).
		SetAvgTimeToFirstTokenMs(300).
		SetAvgTokensPerSecond(50).
		SetTimestamp(endAligned.Add(-65 * time.Minute).Unix()).
		Save(ctx)
	require.NoError(t, err)

	// 1h view (12 x 5m): keeps the two recent probes in distinct 5m buckets and excludes the 65m-old probe.
	resp1h, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, resp1h.Models, 1)
	require.Len(t, resp1h.Models[0].Points, 12)
	assert.Equal(t, 10, resp1h.Models[0].Points[11].TotalRequestCount)
	assert.Equal(t, 25, resp1h.Models[0].Points[9].TotalRequestCount)

	// 24h view (24 x 60m): merges the two recent 5m probes into bucket[23] with weighted averages,
	// and places the 65m-old probe into bucket[22].
	resp24h, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange24Hours)
	require.NoError(t, err)
	require.Len(t, resp24h.Models, 1)
	require.Len(t, resp24h.Models[0].Points, 24)

	latest := resp24h.Models[0].Points[23]
	assert.Equal(t, 35, latest.TotalRequestCount)
	assert.Equal(t, 30, latest.SuccessRequestCount)
	require.NotNil(t, latest.AvgTimeToFirstTokenMs)
	assert.InDelta(t, 600.0, *latest.AvgTimeToFirstTokenMs, 0.01) // (400*10 + 700*20) / 30
	require.NotNil(t, latest.AvgTokensPerSecond)
	assert.InDelta(t, 80.0, *latest.AvgTokensPerSecond, 0.01) // (60*10 + 90*20) / 30

	prevHour := resp24h.Models[0].Points[22]
	assert.Equal(t, 5, prevHour.TotalRequestCount)
	assert.Equal(t, 4, prevHour.SuccessRequestCount)

	// 3d view (24 x 180m): merges all three probes into the latest 3-hour bucket[23].
	resp3d, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange3Days)
	require.NoError(t, err)
	require.Len(t, resp3d.Models, 1)
	require.Len(t, resp3d.Models[0].Points, 24)
	assert.Equal(t, 40, resp3d.Models[0].Points[23].TotalRequestCount)
	assert.Equal(t, 34, resp3d.Models[0].Points[23].SuccessRequestCount)
}
