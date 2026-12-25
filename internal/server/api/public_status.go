// 职责: 提供无需登录认证的公开模型可用性状态只读接口。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/routes.go
//   internal/server/api/fx_module.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   仅暴露已启用且显式开启公开可用性开关的模型脱敏统计，绝不返回渠道、路由或密钥信息。
package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type PublicStatusHandlersParams struct {
	fx.In

	ModelProbeService *biz.ModelProbeService
}

type PublicStatusHandlers struct {
	ModelProbeService *biz.ModelProbeService
}

func NewPublicStatusHandlers(params PublicStatusHandlersParams) *PublicStatusHandlers {
	return &PublicStatusHandlers{
		ModelProbeService: params.ModelProbeService,
	}
}

// GetModelStatus returns sanitized model availability time-series for the public /status page.
func (h *PublicStatusHandlers) GetModelStatus(c *gin.Context) {
	var requestedRange biz.PublicStatusRange
	if rawRange := strings.TrimSpace(c.Query("range")); rawRange != "" {
		parsed, ok := biz.ParsePublicStatusRange(rawRange)
		if !ok {
			JSONError(c, http.StatusBadRequest, errors.New("invalid range parameter; allowed values: 1h, 6h, 12h, 24h, 3d"))
			return
		}
		requestedRange = parsed
	}

	resp, err := h.ModelProbeService.GetPublicModelStatus(c.Request.Context(), requestedRange)
	if err != nil {
		log.Error(c.Request.Context(), "Failed to query public model status", log.Cause(err))
		JSONError(c, http.StatusInternalServerError, errors.New("Failed to query public model status"))
		return
	}

	c.Header("Cache-Control", "no-cache")
	c.JSON(http.StatusOK, resp)
}
