# Agent Note: rc.5 正式发行整合与自用功能保护

Status: implemented

## Problem

官方仓库发布 `v1.0.0-rc.5@32e476e1`（相对 `v1.0.0-rc.4@82442778` 共 71 个提交、639 个变更文件），引入每 Key 额度展示与耗尽自动禁用（`#2995`）、渠道 Cron 定时禁用与自动恢复（`#3050`）、请求体分块去重（`#2999`）、渠道端点价格同步与默认汇率（`#3038`/`#3060`）、全局模型批量导入与参考价同步（`#3067`）、插件定时任务与托管表（`#3080`/`#3086`）、社区插件源码与发布工作流（`#3088`）、URL 前缀服务（`#3058`）以及 TypeScript 6 升级（`#3028`）。同时本地 `自用` 分支在 `v1.0.0-rc.4+azusa.v0.6.12` 之后存在需要保留的 `441acd63`（Key Pool 多策略重试排除修复）以及待完成的 `bfa1476f` 回退暂存状态。

其中 `#2995`/`#3050` 依赖 `channels.auto_disable_expires_at` 列（原随 `#2453` 引入并被自用分支剔除），且与自用 Key Pool 分片锁 CAS、失败计数归属、渠道冷却（`cooldown_until`）以及人工禁用保护直接交集；机械合并会破坏人工禁用持久性、遗漏配额转手工禁用事件、引入广告渠道引用或冲掉自用价格分级匹配。

## Decision

1. **基线与合并前清理**：固定跟踪正式发行 tag `v1.0.0-rc.5@32e476e1c79a548997d7501976c162e94a81afc3`，忽略 `rc.5..unstable` 未发行代码。合并前保留 `441acd63`（Key Pool 多策略重试排除修复），完成挂起的 `bfa1476f` 回退提交（`253794a3`），在干净的 `自用@253794a3` 上执行 `git merge --no-commit --no-ff upstream/v1.0.0-rc.5`。
2. **版本号与执行边界**：`internal/build/VERSION` 更新为 `v1.0.0-rc.5+azusa.v0.6.13`。本阶段授权止于未提交工作树整合、代码生成、依赖同步、回归测试与文档记录；不自动执行 `git commit`、`git tag`、`git push`、构建或服务重启。
3. **重叠功能取舍**：按用户确认同时吸收 `#2995`（单 Key 额度展示与耗尽自动禁用）和 `#3050`（渠道 Cron 定时启停），并与自用 Key Pool CAS 及渠道冷却打通；继续排除旧 `#2453`（`apiKeyAutoDisableMode`、批量自动禁用规则接口与旧弹窗组件）。

## Integration boundaries

### 凭证额度、定时启停与渠道冷却

- `internal/ent/schema/channel.go` 补齐 `auto_disable_expires_at`（`Optional().Nillable()`），仅供 `#3050` 计划恢复时间与自动禁用过期清理使用，不恢复 `#2453` 错误规则引擎。
- `DisabledAPIKey` 同时保留自用 `FailureCount`/`LastFailedAt` 与上游 `QuotaDisabled`；`channel_apikey_quota.go` 改用自用渠道分片锁 `svc.channelAPIKeyOpsLock(snapshot.ID)` 串行化额度自动禁用与恢复，不恢复单全局互斥锁。
- 显式手动禁用（`disableAPIKeys`）或命中 Key Pool 失败规则（`recordAPIKeyFailure`）接管已处于 `QuotaDisabled: true` 的密钥时，清除 `QuotaDisabled` 并移交所有权；`publishAPIKeyStateChanges` 同时校验 `previous.QuotaDisabled == disabled.QuotaDisabled`，确保同一秒内由配额自动禁用转为手动/规则禁用时仍可靠派发 `credential.disabled` 事件。
- 全凭证不可用触发渠道级自动禁用时，统一排除人工已禁用渠道（`Status == disabled && AutoDisabledAt == nil`）与定时自动禁用窗口内渠道（`isScheduledAutoDisabled(ch)`），并清理残留 `AutoDisableExpiresAt`；凭证恢复触发 `shouldRecoverAPIKeyExhaustedChannel` 时同样要求 `channelIsAllKeysDisabled(ch)`（`AutoDisabledAt != nil`），防止密钥恢复误开启人工禁用的渠道。
- `ChannelService.RegisterScheduledTasks` 注册全部 4 个周期任务：`channel-model-sync`、`channel-disabled-api-key-cleanup`、`channel-api-key-pool-auto-check`、`channel-scheduled-disable`。
- 手动单条/批量更新渠道状态与错误规则自动禁用均调用 `.ClearAutoDisableExpiresAt()`；`sweepScheduledDisable` 与 `sweepScheduledReenable` 均调用 `.ClearCooldownUntil()`，避免旧冷却徽标在定时启停后残留。
- `webhook_notifier.go` 支持按触发源透传 `TriggerType`（如 `scheduled_disable`，缺省回退 `error_status_rule`），同时保留 `Trigger.Action`（`disable`/`cooldown`）。

