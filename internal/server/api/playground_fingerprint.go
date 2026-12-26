// 职责: 提供测试场一键指纹检测的 SSE 接口，流式推送样本进度与最终置信度排名。
// 关联文件:
//   internal/server/api/playground.go
//   internal/server/orchestrator/fingerprint.go
//   internal/server/routes.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
)

type PlaygroundFingerprintRequest struct {
	Model     string `json:"model"`
	ChannelID string `json:"channel_id,omitempty"`
	Parallel  int    `json:"parallel,omitempty"`
}

func (handlers *PlaygroundHandlers) Fingerprint(c *gin.Context) {
	cancelTimeout := middleware.SelectLLMTimeout(c, true)
	defer cancelTimeout()
	ctx := c.Request.Context()

	var req PlaygroundFingerprintRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writePlaygroundError(c, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" {
		writePlaygroundError(c, http.StatusBadRequest, "Model is required")
		return
	}

	if projectIDStr := firstNonEmpty(c.Query("project_id"), c.GetHeader("X-Project-ID")); projectIDStr != "" {
		projectID, err := objects.ParseGUID(projectIDStr)
		if err != nil {
			writePlaygroundError(c, http.StatusBadRequest, "Invalid project ID: "+err.Error())
			return
		}
		ctx = contexts.WithProjectID(ctx, projectID.ID)
		c.Request = c.Request.WithContext(ctx)
	}

	var channelID *objects.GUID
	if channelIDStr := firstNonEmpty(strings.TrimSpace(req.ChannelID), c.Query("channel_id"), c.GetHeader("X-Channel-ID")); channelIDStr != "" {
		parsed, err := objects.ParseGUID(channelIDStr)
		if err != nil {
			writePlaygroundError(c, http.StatusBadRequest, "Invalid channel ID: "+err.Error())
			return
		}
		channelID = &parsed
	}

	if handlers.FingerprintOrchestrator == nil {
		writePlaygroundError(c, http.StatusServiceUnavailable, "Fingerprint service is not configured")
		return
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	defer clearSSEWriteDeadline(runCtx, c.Writer)

	setSSEHeaders(c)
	c.Status(http.StatusOK)
	if err := flushSSE(runCtx, c.Writer); err != nil {
		return
	}

	var writeMu sync.Mutex
	writeEvent := func(event string, payload any) {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := writeAndFlushSSE(runCtx, c.Writer, func(w io.Writer) error {
			_, wErr := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, encoded)
			return wErr
		}); err != nil {
			cancelRun()
		}
	}

	result, err := handlers.FingerprintOrchestrator.Detect(
		runCtx,
		orchestrator.FingerprintRequest{Model: req.Model, ChannelID: channelID, Parallel: req.Parallel},
		func(sample orchestrator.FingerprintSample) { writeEvent("sample", sample) },
	)
	if runCtx.Err() != nil {
		return
	}
	if err != nil {
		log.Warn(runCtx, "Fingerprint detection failed", log.Cause(err))
		writeEvent("error", map[string]string{"message": err.Error()})
		return
	}
	writeEvent("result", result)
}

func writePlaygroundError(c *gin.Context, status int, msg string) {
	c.JSON(status, PlaygroundResponseError{
		Error: struct {
			Code    int    `json:"code,omitempty"`
			Message string `json:"message"`
		}{Code: status, Message: msg},
	})
}
