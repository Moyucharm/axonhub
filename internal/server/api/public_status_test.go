// 职责: 验证公开模型可用性状态 HTTP 接口可匿名访问并返回正确脱敏结构。
// 关联文件:
//   internal/server/api/public_status.go
//   internal/server/biz/model_probe.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestPublicStatusHandlers_GetModelStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	_, err := client.Model.Create().
		SetDeveloper("anthropic").
		SetModelID("claude-sonnet-4-5").
		SetType(model.TypeChat).
		SetName("Claude Sonnet 4.5").
		SetIcon("Anthropic").
		SetGroup("claude").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	sysSvc := biz.NewSystemService(biz.SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	probeSvc := biz.NewModelProbeService(biz.ModelProbeServiceParams{
		Ent:           client,
		SystemService: sysSvc,
	})
	handler := NewPublicStatusHandlers(PublicStatusHandlersParams{
		ModelProbeService: probeSvc,
	})

	router := gin.New()
	router.GET("/public/model-status", handler.GetModelStatus)

	req := httptest.NewRequest(http.MethodGet, "/public/model-status", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
	assert.NotContains(t, rec.Body.String(), `"group"`)

	var payload biz.PublicModelStatusResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, "AxonHub", payload.BrandName)
	require.Len(t, payload.Models, 1)
	assert.Equal(t, "claude-sonnet-4-5", payload.Models[0].ModelID)
	assert.NotEmpty(t, payload.Models[0].Points)
}
