// 职责: 验证测试场指纹检测 SSE 接口的参数校验与错误响应。
// 关联文件:
//   internal/server/api/playground_fingerprint.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/server/orchestrator"
)

func TestPlaygroundHandlers_FingerprintValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := &PlaygroundHandlers{FingerprintOrchestrator: orchestrator.NewFingerprintOrchestrator(nil, nil)}
	router.POST("/admin/playground/fingerprint", h.Fingerprint)

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"missing model", `{"model":""}`, "Model is required"},
		{"invalid channel", `{"model":"gpt-5","channel_id":"bad"}`, "Invalid channel ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/admin/playground/fingerprint", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), tc.want)
		})
	}
}
