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
	assert.Equal(t, biz.PublicStatusRange6Hours, payload.Range)
	assert.Equal(t, biz.PublicStatusRange6Hours, payload.DefaultRange)
	assert.Equal(t, 15, payload.IntervalMinutes)
	assert.Equal(t, 360, payload.RangeMinutes)
	require.Len(t, payload.Models, 1)
	assert.Equal(t, "claude-sonnet-4-5", payload.Models[0].ModelID)
	assert.Len(t, payload.Models[0].Points, 24)

	// Explicit ?range=1h overrides default range cleanly.
	req1h := httptest.NewRequest(http.MethodGet, "/public/model-status?range=1h", nil)
	rec1h := httptest.NewRecorder()
	router.ServeHTTP(rec1h, req1h)
	require.Equal(t, http.StatusOK, rec1h.Code)
	var payload1h biz.PublicModelStatusResponse
	require.NoError(t, json.Unmarshal(rec1h.Body.Bytes(), &payload1h))
	assert.Equal(t, biz.PublicStatusRange1Hour, payload1h.Range)
	assert.Equal(t, biz.PublicStatusRange6Hours, payload1h.DefaultRange)
	assert.Equal(t, 5, payload1h.IntervalMinutes)
	assert.Equal(t, 60, payload1h.RangeMinutes)
	require.Len(t, payload1h.Models, 1)
	assert.Len(t, payload1h.Models[0].Points, 12)

	// Invalid range query returns 400 Bad Request.
	reqBad := httptest.NewRequest(http.MethodGet, "/public/model-status?range=99d", nil)
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, reqBad)
	assert.Equal(t, http.StatusBadRequest, recBad.Code)
}
