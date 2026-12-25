// 职责: 提供模型可用性探测定时任务的系统权限封装入口。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/channel_probe_internal.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
package biz

import (
	"context"

	"github.com/looplj/axonhub/internal/authz"
)

func (svc *ModelProbeService) runProbePeriodically(ctx context.Context) {
	ctx = authz.NewSystemContext(ctx)
	_, _ = authz.RunWithBypass(ctx, "model_probe", func(bypassCtx context.Context) (struct{}, error) {
		svc.runProbe(bypassCtx)
		return struct{}{}, nil
	})
}
