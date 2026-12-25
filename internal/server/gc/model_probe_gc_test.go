// 职责: 验证 GC 清理任务会按保留期清理过期 model_probes（含 card 与 auto 键）并保留近期探测记录。
// 关联文件:
//   internal/server/gc/gc.go
//   internal/ent/schema/model_probe.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
package gc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
)

func TestWorker_CleanupModelProbes(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	now := time.Now().UTC()
	oldTs := now.AddDate(0, 0, -5).Unix()
	recentTs := now.Add(-time.Hour).Unix()

	_, err := client.ModelProbe.Create().
		SetProbeKey("card:1").
		SetTotalRequestCount(5).
		SetSuccessRequestCount(5).
		SetTimestamp(oldTs).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:gpt-5.6-sol").
		SetTotalRequestCount(3).
		SetSuccessRequestCount(3).
		SetTimestamp(oldTs).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.ModelProbe.Create().
		SetProbeKey("card:1").
		SetTotalRequestCount(8).
		SetSuccessRequestCount(7).
		SetTimestamp(recentTs).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:gpt-5.6-sol").
		SetTotalRequestCount(4).
		SetSuccessRequestCount(4).
		SetTimestamp(recentTs).
		Save(ctx)
	require.NoError(t, err)

	worker := &Worker{Ent: client}
	require.NoError(t, worker.cleanupModelProbes(ctx, 4))

	remaining, err := client.ModelProbe.Query().Order(ent.Asc(modelprobe.FieldProbeKey)).All(ctx)
	require.NoError(t, err)
	require.Len(t, remaining, 2)
	assert.Equal(t, "auto:gpt-5.6-sol", remaining[0].ProbeKey)
	assert.Equal(t, recentTs, remaining[0].Timestamp)
	assert.Equal(t, "card:1", remaining[1].ProbeKey)
	assert.Equal(t, recentTs, remaining[1].Timestamp)
}
