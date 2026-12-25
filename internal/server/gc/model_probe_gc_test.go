// 职责: 验证 GC 清理任务会按保留期清理过期 model_probes 并保留近期探测记录。
// 关联文件:
//   internal/server/gc/gc.go
//   internal/ent/schema/model_probe.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
package gc

import (
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/objects"
)

func TestWorker_CleanupModelProbes(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	m, err := client.Model.Create().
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

	now := time.Now().UTC()
	oldTs := now.AddDate(0, 0, -5).Unix()
	recentTs := now.Add(-time.Hour).Unix()

	_, err = client.ModelProbe.Create().
		SetModelID(m.ID).
		SetTotalRequestCount(5).
		SetSuccessRequestCount(5).
		SetTimestamp(oldTs).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.ModelProbe.Create().
		SetModelID(m.ID).
		SetTotalRequestCount(8).
		SetSuccessRequestCount(7).
		SetTimestamp(recentTs).
		Save(ctx)
	require.NoError(t, err)

	worker := &Worker{Ent: client}
	require.NoError(t, worker.cleanupModelProbes(ctx, 3))

	remaining, err := client.ModelProbe.Query().Order(ent.Asc(modelprobe.FieldTimestamp)).All(ctx)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, recentTs, remaining[0].Timestamp)
}
