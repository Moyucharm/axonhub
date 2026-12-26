// 职责: 提供模型设置对象的规范化与增量构造纯函数，避免多处表单保存时手拼全量配置漏字段。
// 关联文件:
//   frontend/src/features/models/data/schema.ts
//   frontend/src/features/models/components/models-action-dialog.tsx
//   frontend/src/features/models/components/models-association-dialog.tsx
//   frontend/src/features/models/components/models-columns.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

export interface ModelSettingsShape<TAssociation = unknown> {
  disableDeveloperSettingsInheritance: boolean;
  associations: TAssociation[];
  loadBalancerStrategy: 'default' | 'adaptive' | 'weight-adaptive' | 'failover' | 'circuit-breaker' | 'round-robin';
  traceStickyMode: 'default' | 'disabled' | 'prefer_previous_channel';
  publicAvailabilityEnabled: boolean;
  aliases: string[];
}

export const MAX_MODEL_ALIASES = 50;
export const MAX_MODEL_ALIAS_LENGTH = 256;

// Trims, removes empty/primary entries, and deduplicates without silently truncating length/count
// so interactive form validation (Zod) can surface explicit errors to the user.
export function sanitizeModelAliasesInput(raw?: string[] | null, primaryModelID?: string | null): string[] {
  if (!raw || raw.length === 0) {
    return [];
  }
  const primary = primaryModelID?.trim() ?? '';
  const seen = new Set<string>();
  const result: string[] = [];
  for (const item of raw) {
    const alias = item.trim();
    if (!alias || alias === primary || seen.has(alias)) {
      continue;
    }
    seen.add(alias);
    result.push(alias);
  }
  return result;
}

export function normalizeModelAliases(raw?: string[] | null, primaryModelID?: string | null): string[] {
  return sanitizeModelAliasesInput(raw, primaryModelID)
    .filter((alias) => alias.length <= MAX_MODEL_ALIAS_LENGTH)
    .slice(0, MAX_MODEL_ALIASES);
}

export function normalizeModelRoutingPolicyValue(value?: string | null): string {
  if (!value || value === 'system_default') {
    return 'default';
  }

  return value;
}

export function buildModelSettings<TAssociation = unknown>(
  current?: Partial<ModelSettingsShape<TAssociation>> | null,
  patch?: Partial<ModelSettingsShape<TAssociation>>
): ModelSettingsShape<TAssociation> {
  return {
    disableDeveloperSettingsInheritance:
      patch?.disableDeveloperSettingsInheritance ?? current?.disableDeveloperSettingsInheritance ?? false,
    associations: patch?.associations ?? current?.associations ?? [],
    loadBalancerStrategy: normalizeModelRoutingPolicyValue(
      patch?.loadBalancerStrategy ?? current?.loadBalancerStrategy
    ) as ModelSettingsShape<TAssociation>['loadBalancerStrategy'],
    traceStickyMode: normalizeModelRoutingPolicyValue(
      patch?.traceStickyMode ?? current?.traceStickyMode
    ) as ModelSettingsShape<TAssociation>['traceStickyMode'],
    publicAvailabilityEnabled: patch?.publicAvailabilityEnabled ?? current?.publicAvailabilityEnabled ?? false,
    aliases: normalizeModelAliases(patch?.aliases ?? current?.aliases),
  };
}
