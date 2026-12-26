// 职责: 提供纯前端无依赖的 JWT payload Base64URL 解码与数值声明读取工具。
// 关联文件:
//   frontend/src/lib/auth-session.ts
//   frontend/src/features/public-status/data/session.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   仅解析客户端已知 token 的非敏感声明（如 exp、auth_time），不替代服务端签名校验。

export function decodeJwtClaims(token: string): Record<string, unknown> | null {
  const parts = token.trim().split('.');
  if (parts.length !== 3 || !parts[0] || !parts[1] || !parts[2]) {
    return null;
  }

  try {
    const normalized = parts[1].replace(/-/g, '+').replace(/_/g, '/');
    const binary = atob(normalized.padEnd(Math.ceil(normalized.length / 4) * 4, '='));
    const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0));
    const decoded = new TextDecoder('utf-8').decode(bytes);
    const claims: unknown = JSON.parse(decoded);
    return typeof claims === 'object' && claims !== null ? (claims as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

export function readNumericJwtClaim(claims: Record<string, unknown>, name: string): number | null {
  const value = claims[name];
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}
