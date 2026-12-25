// 职责: 纯本地判断当前浏览器登录态、管理权限及控制台回跳路径，供公开状态页按需展示管理员入口。
// 关联文件:
//   frontend/src/lib/jwt.ts
//   frontend/src/features/public-status/index.tsx
//   frontend/src/features/public-status/components/public-status-header.tsx
//   frontend/src/stores/authStore.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   仅复用客户端 JWT 解码读取 exp 字段与本地用户信息，绝不发起 /me 或其他鉴权请求，避免匿名访问产生 401。
//   此判断仅用于控制 UI 入口可见性与默认跳转目标，实际访问与排序写入仍由 AuthGuard 和后端鉴权兜底。

import { decodeJwtClaims, readNumericJwtClaim } from '../../../lib/jwt.ts';

export interface LocalSessionUser {
  isOwner?: boolean;
  scopes?: string[];
  projects?: Array<{ projectID: string }>;
}

export function hasActiveLocalSessionToken(token: string, nowMs = Date.now()): boolean {
  const claims = decodeJwtClaims(token);
  if (!claims) {
    return false;
  }

  const exp = readNumericJwtClaim(claims, 'exp');
  return exp !== null && exp * 1000 > nowMs;
}

export function hasLocalWriteChannelsScope(user: LocalSessionUser | null | undefined): boolean {
  if (!user) {
    return false;
  }
  if (user.isOwner) {
    return true;
  }
  return Boolean(user.scopes?.includes('*') || user.scopes?.includes('write_channels'));
}

export type FallbackNavPicker = (preferred: string, hiddenItems: string[], isOwner: boolean) => string;

// Pick a console landing path matching the user's local scopes so clicking "Console" never hits an unauthorized page.
export function resolveConsoleLandingPath(
  user: LocalSessionUser | null | undefined,
  hiddenItems: string[],
  pickFallback: FallbackNavPicker
): string {
  const isOwner = Boolean(user?.isOwner);
  const scopes = user?.scopes ?? [];
  const hasDashboard = isOwner || scopes.includes('*') || scopes.includes('read_dashboard');
  if (hasDashboard) {
    return pickFallback('/', hiddenItems, isOwner);
  }

  if ((user?.projects?.length ?? 0) > 0) {
    return pickFallback('/project/playground', hiddenItems, false);
  }

  if (scopes.includes('read_channels') || scopes.includes('write_channels')) {
    return '/models';
  }

  return pickFallback('/project/playground', hiddenItems, false);
}