### 协议、模型价格、GraphQL 与基础路由

- **SystemOne（`#3001`）**：保留自用任意常规渠道（含 `anthropic`）可挂载 Jev 兼容 `typesafe/systemone` 端点的放宽策略，同时吸收上游对纯 OAuth 渠道 `codex` 与 `github_copilot` 的排除（前后端 `channel_endpoint.go` 与 `protocol-options.ts` 一致）。
- **价格提取与汇率（`#3038`/`#3060`/`#3067`）**：从上游新增 `model_pricing_extractor.go` 及其测试中剔除已移除广告渠道 `TypeQiniu`/`TypeQiniuAnthropic`；`UpdateChannelSettingsInput` 并存自用 `APIKeyPool`/`CodexSimulation`/`MaxSingleChannelRetries`/`ResponseTimeout` 与新增 `SyncModelPrices`；`CreateModelWithPriceEdits` 保留 `withModelCreateDefaults` 默认精确规则注入；前端 `channels-model-price-dialog.tsx` 在 `#3060` 默认汇率基础上保留 `findCatalogPriceMatch` 分级借价与来源提示。
- **路由与 GraphQL（`#3058`/`#3059`）**：`routes.go` 采用支持 `server.Config.BasePath` 的 Playground 挂载，并在 `adminGraphqlGroup.POST("/graphql")` 上保留 `LLMRequestTimeout` 硬上限；`graphql.go` 采用可递归展开 fragment 的 `skipGraphqlTransaction(*graphql.OperationContext)`，并补齐全部 CPA 网络操作 mutation 与 `checkChannelAPIKeys`；`NewTestChannelOrchestrator` 增加 `channelService != nil` 判空守卫，兼容部分依赖注入的 GraphQL 单元测试。
- **OpenAI 流式推理签名（`#2721`/`#3035`）**：`llm/transformer/openai/inbound.go` 采用统一的 `isReasoningSignatureEvent`，同时保留 Gemini 尾包 `thoughtSignature`、Copilot 推理签名与非零 `UsageFromLLM` 统计块，不重复记录流块。

### 前端、依赖生成与削减策略

- 修复 `frontend/src/features/channels/data/channels.ts` 三方合并错位（将误落入 `credentials` 的 `scheduledDisable` 移回 `policies`），所有共享渠道查询 fragment 同步包含 `policies.scheduledDisable`、`credentials.mode`/`isOAuth` 与 `disabledAPIKeys.failureCount`/`lastFailedAt`/`quotaDisabled`。
- `channels-action-dialog.tsx` 同时保留 Claude Code OAuth 已保存凭证保护（`keepSavedClaudeOAuth`）、Pool 模式保护（`isPoolMode`）以及 Pool→single 切换时对 `scheduledDisable` 的保留；`channels-availability-dialog.tsx` 集成 `CronPicker` 定时启停配置与自用 `react-hook-form` API Key 规则组件，移除 `#2453` 遗留组件 `api-key-auto-disable-rules-editor.tsx` 与 `channels-disabled-api-keys-dialog.tsx`。
- `frontend/pnpm-workspace.yaml` 合入 `decode-uri-component@<=0.5.0` 与 `minimatch@>=7.0.0 <11.0.1` 安全覆盖并保持构建白名单，`corepack pnpm install --frozen-lockfile`（`pnpm@10.34.5`）通过；`make generate` 与 `make generate-openapi` 重复运行产物哈希一致。
- README 多语言文件保持无赞助商推广；新增 `.github/workflows/community-plugins.yml` 的 `dispatch` 任务补齐 `github.repository_owner == 'looplj'` fork 守卫；`.air.toml`、5174 `strictPort` 与自用 Docker workflow 保持不变。

