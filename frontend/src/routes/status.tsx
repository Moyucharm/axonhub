// 职责: 定义公开模型可用性状态页的独立前端路由 /status。
// 关联文件:
//   frontend/src/features/public-status/index.tsx
//   frontend/src/components/initialization-guard.tsx
//   frontend/src/components/command-menu.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   必须位于 _authenticated 布局之外，确保匿名访客无需登录即可访问。

import { createFileRoute } from '@tanstack/react-router';
import PublicStatusPage from '@/features/public-status';

export const Route = createFileRoute('/status')({
  component: PublicStatusPage,
});