## Verification

- 固定范围：`v1.0.0-rc.4..v1.0.0-rc.5` 共 71 个提交、639 个变更文件；合并前保留 `441acd63` 并以 `253794a3` 完成 `bfa1476f` 回退；39 个初始冲突文件全部解决，Git 索引零 unmerged 条目。
- 代码生成与依赖：`make generate` 连续两次生成 `internal/ent/client.go`、`internal/server/gql/generated.go`、`internal/server/gql/ent.graphql` SHA-256 完全一致，`make generate-openapi` 与 `corepack pnpm install --frozen-lockfile` 通过。
- 后端全量测试：根模块 `go test ./...`、`cd llm && go test ./...`、`cd cmd/axonhub-desktop && go test ./...` 全部通过。
- 新增自用回归测试：
  - `internal/ent/rc5_migration_test.go`：模拟缺少 `channels.auto_disable_expires_at` 及 6 张 `rc.5` 新表（`plugin_schedules`、`plugin_schedule_runs`、`plugin_table_operations`、`plugin_table_storages`、`request_body_chunks`、`request_body_chunk_refs`）的 `rc.4` SQLite 库，连续执行两次 `Schema.Create`，验证 CPA 加密密钥/自动开关、Key Pool 状态与 `cooldown_until` 完整保留。
  - `internal/server/biz/channel_release_merge_test.go`：验证 Key Pool 失败规则接管 `QuotaDisabled` 密钥并清理标记，以及定时禁用清理自用冷却、阻断全密钥禁用抢占、到期恢复后正常回落。
  - `internal/server/gql/channel_release_merge_test.go`：经真实编译的 GraphQL schema 校验前端渠道查询与输入包含 `scheduledDisable`、`isOAuth`、`quotaDisabled`、`syncModelPrices`。
- 插件与前端测试：`plugins/community` Node 单测 75 通过、0 失败；前端 `pnpm test:unit` 563 通过、1 跳过、0 失败。
- 前端类型检查：`corepack pnpm exec tsc -p tsconfig.app.json --noEmit --ignoreDeprecations 6.0` 在本次合并改动文件上零新增错误（仓库既有历史类型错误仍存在；上游升级 `typescript@~6.0.3` 后若不带 `--ignoreDeprecations 6.0` 会对既有 `baseUrl` 报 `TS5101` 弃用提示）。
- 按仓库规则未执行 `lint`、`build`、桌面打包或开发服务重启，未访问开发或生产数据库。

## Consequences

自用分支在不引入 `#2453` 冗余规则体系与广告渠道的前提下，完整获得了 `rc.5` 的单 Key 配额保护、渠道 Cron 定时启停、请求体去重、端点价格同步、插件定时任务/托管表及协议安全修复，且与 Key Pool 多策略重试排除（`441acd63`）、分片锁 CAS 和渠道冷却保持一致。

升级注意事项：`rc.5` 新增 6 张表、`channels.auto_disable_expires_at` 列以及请求体分块去重存储（`#2999`，对历史行前向兼容，但一旦写入分块去重数据后若需回退旧版需先导出恢复请求日志），**生产环境升级前必须先完整备份数据库**。

## References

- [上一轮 rc.4 整合决策](2026-11-15-rc4-release-integration.md)
- [Key Pool 策略与请求内重试排除兼容](../bug-fix/2026-11-19-key-pool-strategy-retry-exclusion.md)
- [上游 rc.5 发行](https://github.com/looplj/axonhub/releases/tag/v1.0.0-rc.5)
