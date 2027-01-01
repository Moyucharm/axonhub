# DIFF.md — 自用分支与官方仓库差异记录

> 本文件记录 `main`（原 `自用`）分支相对官方仓库 [looplj/axonhub](https://github.com/looplj/axonhub) 的全部差异，供升级合并、功能回溯与版本管理参考。大功能与小修改均需记录。
>
> **版本基准约定（2026-08-18 定）：自用版本的基准 = 官方最新发行版（release tag），以发行版代码为主；unstable 上未发行的代码忽略，除非用户明确要求。** 详见第 5 节。

## 1. 分支与基线信息

| 项目 | 值 |
|---|---|
| 本分支 | `main`（原 `自用`；`05de04f9` 整合官方 rc.6，含 `b7219135` 权重优先自适应负载均衡、公开状态页、模型卡多别名与测试场指纹检测） |
| 官方仓库 | `https://github.com/looplj/axonhub.git` |
| 对比基准 | 官方发行 tag `v1.0.0-rc.6`（`8f550466`，2026-12-13） |
| 当前整合基线提交 | `8f550466` fix(llm): accept the data URL base64 token in any case (#3209) |
| 上次 unstable 例外 | `upstream-tmp/unstable`（`a037c0bf`，2026-08-27；其后 62 个提交现已由 beta8～beta10 正式发行覆盖） |
| 自用版本号 | `v1.0.0-rc.6+azusa.v0.6.17` |
| 上次已发布版本 | `v1.0.0-rc.6+azusa.v0.6.16`（`dcf6ed24`，合并提交 `05de04f9`） |

### 当前发布 `v1.0.0-rc.6+azusa.v0.6.17`：`weight-adaptive` 会话级降级粘性与同权重随机初始路由

- 官方基线仍为 [rc.6](https://github.com/looplj/axonhub/releases/tag/v1.0.0-rc.6)（`8f550466`），期间上游无新 release tag。
- 含 `54430d44`（严格限定在 `weight-adaptive` 策略内：为无显式 `Trace`/`Thread` 或混模型 Trace 的对话请求补充作用域化的降级粘性键与 30 分钟滑动缓存，防止同权重多渠道在无报错情况下中途切换导致缓存熔断；新会话同权重候选按每次排序随机打散并严格保留权重分层与优先组次序；支持 Responses `previous_response_id` 续接原渠道固定、隔离每请求粘性槽位与 `ForkRequest` 隔离，并跳过强制单渠道选择器的粘性污染），详见 §3.27。
- 不涉及数据库 schema 或迁移变更；通过 `docker-selfhosted.yml` 构建推送 `ghcr.io/moyucharm/axonhub:v1.0.0-rc.6_azusa.v0.6.17` 与 `latest`（非 `weight-adaptive` 策略零行为变更）。

### 上次已发布 `v1.0.0-rc.6+azusa.v0.6.16`：公开模型状态页、模型卡多入口别名与测试场指纹检测

- 官方基线仍为 [rc.6](https://github.com/looplj/axonhub/releases/tag/v1.0.0-rc.6)（`8f550466`），期间上游无新 release tag。
- 含 `01dd56aa`（`weight-adaptive` 冷却按渠道实际模型追踪）、`1b2805bb`/`7655592c`/`e7600df3`（公开模型可用性状态页、独立 5 分钟被动探测表 `model_probes`、混合自动发现与统一设置）、`a739b38c`（模型卡多入口别名 `settings.aliases`）、`ef82ef56`（测试场 Dubias 模型指纹检测）及 `7141282e`（锁序、缓存重载、SQL 热度预聚合、备份别名互换与前端表单/状态加固），详见 §3.27–§3.30。
- 通过 `docker-selfhosted.yml` 构建推送 `ghcr.io/moyucharm/axonhub:v1.0.0-rc.6_azusa.v0.6.16` 与 `latest`（发布与生产部署分离）。启动自动迁移将新增 `model_probes` 聚合缓存表（存在旧版 `model_id` 列结构时自动清理重建），生产升级前应完整备份数据库。

### 上次已发布 `v1.0.0-rc.6+azusa.v0.6.15`：rc.6 整合与权重优先自适应负载均衡

- 仅合入官方 [rc.6](https://github.com/looplj/axonhub/releases/tag/v1.0.0-rc.6)（合并提交 `05de04f9`），相对 rc.5 共 64 个提交，未引入后续 unstable；保留自用修复 `c565fc78`（Bitwarden 表单防护）和 `717f5d21`（SQLite `updated_at` 规范化），取舍见 §2.12。
- 新增 `b7219135` 权重优先自适应负载均衡策略（`weight-adaptive`），按渠道-模型粒度提供分层健康评分、指数退避冷却与到期单飞试探恢复，详见 §3.27。
- 通过 `docker-selfhosted.yml` 构建推送 `ghcr.io/moyucharm/axonhub:v1.0.0-rc.6_azusa.v0.6.15` 与 `latest`。生产升级部署前应完整备份数据库；启动会检查并迁移历史 Realtime 端点。

### 最近已发布 `v1.0.0-rc.5+azusa.v0.6.14`：rc.5、非流式渠道适配与 Gemini 地址修复

- 只合并 `v1.0.0-rc.5@32e476e1`，覆盖 rc.4 之后的 71 个正式发行提交；不跟进之后的 unstable。合并前保留 `441acd63`（Key Pool 多策略重试排除修复，见 §3.26），并以 `253794a3` 完成挂起的 `bfa1476f` 回退。
- 按确认吸收单 Key 额度展示与耗尽自动禁用（`#2995`）、渠道 Cron 定时禁用与恢复（`#3050`）、请求体分块去重（`#2999`）、渠道端点价格同步与默认汇率（`#3038`/`#3060`）、全局模型批量导入（`#3067`）、插件定时任务/托管表（`#3080`/`#3086`）及 URL 前缀服务（`#3058`）；继续排除 `#2453` 与广告渠道，保留 CPA、Key Pool CAS、渠道冷却、Codex 模拟和价格分级匹配，详见 §2.11。
- 根模块、llm 与桌面模块 `go test ./...` 全部通过；社区插件测试 75 通过；前端单测 563 通过、1 跳过、0 失败；`tsc`（忽略 TS 6 `baseUrl` 弃用提示）在改动文件上零新增错误。
- `a28265f4`：没有原生流式候选渠道时，支持向 Forbid 渠道发起非流式请求并合成 SSE；`2c8ccc89`：修复 Gemini 地址规范化与提示。生产升级前须备份数据库（含 `rc.5` 新增 6 张表、`channels.auto_disable_expires_at` 及 `#2999` 请求体分块去重）。

### 上次发版 `v1.0.0-rc.4+azusa.v0.6.12`：跟进 rc.4 正式发行

- 只合并 `v1.0.0-rc.4@82442778`，覆盖 beta12 之后的 115 个正式发行提交；不跟进之后的 unstable。
- 采用插件系统、新版导航/设置、桌面源码、额度与协议修复；保留 CPA、Key Pool CAS、渠道冷却、Codex 模拟、价格分级匹配和已有削减策略，详见 §2.10。
- Radix 弹层统一为 `react-dismissable-layer@1.2.1`，新增实际安装路径单实例回归，消除 beta12 菜单→弹窗的多实例根因；浏览器反复开关实测未执行。
- 根模块、llm 与桌面模块测试通过；前端 514 通过、1 跳过；完整前端类型检查仍有 193 条诊断，同依赖下合并前为 198，按文件与 TS 错误码无新增。
- 整合已提交为 `35245033`。用户随后明确批准发版：保留增强号 `0.6.12`，提交发布记录、创建同名 tag、普通推送自用分支及 tag，触发 `docker-selfhosted.yml` 编译发布 linux/amd64 镜像（版本标签与 `latest`）；构建结果以 Actions 为准。不部署、不操作生产数据库或重启服务。

### 上次发版 `v1.0.0-beta12+azusa.v0.6.12`：CPA 自动刷新与自动操作解耦

- 自动刷新统一采集凭证基础信息、额度及重置卡信息；凭证自动管理与自动使用重置卡分别依赖自动刷新，互不依赖。前后端配置归一化，旧的无效开关组合不会自动执行写操作。
- 自动操作仅消费本轮成功刷新结果；先使用重置卡，再根据更新后的额度决定启停。重置结果不确定或重置后刷新失败时，不使用旧额度授权启停。
- 自动启停批次惰性创建并复用一个 ManagementClient，供多个凭证及 Patch 后同步使用，结束时统一关闭；合并重复调度条件，保留独立周期与 jitter。
- 包含 CPA Antigravity 独立额度组及周额度窗口优先修复（`1b24212a`），以及本轮自动操作解耦和连接复用（`2ed1abe8`）。后端 biz 全量测试通过；前端单测 451 通过、1 跳过、0 失败；完整浏览器 E2E 未运行。
- 版本末尾数字按用户要求 +1，官方基线仍为 `v1.0.0-beta12`。发布镜像 `ghcr.io/moyucharm/axonhub:v1.0.0-beta12_azusa.v0.6.12` 及 `latest`，构建结果以自用 workflow 为准；不部署、不操作生产数据库。

### 上次发版 `v1.0.0-beta12+azusa.v0.6.11`：移除 OpenCode Zen 专用渠道

- 删除 `opencode_zen` 枚举、前端供应商入口及后端 Zen 专用三协议 transformer、身份模拟和工具注入；OpenCode Go 保留。
- 启用自动迁移时，启动在 Ent schema 收缩枚举前，将所有旧 Zen 记录原子转换为 `openai`；移除旧 Responses/Messages 端点，并将支持模型及旧覆盖中的模型统一固定为 `openai/chat_completions`。
- 保留渠道身份、Base URL、模型、状态、已有密钥与无关 JSON 字段；空密钥显式保存 `public`，旧单密钥同时写入普通 OpenAI 编辑器的密钥列表。旧备份恢复同样转换，重复启动不覆盖用户后续配置。
- 不再自动改写 Zen 上游 URL，不保证原来的匿名免费访问。通用强制流式请求替换回归测试改用测试 transformer 保留，不随 Zen 删除。
- 此变更随 `v1.0.0-beta12+azusa.v0.6.11` 发布；下文的 Zen 功能条目为历史记录，当前行为以此处为准。决策记录：[移除 Zen 并迁移 OpenAI Chat](.agents/notes/implemented/simplification/2026-11-04-remove-opencode-zen-channel.md)。

### 更新本文件的方法

```bash
# 获取官方发行版 tag（不修改 remote 配置，不跟进 unstable）
git fetch https://github.com/looplj/axonhub.git \
  'refs/tags/v1.0.0-rc.*:refs/tags/upstream/v1.0.0-rc.*'

# 查看本地独有提交（自用增量，相对官方最新发行版）
git log --oneline upstream/v1.0.0-rc.6..main

# 查看官方发行版独有提交（未合并内容）
git log --oneline main..upstream/v1.0.0-rc.6

# 查看官方 unstable 未发行代码（仅参考，按约定忽略）
git log --oneline upstream/v1.0.0-rc.6..upstream-tmp/unstable

# 查看文件级差异
git diff upstream/v1.0.0-rc.6 main --stat
```

> 集成未提交时，`main` 仍指向旧 HEAD；另用 `git diff HEAD` 检查工作树整合内容。只有完成 merge commit 后，上述分支范围才代表本次升级结果。

## 2. 自用功能增量 — 大功能

### 2.1 Key Pool 自动化与 Codex 渠道模拟

**提交**：`22d22a56`（后端）、`15986258`（前端 UI + 文档）、`2986e9e9`（前端改进）

在官方单一 API Key 模式之外，为渠道新增 **API Key Pool 模式**：

- **Key Pool 配置**：渠道级切换 `single` / `pool` 模式，池内多 Key 轮换使用，支持 `RetryCount`（同渠道总请求数）、`AutoCheck` 自动检查开关、`AutoCheckTimeoutSeconds` 探测超时等设置。
- **Key 自动禁用规则（渠道级）**：按 `statusCodes`（状态码）+ `keywordPatterns`（错误关键词）匹配，配置连续失败次数 `times`、动作 `action`（临时禁用 + `disableDurationMinutes`），独立于全局策略。
- **Key 自动检查与恢复**：`CheckChannelAPIKeys` 定期对池内 disabled keys 做并发探测（探测流量标记 `SourceTest`，不进入自动处置统计），成功后自动恢复 key 并清除失败连续计数。
- **Key 状态持久化**：`credentials.apiKeyStates` 记录每个 key 的失败计数、禁用到期时间、最近错误，跨实例通过 watcher/cache 同步。
- **Codex 渠道模拟**：`channel_codex_simulation.go` + `orchestrator/codex_simulation.go`，对 Codex 协议渠道提供本地模拟能力（模拟并发限制、随机失败等），用于无真实上游时测试渠道行为。
- **批量测试**：渠道 API key 批量并发测试能力。

**涉及模块**：`internal/objects/channel.go`、`internal/server/biz/channel_apikey*.go`、`internal/server/biz/channel_codex_simulation.go`、`internal/server/orchestrator/codex_simulation.go`、`internal/server/gql/*`、`frontend/src/features/channels/components/channel-api-key-pool-panel.tsx`、`channels-codex-simulation-dialog.tsx`、`api-key-auto-disable-rules-dialog.tsx`、`docs/{en,zh}/guides/channel-management.md`。

### 2.2 API Key 自动禁用策略配置（系统设置）

**提交**：`5220cea5`

- 系统设置「重试策略」页扩展：全局 API Key 自动禁用策略（`AutoDisableAPIKey`）配置 UI —— 启用开关、`any`/`codes` 模式、连续失败次数、状态码列表。
- 前端 `system.ts` 数据层 + `retry-settings.tsx` 组件 + 中英文 i18n。

**涉及模块**：`frontend/src/features/system/components/retry-settings.tsx`、`frontend/src/features/system/data/system.ts`、`frontend/src/locales/{en,zh-CN}/system.json`。

### 2.3 渠道自动冷却（Cooldown）

**提交**：`30da18a0`（后端核心）、`8253fa48`（GraphQL 数据链路）、`747ffca6`（orchestrator 路由）、`531ff9d2`（前端 UI）

在渠道自动禁用基础上新增**自动冷却恢复**能力，与 API Key 临时禁用设计对齐：

- **持久化状态**：渠道实体新增 `cooldown_until`（冷却到期时间）与 `auto_disable_state`（JSON：失败计数、策略 key、最近错误码/错误文本），均为服务端管理字段，跳过 GraphQL mutation input。
- **策略两级回退**：渠道级策略（`channelAutoDisable`，支持 `any`/`codes`、次数、`disable`/`cooldown` 动作、冷却分钟数）命中优先，未命中回退全局策略（`AutoDisableChannel` 新增 `action` + `cooldownDurationMinutes`）。
- **单次失败单一责任维度**：命中渠道级 API Key 规则或全局 Key Pool 策略的失败由凭证维度处理；否则回退渠道级 disable/cooldown；所有凭证不可用导致的渠道 disabled/recovery 是汇总结果，不再重复累计渠道失败。
- **冷却语义**：冷却保持 `status=enabled`，生产路由排除有效冷却渠道（候选选择 + resolved 阶段双重过滤），手动测试绕过冷却；到期懒恢复（无定时 DB 清理），计数从 0 重新累计。
- **并发安全**：单渠道分片锁 + `UpdatedAtEQ` 乐观并发重试，跨实例正确性依赖乐观更新。
- **恢复入口**：`recoverChannelCooldown` mutation + 前端行菜单「恢复冷却」，只清冷却与运行计数，不改动人工 status/errorMessage；手动状态更新、批量状态更新自动清冷却。
- **Webhook 新事件**：`channel.auto_cooled`（payload 含 `trigger.action=cooldown`、`cooldown_until`、`channel.status=enabled`）；错误摘要脱敏（限长、不含响应正文）；异步派发带 panic 恢复。
- **前端**：冷却徽标（系统时区恢复时间）、tooltip（状态码 + 错误文本 + 恢复时间）、冷却筛选（`cooldownUntilGT`）、渠道错误处理规则对话框、系统设置 action/冷却分钟选择。

**涉及模块**：`internal/ent/schema/channel.go`（+生成代码）、`internal/objects/channel.go`、`internal/server/biz/channel_auto_disable.go`、`channel_metrics.go`、`channel.go`、`webhook_notifier.go`、`system.go`、`internal/server/orchestrator/{candidates,candidates_condition,select_candidates,performance,tester}.go`、`internal/server/gql/*`、`frontend/src/features/channels/**`、`frontend/src/features/system/**`。

### 2.4 CPA 管理（CLIProxyAPI）

**基线提交**：`8e503fc0`（runtime/projection/keyset/overview checkpoint）；当前工作树继续包含执行边界、性能、GraphQL、前端拆分与刷新租约改动，尚未提交

新增独立一级「CPA 管理」功能，用于注册多个 CLIProxyAPI 实例并集中查看其 auth-files 凭证与额度快照：

- **多实例连接**：每个实例独立配置名称、项目地址、管理密钥、启用状态、自动刷新开关、5–1440 分钟刷新间隔及跳过 TLS 校验选项；地址/密钥变更与重新启用前必须成功读取 CPA 凭证列表。优先 GET `/v8/management/credentials`，仅 404/405 回退 `/v0/management/auth-files`；支持反代子路径及粘贴 v0/v8 管理根地址，不按版本号猜接口，不跨版本重发写操作。
- **密钥边界**：CPA 管理密钥以 JWT secret 经 HKDF-SHA256 派生的 AES-256-GCM 密钥可逆加密保存；GraphQL 仅返回 `hasSecret`，编辑留空保留原密钥，永不回显明文或密文。该方案不抵御同时取得完整数据库（含 JWT secret）的攻击。**注意：轮换 JWT secret 会使所有已保存的 CPA 管理密钥无法解密**（加密密钥由 JWT secret 派生，无多密钥版本化）；轮换后需对每个实例重新填写管理密钥（`updateCPAInstance` 传入新密钥即原地更新）。
- **只读凭证同步**：同步 CPA auth-files 的安全元数据；成功同步后硬删除已消失凭证，失败同步保留旧快照；支持 runtime-only 凭证，禁止下载 auth JSON 或持久化 access/refresh token、原始额度响应。
- **额度请求边界**：CPA 管理模块的 Codex、Claude、Antigravity、Kimi 及 xAI 非付费凭证的额度请求全部通过所选 CPA 的 `/v0/management/api-call` 发出，AxonHub 不直连供应商额度 API；被 CPA 标记为付费（`Paid`）的 xAI 凭证不执行付费健康探测并标记为不支持。Antigravity 额度优先请求生产端点 `cloudcode-pa`（daily 端点只返回 Claude/GPT 分组、缺少 Gemini 分组），失败时依次回退 daily 与 sandbox，全部失败时报告生产端点的错误。该限制仅适用于 CPA 管理，不影响现有渠道额度功能。
- **套餐只显示上游原值**：套餐类型只采用 CPA/供应商明确返回的字段，不按认证方式、额度数值或缺省值推测；CPA auth-files 不返回 xAI 套餐，因此 xAI 凭证套餐留空。旧版本写入的 xAI `free`/`paid` 由 projection v2 回填清空。
- **刷新、执行边界与并发**：统一 `cpa-runtime` 以数据库 optimistic claim 领取同一实例到期的 snapshot refresh、enabled patrol 与 disabled patrol，并按固定顺序串行执行；不同实例最多 4 个 runtime job。quota executor 负责同凭证 singleflight、单实例最多 4、全局最多 8 个 provider 请求，并产出 typed outcome；repository 在实例写锁内重读当前 credential 后统一写入 quota/projection，失败保留上次成功 snapshot，单项失败不终止批次。手动刷新包含 disabled credential；自动巡检分别处理 enabled/disabled candidate，5 小时窗口不触发自动禁用。
- **凭证过期与实例连接异常**：仅供应商额度响应中的明确失效证据或 CPA auth-files 的凭证错误状态可标记凭证「已过期」；CPA 管理接口认证/网络故障及任意错误文本中的认证关键词不能证明凭证失效。同步失败保留旧快照，界面只在实例级显示「CPA 连接异常」，不逐条给凭证添加快照陈旧徽标；真正失效的凭证仍单独显示「已过期」。
- **查询投影与分页**：凭证持久化自然排序键、health、cooldown 和 projection version；列表过滤下推 SQL，按 `priority DESC + natural sort projection + id` 做 keyset pagination。GraphQL 使用单一 `cpaOverview` 返回 stats/provider/plan types；旧 `cpaCredentialStats`、`cpaProviderCounts`、`cpaPlanTypes` root fields 已删除。provider-plan 查询使用基于真实 SQLite query plan 选择的 covering index；规模压测只作为独立手工任务，不进入常规测试套件。
- **额度耗尽与 CPA 冷却分离**：旧 `cooling/cooldownUntil` 与 `cooldown` 筛选仍表示额度快照耗尽及最近窗口预计重置时间，界面改称「额度耗尽」，不掩盖认证、连接或额度请求错误。原生 `routingCooldown` 独立保存 CPA 的 credential/model 冷却与观测时间；缺失、null 或畸形为未知，明确空数组为已知无冷却，不从 unavailable、statusMessage 或额度推断。查询仅返回未到期条目，`cpa_cooldown` 按最大截止时间在 SQL 筛选；模型冷却不统一降低凭证可用统计，新列存量默认未知，不从旧额度数据回填。
- **单凭证解除 CPA 冷却**：仅有写设置权限且原生冷却有效时，在凭证详情弹窗「额度详情」页末尾显示「解除 CPA 冷却」按钮；不在行尾增加按钮、表格列或占位，前端只提交 credentialID。服务按所属实例、唯一 authIndex、provider 与 remoteName 实时复核后，单次 POST 所选 v8 `/routing/cooldown/reset` 或 v0 `/reset-quota`，body 仅 auth_index；不消费重置卡、不请求供应商额度、不启用凭证、不改变自动策略。写后绕过旧 singleflight 强制读取并同步；远端已确认但刷新失败返回 Applied=true 与脱敏 RefreshError，不伪造本地恢复、不重发。写前列表读取失败明确提示「未发送解除请求」，不推断凭证不存在或解除接口不支持；仅已发送 POST 后的网络中断或不可信响应按结果未确认处理，须关闭确认框并先刷新状态再操作。解除后仍照实显示额度耗尽、禁用、过期或再次触发的冷却。
- **凭证可用模型查看**：点击凭证行打开详情弹窗（悬停行时提示「查看详情」，行尾操作按钮不触发），「可用模型」页签读设置权限即可用、实例禁用时只提示不请求，支持筛选并显示数量。`cpaCredentialModels(credentialID)` 按需以 remoteName 读取 CPA `GET /v0/management/auth-files/models?name=`（CPA 进程内模型注册表的实时状态），不落库；读请求沿用读重试，错误统一脱敏，404/405 提示该 CPA 版本不支持。
- **自动巡检收敛**：patrol 复用一次实例管理 client，依据 fresh persisted credential 产出 `none/disable/enable` 决策；remote patch 仍以 CPA 为 disabled 事实来源，成功后立即复用同一 client 同步本地 snapshot。
- **独立界面**：新增 `/cpa` 路由与侧栏入口，复用系统级 `read_settings` / `write_settings` 权限；页面按单实例查看，提供固定供应商分组、名称/邮箱搜索、状态/套餐筛选、统计卡片、紧凑额度摘要与凭证详情弹窗（多窗口额度、重置卡、CPA 冷却、可用模型），不复刻 CPA 自身面板。
- **缓存与刷新资格**：usage event 写入、auth-index lookup、Codex observation 和 model aggregation 由 `cpaUsageRepository` 持有；price index 的 channel/catalog/builtin 合并与 TTL 由 `cpaPricingRepository` 持有。credential refresh 使用数据库 token/expiry/revision 短租约，进程内 singleflight 只作优化，不能替代跨进程 CAS；owner 失败/取消会释放租约，joiner 只等待 revision。
- **额度金额估算**：Codex 的 5h/7d 窗口从同一 usage 响应头分别推进本地观察区间；月窗口以及 Claude、Kimi、Antigravity、xAI 的 5h/7d/月窗口按额度刷新快照建立区间。只有覆盖面等于凭证整体用量的窗口才参与估算——Claude 仅 `five_hour`/`seven_day` 聚合窗口，Opus/Sonnet 等模型或应用子限额保持纯展示，避免用子集百分比去除全模型聚合成本；同时仍要求百分比、重置时间、周期齐备并启用 usage stream，5h 至少需要 2 个百分点增量，长窗口至少需要 3 个百分点。`quota_observed` 的旧 7d `secondary_*` JSON 可读，首次新观察写入时迁至按周期存储的 `windows`；界面按资源池拆分展示精确 5h+7d 双窗口，并按「池优先」排序，内联额度内优先保证每个池有一个代表窗口，其余进入 `+N`。
- **Codex 重置卡**：重置卡随额度刷新一并读取——同一次刷新里由 Codex 适配器先 GET `/wham/usage`、再 GET `/wham/rate-limit-reset-credits`，结果写入额度快照的 `reset_credits`（仅保留 available、未过期，按过期升序），界面直接从已同步的凭证数据渲染，不再有独立的查询/请求；读取失败写入 `reset_credits_failed` 标记，界面显示“上次刷新未能读取”而不是伪装成无卡。消费仍为二次确认 + 固定卡 ID + 全局唯一领取记录（account + credit 的 SHA-256），POST 前用实时列表重新校验最早卡、消费成功后立即刷新额度；读取类调用（provider GET，含额度/卡片/auth-files 同步）统一带 3 次有界重试（250ms 退避），写操作（消费 POST、凭证开关 PATCH）绝不自动重试。实例级自动使用默认关闭，且**依赖「凭证自动管理」**（只有它的巡检会按周期刷新额度与重置卡；设置界面在依赖未开启时直接禁用该开关，服务端在归一化与运行时同样强制该约束）。它不再单独定时扫描，而是在该实例的 runtime 周期里**跟在额度刷新/巡检之后**执行，候选直接取自刷新刚写入的快照（每张卡消费前仍实时复核一次，失败只跳过该张），仅消费未来 30 分钟内的卡。
- **Claude 重置次数（cedar_ember）**：协议与 CPA 官方管理中心一致，全部经 CPA `api-call` 代发，且必须带 `User-Agent: claude-cli/2.1.280 (external, cli)`（否则上游判 `ineligible_reason=surface` 且不返回 grant）。读取不新增请求：Claude 适配器把现有 usage 调用改为 `/api/oauth/usage?cedar_ember=1`，同一响应解析额度窗口与 `cedar_ember` 块，写入快照 `claude_reset`；块缺失/畸形写 `claude_reset_failed`，不影响额度。解析从严：任一 grant 畸形、ID 重复或时间戳非法即整块作废，缺失的可用性布尔按拒绝侧默认。消费 `resetCPAClaudeCredential(credentialID, grantID)`：实时读 profile 取 org UUID → 实时读状态做阻断检查（不合格/冷却/暂停/不可用/用尽/未开始/已过期/需先触限）并要求 grantID 等于**排除本地已有领取记录后**上游的下一张 → 写唯一领取记录（`org + grant + 消费前 resets_left` 的 SHA-256，用掉一次后 resets_left 变化即自然生成新键）→ POST 一次 `/api/organizations/{org}/reset_rate_limits`。`reset`/`already_used` 记为已兑现；明确拒绝（含 429/401/403）证明未扣次，删除领取记录；网络中断、无法识别的响应，以及领取记录已写入但状态更新随请求中断而失败的情形，都记为未结并在 10 分钟内用**原 request_id** 重试（上游去重），过窗后锁定。任何一次成功的额度刷新若发现该 grant 的 `resets_left` 已低于领取时的值，自动把 pending/uncertain 结算为已兑现。实例级“自动使用重置卡”开关同时覆盖 Codex 与 Claude：在同一 runtime 周期里，对 30 分钟内到期且当前可用的 grant 自动领取一次（uncertain 不自动重试）。
- **重置领取表泛化**：`cpa_codex_reset_attempts` 更名为 `cpa_reset_attempts`，新增 `provider`/`request_id`/`grant_id`/`resets_left` 与 `credential_id` 索引；启动时 Ent 建新表后，同一事务内把旧表行以 `provider=codex` 搬入并删除旧表（重复 credit_key 跳过，失败整体回滚、下次启动重试）。
- **网络安全**：仅允许 HTTP(S)，拒绝 URL userinfo、query/fragment、非同主机重定向及 HTTPS→HTTP 降级；请求有超时和响应大小限制；实例级跳过证书校验默认关闭并在表单、状态区持续警告。

**涉及模块**：`internal/ent/schema/cpa_*.go`（及生成代码）、`internal/objects/cpa.go`、`internal/server/biz/cpa*.go`、`internal/server/biz/cpa/**`、`internal/server/gql/cpa.graphql`、`internal/server/gql/cpa.resolvers.go`、`frontend/src/features/cpa/**`、`frontend/src/routes/_authenticated/cpa/index.tsx`、`frontend/src/locales/{en,zh-CN}/cpa.json`。

### 2.5 OpenAI 弱网关流终止兼容（已移除）

自用补丁 `080458db` 已于 2026-09-30 移除。该补丁原本针对 CCRNB 的 `muse-spark-1.2` 等个别上游缺少 `finish_reason` 与 `[DONE]` 的情况，但会改变所有 OpenAI Chat Completions 流式输出的收尾行为。

现已恢复原有流式转换，删除全局收尾包装器及其专属测试，不再依据 usage 自动合成 `finish_reason` 或补发 `[DONE]`；既有结束标记转换、上游完成信号识别与不完整流处理保持不变。

### 2.6 2026-08-27 unstable 跟进合并（本次决策）

**来源**：`upstream-tmp/unstable@a037c0bf`（相对 `v1.0.0-beta7` 共 62 个未发行提交）；本地合并目标 `unstable@ef70812b` 额外包含自用 Docker workflow 提交。

本次在隔离分支 `merge/unstable-20260827` 上完成手工整合，再由正式 merge commit 更新 `自用`，避免在 `自用` 上直接解决冲突。主要取舍如下：

- **保留自用能力**：API Key Pool 显式模式、含初次请求的 RetryCount、失败次数/最近错误持久化、Key 导入导出/批量测试/主动 AutoCheck、渠道 cooldown、Codex Simulation，以及 README 的无广告行为和自用 Docker workflow。
- **采用官方凭证生命周期**：统一 API Key 管理入口、单凭证自动禁用与恢复、OAuth credential sentinel、临时/永久/cron 禁用、凭证全部不可用时的渠道禁用、凭证恢复时的渠道恢复，以及 `auto_disabled_at` 人工/自动状态区分。
- **统一失败处理**：渠道级 API Key 规则先匹配；规则或命中的全局 Key Pool 策略拥有本次凭证失败，未匹配时才回退渠道级 disable/cooldown；自用持久化状态继续记录诊断信息，同一失败不重复计数或重复发送 webhook。
- **移除旧 ProviderQuota 配置**：接受 beta9 数据迁移删除 `settings.providerQuota`，同步移除无业务读取方的 Go/GraphQL/前端字段；ProviderQuotaStatus、CPA 配额刷新与 usage stream 保留。
- **Responses 流**：采用官方 terminal status、重复 terminal 防护、资源边界和 `llm.ErrStreamIncomplete`；保留自用显式 `doneEmitted`、兼容网关 `[DONE]` 成功终止、工具调用 `tool_calls` finish reason，并保证统一 DONE 最多一次。
- **验证边界**：GraphQL 管理操作使用 `RequestTimeout`，四类渠道测试使用 `LLMRequestTimeout`，HTTP 层仍以 LLM 超时作为硬上限；CPA quota checker、定时刷新、并发限制及 usage stream 均保留。

### 2.7 2026-09-13 对齐官方 v1.0.0-beta10

**来源**：官方发行 tag `v1.0.0-beta10@939b2bc0`；隔离集成分支 `merge/beta10-20260913`。当前自用代码已经包含旧 `a037c0bf` 前的上游内容，因此本次实际吸收 `a037c0bf..v1.0.0-beta10` 的 62 个正式发行提交，不跟进 `beta10..unstable`。

- **新增官方能力**：模型目录后端热更新、模型级 endpoint protocol routing、渠道模型价格导入导出、Responses WebSocket、usage cost、ZenMux（含视频）与 Command Code 渠道、OAuth/Command Code 配额展示、API Key 列表分页和请求/流转换修复。
- **保留自用能力**：Key Pool 显式模式与服务端状态、渠道级 API Key 规则、渠道 cooldown、Codex Simulation、CPA 管理、弱网关流保守收尾、5174 开发端口及自用 Docker workflow。
- **凭证与设置整合**：`ChannelSettings` 同时保留自用 `apiKeyPool`/`codexSimulation` 与官方 `modelProtocols`/Command Code `providerQuota`；后者是 beta10 新增的 Command Code 配额 Cookie，并非此前 beta9 删除的旧 OpenCode workspace/cookie 配置。敏感 Cookie 继续只对 `write_channels` 权限返回并在日志中脱敏。
- **并发与状态整合**：渠道更新同时保留 API Key 运行状态防回写、Pool→single 清规则、Codex Simulation 类型迁移，以及 Command Code 身份/配额 Cookie 的乐观并发保护；错误处置采用单次失败单一责任维度，凭证规则优先，渠道 cooldown 作为未匹配凭证策略时的 fallback；手工状态更新仍清理 cooldown 和自动失败状态。
- **生成与迁移**：以合并后的 Ent/GraphQL 源 schema 重新生成代码，保留 CPA 实体、自用渠道字段、beta9 一次性迁移标记和 legacy 渠道类型归一化，同时吸收 beta10 的 schema default 过滤与索引修复。
- **无广告硬约束**：`atlascloud`、`qiniu`、`qiniu_anthropic`、`fenno` 不进入 Ent/GraphQL/前端可选枚举，不恢复其图标和文案；仅保留旧数据库/备份兼容映射与回归测试。README 不恢复赞助横幅，官方 `docker-unstable.yml` 也不恢复。

### 2.8 2026-10-09 对齐官方 v1.0.0-beta11

**来源**：官方发行 tag `v1.0.0-beta11@b8bb3421`（相对 beta10 共 138 个提交）；集成方式为先在 `merge/beta11-base` 上 `git revert ad5b5eec`（#2453），再把它合入 `merge/beta11-20261009`。不跟进 `beta11..unstable`。

重叠项取舍（2026-10-09 用户确认）：

1. **System One（#2524/#2607 ↔ 3.14）**：采用上游类型化协议（`state`/`questions`/`answers`）、`typesafe` 渠道类型、默认模型与渠道测试格式；`RequestTypeSystemOne` 统一为 `systemone`。**放宽**上游「该格式只能给 typesafe 渠道」的限制：任意渠道仍可挂 Jev 兼容的 `typesafe/systemone` 端点（后端 `validateEndpointsForChannelType` 与前端 `getConfigurableApiFormatsForChannelType`）。删除自用 `llm/system_one.go` 与透传 transformer。
2. **上游自报模型（#2509/#2533 ↔ `dec1c5b4`）**：请求执行改用上游 `upstream_model_id` 与 `llm/modelname`；删除自用 `request_executions.response_model`、`PersistenceState.UpstreamResponseModel`、流式捕获中间件及请求列表里的宽松比较徽标（改用上游审计图标）。**保留** CPA 请求监控的模型一致性审计（`cpa_usage_events.response_model`、`model-mismatch.ts`）。
3. **自动禁用（#2453 ↔ 2.1/2.2/3.11）**：整体不引入（已 revert）；保留自用 Key Pool、全局 `AutoDisableChannel`/`AutoDisableAPIKey`、持久化失败计数、渠道冷却与单一归属。今后同步上游时该区域会持续冲突。
4. **额度路由（#2448/#2562）**：采用上游三模式两阶段路由与一次性设置迁移，删除旧 `quota_enforcement_settings` 前端；自用 `WithChannelCooldownFilterSelector` 保留在额度闸门之前。
5. **重试（#2469/#2478 ↔ 3.1）**：采用上游；Key Pool 多 key 重试分支同时识别 HTTP 429 状态码，`RetryCount` 总请求数语义不变。
6. **Cline（#2495 ↔ 3.21）**：按 2026-09-30 决定采用上游，清理 `598fc29e` 的检查器、估算金额、绿色进度条覆盖、类型与 i18n。
7. **额度显示（#2419/#2417/#2612 ↔ 3.10/3.22）**：渠道额度采用上游归一化与统一进度条；CPA 胶囊组件与估算不受影响。渠道名列同时显示上游额度路由图标与自用冷却/Key Pool 徽标。
8. **执行密钥（#2480/#2550）**：采用上游；请求详情页在自用 3.15 结构（`last: 20`、全局 execution ID 选择、空状态判断）中加入密钥后缀/序号、上游模型审计与执行级响应头。
9. **Responses 流**：采用上游终止/响应头/自定义工具改动，保留自用兼容网关 `[DONE]` 成功终止；新增 `completedByProviderDone`，使该终止后仍继续消费源流，迟到的传输错误不被吞掉（同时满足上游 `ProviderDoneBeforeSemanticTerminalPreservesLateSourceError` 与自用 provider-DONE 测试）。
10. **其他**：侧边栏改为上游 `config/nav-items.ts`，补回 CPA 菜单；管理端 GraphQL 迁到上游 `adminGraphqlGroup` 并保留 `LLMRequestTimeout` 硬上限；广告渠道（`qiniu*`/`fenno`/`atlascloud`）继续排除；`resetChannelFailure`/`resetAPIKeyFailure` 对未注入 `AbstractService` 的服务实例直接返回。
- **待办**：#2542 页面标题栏响应式按用户要求单独处理（CPA 页迁移到 `PageHeader`）。
- **验证**：`go build ./...`、`go vet`、`go test ./internal/...` 与 `llm` 模块测试通过；前端 `node --test` 294 项通过；`tsc` 在改动区域无新增错误（仓库原有大量既存类型错误）。

### 2.9 2026-11-03 对齐官方 v1.0.0-beta12

**来源**：正式发行 tag `v1.0.0-beta12@2b1a0f93`（相对 beta11 共 **141 个提交**，612 个上游变更文件）。在干净的 `自用@a6f04afb` 上以 `git merge --no-commit --no-ff` 整合，不跟进 `beta12..unstable`；用户指定增强号 `0.6.10`。**用户于 2026-11-03 明确确认发版、push 与编译：以合并提交及同名 tag 发布，通过 `docker-selfhosted.yml` 构建 linux/amd64 镜像；不部署、不重启服务。**

- **采用发行能力**：Codex PAT 兼容入口、Responses HTTP/WS 独立端点与有界续接、流终止/交付确认/记账分离、原生 Images、Vertex 项目/区域绑定、多 Key 选择策略、渠道级重试与响应超时、Claude Code 服务端审查、Antigravity 分池路由、额度状态 webhook、统计性能和安全依赖升级。
- **自用凭证与自动处置保留**：Key Pool 显式模式、失败计数/最近错误持久化、CAS、批量管理、主动 AutoCheck、全局 Key 策略、渠道 cooldown、单次失败单一归属与 Codex Simulation 不变；不恢复 #2453。上游同名 `channel_apikey_state.go` 的选择状态另存为 `channel_apikey_selection_state.go`，不覆盖自用状态写入。
- **重试优先级**：全局关闭门禁优先；Pool 的 `RetryCount` 仍为总请求数（减一后作为重试次数），且不超过可用 Key 数减一；Pool 未配置时先继承渠道级重试数，再回退全局值。Pool 多 Key 429 换 Key 的行为保留，非 Pool 采用上游显式 opt-in 429 同渠道重试。
- **设置与绑定保护**：上游 `updateChannelSettings` 扩展至自用 Pool/模拟及渠道重试/超时字段；共享前端 mutation fragment 保留自用凭证、运行态、冷却、限流与覆盖配置。Vertex 始终保留完整 project/key/region 三元组，删除/保留最后一 Key 走自用 CAS；不接受普通文本导入无绑定 Key。
- **其他自用能力保留**：CPA 后端、实体源 schema、前端及路由无直接变更；模型精确规则注入、渠道借价匹配、执行详情 `last:20` 与选择保持、RequestExecution 跨项目权限、OpenCode Zen 三协议与匿名/工具身份、强制上游流式对象同步、Gemini thought signature 最后 chunk、Responses 网关 `[DONE]` 及迟到传输错误处理继续保留。System One 不收窄为上游有限类型白名单。
- **削减与本地配置保留**：广告渠道 `atlascloud`/`qiniu*`/`fenno` 不恢复；README 赞助/推广、官方 Docker Hub 与 unstable 发布 workflow 不恢复；自用固定列宽与断点布局、5174 端口、air 配置、自用 Docker workflow 和官方 Release fork 守卫保留。安全 overrides 汇入现有 workspace，保留构建脚本许可；Docker 同步正式版基础镜像但继续复制 workspace。
- **生成与迁移**：运行 `make generate`；保留 CPA、冷却与 legacy 广告渠道迁移，采用上游移除 Wafer 的启动前清理，并复用现有表存在性检查。只运行隔离测试数据库，不操作实际数据库；生产升级前必须备份。
- **验证**：根模块 `go test ./...` 与 `cd llm && go test ./...` 全通过；前端 449 通过、1 跳过、0 失败。新增设置/Vertex/GraphQL 实际操作与 Pool 重试优先级回归通过。完整前端类型检查仍有错误：同依赖下升级前 HEAD 为 215，本次为 192，按文件与 TS 错误码计数无新增；未运行构建、lint、浏览器 E2E 或部署。

决策与代价详见 [beta12 正式发行对齐与自用增量保护](.agents/notes/implemented/process/2026-11-03-beta12-release-integration.md)。

### 2.10 2026-11-15 对齐官方 v1.0.0-rc.4

**来源**：正式 tag `v1.0.0-rc.4@824427782241086f3a3632c5e451cdfd0d62c819`。从 `自用@008ca08e` 使用 `git merge --no-commit --no-ff` 整合；共同基线为 beta12，吸收 115 个提交、858 个上游变更文件，39 个原始冲突文件均已解决。增强号按本次批准方案保留 `0.6.12`。**整合阶段只授权合并和验证；用户随后批准合并提交，并明确确认同名 tag、普通 push 与自用 Docker 镜像编译发布，不包含部署或生产迁移。**

- **插件与凭证并发**：保留自用 CAS/批量管理/运行态，插件凭证事件在成功 CAS 且外层事务提交后按新旧快照差异发布；回滚、CAS 失败重试与无变化批次不重复发事件。自用及普通密钥管理 GraphQL 入口显式要求 `write_channels`，防止只读插件通过密钥导出/测试等绕过字段级凭证保护。
- **请求与路由**：采用上游请求级设置快照、插件 hooks、额度 backpressure 最后回退、HTTP/2 重试和终态持久化；保留 Key Pool 总请求数、已尝试 Key 集合、冷却过滤、Codex 模拟顺序、Stream/StreamOptions 镜像及既有流终止保护。新增回归确认普通与负载均衡额度回退都不重新引入冷却渠道。
- **CPA 与目录**：FX 保留 CPA 调度及 usage stream；GraphQL schema helper 同时注入 CPA/Plugin，共享事务 helper 豁免 CPA 创建/更新/刷新/开关/重置等网络操作。模型目录按上游改为按需短 TTL，删除不再存在的 Catalog 周期任务注册，不能把旧 Catalog 与 CPA 生命周期函数整体照搬。
- **前端**：采用新版导航与分区设置，在管理/网关组补回 CPA；吸收模型别名预览、Antigravity URL 选择及共享 footer，保留自用 URL 归一化、Pool→single 确认、Key Pool 面板与自动处置配置。关闭后的行清理由可取消 effect 负责，避免旧 timeout 清理新弹窗。
- **价格**：汇率同时应用于精确匹配、分级借价、手动采用、批量匹配及新增卡片；继续保护手动来源、借价提示和旧 schedule 清理。新增执行实际价格 helper 与更新闭包的回归，不只检查 UI 字符串。
- **依赖和生成**：pnpm 10.34.5 重算 lock 并通过冻结安装；保留 workspace overrides/allowBuilds。Ent/GraphQL 重新生成，同时包含 CPA、Plugin/PluginStorage、Trace.last_request_at 与 DeepSeek quota enum，路由树保留 /cpa。重复生成校验稳定。
- **削减与发布**：广告渠道、Zen 及旧 disabled-keys 弹窗不恢复，兼容迁移保持；README 无推广，官方 Docker Hub/unstable workflow 不恢复。官方 Release 的 frontend/goreleaser/desktop 及独立 desktop-release 的 build/notes 都保留或补齐 upstream-owner 守卫。5174/strictPort、air 和自用 Docker workflow 不变。
- **验证限制**：未运行 lint/build 或桌面打包，也未操作桌面/浏览器。完整前端类型检查有既存错误；仅本次本地差异的 whitespace 检查通过，完整发行差异含上游原样设计技能打包 JS 的 3 处尾随空白，未改写其内嵌字符串。

决策记录：[rc.4 正式发行整合与自用功能保护](.agents/notes/implemented/process/2026-11-15-rc4-release-integration.md)。

### 2.11 2026-12-04 对齐官方 v1.0.0-rc.5

**来源**：正式发行 tag `v1.0.0-rc.5@32e476e1c79a548997d7501976c162e94a81afc3`（相对 `v1.0.0-rc.4` 共 **71 个提交**，639 个上游变更文件）。合并前保留本地 `441acd63`（Key Pool 多策略重试排除修复，见 §3.26），并以 `253794a3` 完成挂起的 `bfa1476f` 回退；在干净的 `自用@253794a3` 上使用 `git merge --no-commit --no-ff upstream/v1.0.0-rc.5` 整合，39 个初始冲突文件已全部解决，不跟进 `rc.5..unstable`。工作树版本设为 `v1.0.0-rc.5+azusa.v0.6.13`（整合提交 `e423cdc9`）。

- **单 Key 额度自动禁用（`#2995`）与定时启停（`#3050`）融合**：按确认同时吸收两项能力并继续排除 `#2453`（`apiKeyAutoDisableMode`、批量规则 mutation 与旧弹窗）。`internal/ent/schema/channel.go` 补齐 `auto_disable_expires_at`（可空时间列）；`DisabledAPIKey` 并存自用 `FailureCount`/`LastFailedAt` 与 `QuotaDisabled`；`channel_apikey_quota.go` 改走渠道分片锁 `svc.channelAPIKeyOpsLock(snapshot.ID)`。
- **状态归属与人工禁用保护**：手动禁用或命中 Key Pool 失败规则接管 `QuotaDisabled` 密钥时清理 `QuotaDisabled` 并移交所有权，`publishAPIKeyStateChanges` 在同时间戳 `QuotaDisabled` 状态翻转时仍派发 `credential.disabled`。全密钥不可用自动禁用与密钥恢复均避开人工已禁用渠道（`Status == disabled && AutoDisabledAt == nil`）及定时自动禁用窗口（`isScheduledAutoDisabled`），并在状态转移时互清残留的 `AutoDisableExpiresAt` 与 `CooldownUntil`。`ChannelService.RegisterScheduledTasks` 注册全部 4 个定时任务；`webhook_notifier.go` 透传动态 `TriggerType` 并保留 `Trigger.Action`。
- **SystemOne 与广告渠道策略**：保留常规渠道（含 `anthropic`）挂载 Jev 兼容 `typesafe/systemone` 端点的能力，同时同步上游排除纯 OAuth 渠道 `codex` 与 `github_copilot`（`#3001`）。从新增 `model_pricing_extractor.go` 及其测试中移除 `TypeQiniu`/`TypeQiniuAnthropic`，保持无广告硬约束。
- **价格、模型与凭证界面**：`UpdateChannelSettingsInput` 并存自用 Key Pool/Codex 模拟/重试/超时与 `SyncModelPrices`（`#3038`）；`CreateModelWithPriceEdits` 保留新建模型默认精确匹配规则注入（§3.18，`#3067`）；价格弹窗在 `#3060` 默认汇率基础上保留 `findCatalogPriceMatch` 分级借价与来源提示（§3.19）。`channels-action-dialog.tsx` 同时保留 Claude Code OAuth 已存凭证保护（`#3061`）、Pool 模式保护及 `scheduledDisable`；修复 `channels.ts` 共享 fragment 三方合并错位；`channels-availability-dialog.tsx` 集成 `CronPicker` 定时启停与自用 API Key 规则编辑器。
- **路由、GraphQL、流转换与 CI**：`routes.go` 采用支持 `BasePath`（`#3058`）的 Playground 路由并保留 `POST /graphql` 的 `LLMRequestTimeout` 硬上限；`graphql.go` 采用展开 fragment 的 `skipGraphqlTransaction`（`#3059`）并保留全部 CPA 网络操作与 `checkChannelAPIKeys`；`NewTestChannelOrchestrator` 增加 `channelService != nil` 判空守卫。OpenAI 入站流转换统一采用 `isReasoningSignatureEvent`（`#2721`/`#3035`）。新增 `.github/workflows/community-plugins.yml` 的 `dispatch` 任务补齐 `github.repository_owner == 'looplj'` 守卫；README 保持无赞助横幅。
- **迁移与验证**：`make generate`（重复运行校验和稳定）、`make generate-openapi` 与 `pnpm install --frozen-lockfile` 通过。新增 `rc5_migration_test.go` 验证缺少 `auto_disable_expires_at` 及 6 张新表（插件调度/托管表、请求体分块去重）的 `rc.4` 库升级后保留 CPA、密钥池与冷却状态；根模块、`llm`、桌面模块 `go test ./...` 全通过，社区插件单测 75 通过，前端单测 563 通过（1 跳过），`tsc` 在改动文件零新增错误。**注意：`#2999` 请求体分块去重前向兼容历史行，但生产升级前必须完整备份数据库。**

决策记录：[rc.5 正式发行整合与自用功能保护](.agents/notes/implemented/process/2026-12-04-rc5-release-integration.md)。正式提交前 `git log` 的分支比较仍指 `253794a3`，当前整合用 `git diff HEAD` 与 `MERGE_HEAD` 审核。

### 2.12 2026-12-15 对齐官方 v1.0.0-rc.6

**来源**：`v1.0.0-rc.6@8f5504661e0ab10e84956e34d2abceafe38e22dc`。与 `自用@717f5d21` 的共同基线为 `32e476e1`；上游新增 64 个提交、537 个文件变更（附录 G）。使用隔离工作树及 `git merge --no-ff --no-commit` 处理 23 个初始冲突文件，不重写历史。

- **凭据与重试**：吸收 Vertex API Key 和服务账号混用（#2855）。轮询、固定、黏性策略和同渠道重试均按凭据引用选取；服务账号与项目绑定的 API Key 分开存储。继续用自用分片锁、乐观锁与失败状态，保留最后一个凭据、人工禁用、定时禁用、冷却和额度禁用归属保护。未恢复 #2453 的旧配置入口。
- **实时与路由**：吸收 OpenAI / 百炼 Realtime（#3051）、Responses WebSocket 优先设置（#3079）、Gemini Interactions（#2839）及更新定时启用规则（#3143）。实时成功事件与原有请求共享失败计数清理；实时设置与 Key Pool、Codex 模拟、超时、重试等互不覆盖。保留非流式候选回退和 Gemini Base URL 规范化。
- **渠道与价格**：吸收 Mistral Studio / Vibe、图片上限及配额（#3162）。继续允许普通渠道挂载 Jev 兼容端点，保留 OpenCode Go Decisions、Bitwarden 表单保护、目录分级匹配、手动借价及来源提示；系统币种未知且无已存汇率时禁止直接套用价格（#3184、#3196）。
- **权限与迁移**：RequestExecution 复用父请求策略；通过请求关联检查成员范围，缺失可用过滤器时拒绝。Ent 新增 Mistral 渠道及配额枚举。旧 Realtime 端点迁移到渠道设置；备份恢复仍兼容历史 Zen 和移除过的供应商。保留 CPA、无广告渠道与自用发布工作流约束。
- **验证**：已按仓库规则同步 Go 1.27.5 并执行 `make generate`、`make generate-openapi`。增加混合 Vertex 凭据池重试、Realtime 设置与自用字段双向保留、实时成功计数清理回归。根模块、`llm` 和桌面模块分别执行 `go test ./...` 通过；前端单测 652 通过、1 跳过；社区插件 217 通过。相同依赖下，`tsc --noEmit` 与整合前的自用源码均有 190 条诊断，按文件、报错源码行、列及错误码核对无新增。

## 3. 自用修改 — 小修改

### 3.1 Key Pool RetryCount 语义调整（`91de02a2`）

`RetryCount` 重新定义为「同一渠道一次尝试的**总请求数**（含初始请求）」，而非纯重试次数：

- `SameChannelRetryLimit` 返回 `max(RetryCount-1, 0)`，即除去初始请求后的重试次数。
- `NormalizeAPIKeyPoolSettings` 拒绝 `RetryCount < 1`。
- 补充规范化与重试上限测试。

### 3.2 本地开发配置（`2d7237ea`）

- `.air.toml`：构建命令改为 `go build -o ./tmp/axonhub ./cmd/axonhub`。
- `frontend/pnpm-workspace.yaml`：允许 `@swc/core`、`esbuild` 构建脚本。
- `frontend/vite.config.ts`：开发端口改为 **5174** 并开启 `strictPort`（避免与默认 5173 冲突）。
- `frontend/pnpm-lock.yaml` 同步更新。

### 3.3 自用版本号（`a80d2b89`）

- `internal/build/VERSION` 设为 `v1.0.0-beta8+azusa.v0.1`（详见第 5 节版本号约定）。
- 创建 git tag `v1.0.0-beta8+azusa.v0.1`。

### 3.4 移除 AtlasCloud 渠道类型

自用分支不需要 AtlasCloud 渠道，已从**可选渠道类型**中完整移除：

- Ent schema 渠道 enum 不再包含 `atlascloud`（`make generate` 重新生成 Ent/GraphQL/前端 schema）。
- 后端端点映射、前端配置（`config_channels.ts`/`config_providers.ts`）、图标组件与中英文文案同步移除。
- **旧数据兼容**：保留 `channel.LegacyTypeAtlascloud` 与 `NormalizeLegacyType`，旧数据库行和备份文件中的 `atlascloud` 值在启动迁移与恢复时自动归一化为 `openai`，历史数据零丢失。

### 3.5 合并回归修复（2026-08-28）

2026-08-27 unstable 合并（见 2.6 节）引入三处回归，均已修复：

1. **AtlasCloud 被合并重新引入**：渠道 enum 冲突解决时整体采纳上游列表，把此前已移除的 `atlascloud` 带了回来。已按 3.4 节再次移除；教训：enum/枚举类冲突必须逐值核对自用移除清单。
2. **Beta9 数据迁移每次启动重复执行**：构建版本 `v1.0.0-beta8+azusa.vX` 永远低于迁移版本 `v1.0.0-beta9`，semver 门禁形同虚设。修复方式：迁移成功后在 `systems` 表写入一次性完成标记（`data_migrate_v1_0_0_beta9_done`），后续启动检测到标记即跳过；清理失败不写标记、下次重试；标记读取失败则 fail-open 继续幂等清理。不提升版本号、不改历史迁移版本语义。
3. **`apiKeyRuleActionInFlight` 判断错误且缺少 claim/release 生命周期**：合并后映射中无人写入条目，并发守卫在生产中永不触发。已恢复上游「存在即进行中」语义：规则动作执行前 claim（值 `false`），完成后 release；并发成功将值改写为 `true`（streak 已重置）；动作失败时保留内存 streak 记忆并释放 claim。

### 3.6 ProviderQuota 范围说明

「移除 ProviderQuota」仅指**渠道级旧配置** `settings.providerQuota`（OpenCode Go workspace ID + 认证 Cookie，已无业务读取方，beta9 数据迁移安全清除）。以下均为**当前功能，继续保留**：

- 全局配置 `conf.ProviderQuota`（`provider_quota.check_interval` / `warning_check_interval_ratio`）；
- ProviderQuotaStatus 实体与配额感知负载均衡；
- CPA 管理与 usage stream。

### 3.7 自用版本发布（`v1.0.0-beta8+azusa.v0.3`）

- `internal/build/VERSION` 设为 `v1.0.0-beta8+azusa.v0.3`，包含 3.4～3.5 节的 AtlasCloud 再移除与合并回归修复。
- 创建 git tag `v1.0.0-beta8+azusa.v0.3` 并推送，触发镜像构建；自用 Docker 镜像通过 `docker-selfhosted.yml`（`workflow_dispatch`）在 `自用` 分支触发，镜像 tag 为 `v1.0.0-beta8_azusa.v0.3`。
- 上游最新发行版仍为 `v1.0.0-beta7`（beta8 尚未发布），故发行基线不变、仅递增增强号。

### 3.8 清理 Qiniu/Fenno 广告渠道

上游 #2188 将 Qiniu 与 Fenno 作为可选渠道带入本分支，但它们属于本分支不保留的广告渠道。此次清理覆盖 Ent/GraphQL enum、前端创建列表/provider 配置、批量导入提示、双语文案、Fenno 图标资源和后端专用 transformer/model fallback；不删除用户已有的渠道行或凭据。

旧类型在启动时于 Ent schema migration 之前自动归一化，并在备份恢复（新建与覆盖同名渠道）时使用相同映射：

| 旧值 | 通用类型 | 实际协议 |
|---|---|---|
| `qiniu` | `openai` | OpenAI 兼容 / Chat Completions |
| `qiniu_anthropic` | `anthropic` | Anthropic Messages |
| `fenno` | `openai_responses` | OpenAI Responses |
| `atlascloud` | `openai` | 既有 legacy 兼容规则 |

迁移只改写渠道类型，保留 `base_url`、凭据、模型、设置、标签、备注和自定义 endpoints。无自定义 endpoints 的渠道按新通用类型解析默认能力；Fenno 不再使用第三方 Codex 专用 transformer，而使用标准 OpenAI Responses transformer。对应 API 参考文档中的 Fenno 示例也已移除。版本号、tag 和发布基线不因本次工作树清理单独变更。

### 3.9 CPA 额度估算跨服务重启保持连续

修复 Codex CPA 额度金额估算在 AxonHub/air 重启后丢失的问题。原实现每次启动生成随机 collector session，首条新 usage event 会覆盖旧 baseline，后续 quota refresh 又会把没有 `estimated_*` 字段的新快照写回 `quota_data`。

- `CPAInstance` 新增内部 `usage_collector_id`，同一数据库中的同一 CPA 实例跨服务重启和 worker 重建复用稳定 identity；旧实例启动时幂等回填，并尽可能采用已有唯一的旧 observation identity。
- collector 启动从 `cpa_usage_events` 按 `auth_index` 恢复最新 event ID，月度 refresh 不再因内存 checkpoint 从 0 开始而重建错误 baseline。
- `Secondary*` 与 `EstimateCollectorSessionID` 的历史 JSON key 保持不变，但语义改为稳定的本地 collector identity；7d `reset_at`、连接来源变化或 usage stream ownership 切换会重新建基线，同一 7d reset 下的百分比回退与重复/乱序事件按非单调样本处理，不污染 7d interval。
- 同窗口、同 reset、同 identity 且没有新区间结果时保留最后一次有效估算；5h primary 窗口的刷新/归零不影响 7d 金额估算。跨周期或跨 ownership 边界不保留旧金额，不放宽 3% 本地区间与定价覆盖率保护。
- 不改 GraphQL 契约，不把完整 quota response headers 写入 usage event；当前已被旧实现覆盖的历史估算只能从覆盖前备份恢复。

对应决策记录：[CPA 额度估算跨服务重启保持连续](.agent/notes/implemented/bug-fix/2026-09-02-cpa-estimate-survives-restart.md)。本次仅修复行为与持久化兼容，不单独修改版本号、tag 或发布基线。

### 3.10 额度显示胶囊布局优化

- 额度估算胶囊从额度条内部移到右侧作为独立元素，避免估算金额挤压主额度条和剩余额度进度轨道。
- `QuotaCapsule`、多窗口 `+N` 触发器、CPA 紧凑汇总胶囊与溢出 Popover 统一使用不收缩的额度条布局。
- CPA 汇总与 Popover 的额度列改为按内容宽度布局；小屏幕 Popover 允许横向滚动，长窗口名称不会压缩额度条。
- 新增结构回归断言，覆盖单窗口、估算值、多窗口和 CPA 汇总路径；本次不涉及后端或 GraphQL 契约。

### 3.11 渠道处置单一归属与 Codex 5h/7d 估算隔离（`v1.0.0-beta10+azusa.v0.6`）

- **统一渠道与 API Key 自动处置责任边界**（commit `b711d28f`）：单次失败严格单一归属，有凭据且命中渠道/全局 API Key 规则时归属凭据生命周期，未命中才回退至渠道级策略，清除旧有的双重判定与冗余计数。
- **隔离 Codex 5h 重置与 7d CPA 额度估算**：7d observation 状态机收紧 re-anchor 条件，仅在 collector 变更、7d `reset_at` 改变或首建基线时重新锚定；同一 7d reset 下的百分比回退与重复/乱序事件按非单调样本处理并保留 high-water 基线，防止 5h primary 窗口归零导致 7d 金额估算被误清空。
- 对应架构决策记录：[统一渠道失败单一责任归属](.agent/notes/implemented/simplification/2026-09-13-exclusive-channel-failure-owner.md)、[隔离 Codex 5h 重置与 7d CPA 额度估算](.agent/notes/implemented/bug-fix/2026-09-13-cpa-estimate-window-isolation.md)。发布版本递增为 `v1.0.0-beta10+azusa.v0.6`。

### 3.12 支持 OpenCode Zen 渠道（`v1.0.0-beta10+azusa.v0.6.1`；已由 v0.6.11 移除变更取代）

- 新增原生 `opencode_zen` 渠道类型，支持通过单一渠道使用 OpenAI Chat Completions、OpenAI Responses 与 Anthropic Messages 三种协议。
- 后端实现免费层指纹与请求体协调（流式强制升级、`bash`/`read` 工具补齐、自定义工具保留），支持 `Bearer public` 运行时回退与单个用户自定义 API Key。
- 前端支持三种协议切换、动态模型获取与高级设置中模型协议映射维护。
- 对应架构决策记录：[OpenCode Zen 渠道](.agents/notes/implemented/feature/2026-09-18-opencode-zen-channel.md)。版本号递增为 `v1.0.0-beta10+azusa.v0.6.1`。

### 3.13 CPA 快照同步的幽灵 auth-file 清理（`a37dd2bb`）

- 内存态快照与已被管理端移除的 CPA auth-file 视为不存在，本地凭据执行硬删除，不再留下无法使用的占位文件。
- 实例缓存随 settle 刷新，`/cpa` 主动轮询 credentials 与 overview，窗口重新聚焦前不再显示陈旧行。

### 3.14 TypeSafe System One（Jev）端点（`1ca05f9f`）

> **2026-10-09 beta11 起已被上游 #2524 取代**：协议改为上游类型化实现，仅保留「任意渠道可挂 `typesafe/systemone` 端点」这一放宽，见 2.8 节第 1 条。下文为历史记录。

- 新增 `typesafe/systemone` 渠道格式与公开端点 `POST /v1/systemone`，把 TypeSafe System One 原生评估协议（`state` + 类型化 `questions` → 结构化判定与概率）作为一等请求类型接入路由、transformer、pass-through、trace 与用量统计。
- `state`、`questions`、答案与未知扩展字段保持不透明透传，仅按模型映射改写顶层 `model`；上游以渠道 API Key 走 Bearer 认证，TypeSafe 的 input/output token 计入统一用量模型。
- System One 必须命中显式配置的端点，绝不回退到 chat / responses / messages；协议为非流式，流式请求被拒绝；该端点按非消息形处理，不创建对话 trace。
- 前端 API 格式选项、cURL 生成以及中英文 API 参考文档同步；System One 响应体视为有效内容，避免空响应判定重试有效评估。
- 对应架构决策记录：[TypeSafe System One 端点](.agents/notes/implemented/feature/2026-09-21-typesafe-system-one-endpoint.md)。

### 3.15 请求执行详情、强制流式与渠道列表修复

- **请求执行详情选择与 payload 空状态**（`162af5f2`）：执行列表改用服务端 `last: 20` + `CREATED_AT ASC` 获取最新记录并保持时间正序；当前执行以全局 execution ID 而非数组下标保存，刷新时保留仍存在的选择；`totalCount` 显示真实总数并在截断时提示可见范围。`execution-display` 统一处理 payload 是否已记录与 falsy JSON 序列化，`false`、`0`、数组不再被误判为空响应（空对象继续兼容外部存储 GC 标记），请求体/请求头/响应体接入中英文空状态。对应决策记录：[请求执行详情选择与 payload 空状态](.agents/notes/implemented/bug-fix/2026-09-21-request-execution-detail.md)。
- **上游强制流式在请求对象被替换后丢失**（`c96eed4d`）：`PersistentOutboundTransformer.TransformRequest` 在包裹 transformer 返回后把生效的 `Stream`/`StreamOptions` 镜像回 pipeline 持有的请求对象，修复 OpenCode Zen 强制上游流式（配合渠道 transform options 的副本替换）被 pipeline 判为非流式、进而把上游 SSE 当 JSON 解析的问题。对应决策记录：[上游强制流式在请求对象被替换后丢失](.agents/notes/implemented/bug-fix/2026-09-21-forced-upstream-stream-request-replacement.md)。
- **渠道列表凭据与冷却字段**（`5a949f07`）：渠道列表基础查询补齐 `credentials` 与 `cooldownUntil`/`cooldownErrorCode`/`cooldownErrorMessage`，使列表视图的 Key Pool 状态与冷却徽标有数据。
- **OpenCode Zen 渠道 Chat 格式选择**：创建或编辑渠道时，前端为当前支持的模型显式保存所选的 Chat、Responses 或 Messages 格式；原先选择 Chat 会清除协议设置，使 Responses/Messages 客户端按入站格式直连错误的上游端点。已有 Chat 渠道需重新保存一次以写入明确的协议设置；不按模型名称写死出站格式。

### 3.16 Codex 周/月额度估算的窗口身份漂移与区间保留

修复 CPA Codex 凭据的周/月额度美元估算在同一周期内反复丢失的问题；上一轮的 collector identity 与 high-water 基线保持不动，本次收紧窗口身份与区间继承的判定。

- **窗口边界容忍漂移**：`sameQuotaReset` 由秒级完全相等改为 5 分钟容忍（`cpaQuotaResetTolerance`，与自用 CPA 插件的 reset 归一桶一致）。上游对未锚定窗口报浮动 reset，且同一 7d 窗口来自 usage 响应头与 WHAM 快照两个来源，秒级漂移不再把同一窗口判成新周期、不再重置 baseline 与 `estimate_*`。
- **无 duration 的旧记录需快照确认**：legacy `x-codex-secondary-*` 形态无法区分 5h 与 7d，只有在凭证快照里存在同 reset 的 7d 窗口时才被采纳，消除 5h 重置改写 7d 观测的路径。
- **无观测时保留区间而非清空**：usage stream 关闭、worker 未运行、月度 `used_percent` 缺失或 collector 尚未落任何事件（checkpoint event id 为 0，此前会以 0 为锚点算出偏高的金额）时，同窗口的 `estimate_*` 与最后一次 `estimated_*` 继续保留；以 0 为锚点的历史行在下次刷新自愈重锚。只有真实换代才清空。
- **月度区间容忍百分比抖动**：只有跌幅满 3 点（真实重置或 grant）才重锚，上游取整造成的 1–3 点回退只推进区间端点；同时补齐 group/period/reset 一致性判断。
- **区间端点只跟随 high-water 采样**：新增 `quota_observed.secondary_checkpoint_event_id`（JSON 字段，无 Ent schema/生成代码变更）记录最新已持久化事件用于拒绝重放/乱序；`secondary_latest_event_id` 恢复为「区间末端」语义，回退样本不再让其前进，同一窗口内估算金额不再持续变小。
- **`previous` 与继承按窗口身份判定**：窗口身份 = 同槽位 id **或**同资源组，再叠加同周期与同 reset；槽位迁移（窗口换 wire slot）与上游改名（additional limit 的 `limit_name` 变化会让 Group 变而 id 不变）都能沿用同窗口前值并继承金额，同时不同组之间不会互串。collector identity 轮换、真实 reset、真实 grant 依旧清空并从新周期重新出现。不改 GraphQL 契约、3% 本地区间与定价覆盖率保护。

对应决策记录：[Codex CPA 周/月额度估算的窗口身份与区间保留](.agents/notes/implemented/bug-fix/2026-09-25-cpa-estimate-window-identity.md)。本次仅修复行为与持久化兼容，不单独修改版本号、tag 或发布基线。

### 3.17 CPA 多窗口额度金额估算（`c632a065`）

- **按窗口独立观察**：`quota_observed` 新增 `windows[]`，每个周期各自保存 collector、baseline、high-water 与 checkpoint；旧 7d `secondary_*` JSON 读取时原地迁移，首次新观察写入即切到新结构。usage 采集器按 `(instance, auth_index)` 记录 checkpoint，重放/乱序样本只推进 checkpoint，不动区间端点与估算金额。
- **双来源区间**：Codex 的 5h/7d 从同一 usage 响应头分别推进本地区间（`precise-header-delta`）；月窗口以及 Claude、Kimi、Antigravity、xAI 的 5h/7d/月窗口按额度刷新快照建立区间（`refresh-delta`）。
- **估算范围收紧**：只有覆盖面等于凭证整体用量的窗口参与估算——Claude 仅 `five_hour`/`seven_day` 聚合窗口，Opus/Sonnet 等模型或应用子限额保持纯展示，避免用子集百分比去除全模型聚合成本；其余前置条件（百分比、重置时间、周期、usage stream、定价覆盖率）保持不变。
- **界面**：胶囊与展开行按窗口展示估算徽标；同一资源池的精确 5h+7d 双窗口拆分展示，并按「池优先」排序，内联额度内优先保证每个池有一个代表窗口，其余进入 `+N`。
- 版本号递增为 `v1.0.0-beta10+azusa.v0.6.3`。

### 3.18 新建模型自动注入模型 ID 精确匹配规则（`28819bc0`）

模型页新增模型后，若未配置任何关联规则，该模型在 `selectModelCandidates` 中会返回空候选（模型已 enabled 时不会回退渠道直选），表现为「模型创建了但请求无可用渠道」，必须手动补一条「模型 ID 精确匹配」规则才可用。

- **统一在服务端注入**：`biz.CreateModel` / `biz.BulkCreateModels` 在写入前调用 `withModelCreateDefaults`，仅当该模型**最终不会有任何有效规则**时注入 `{type: "model", modelID: {modelId: <模型ID>}}`：
  - 调用方自带规则（`associations` 非空，含 `channel_model` 精确指向别名）→ 原样保留，不追加；
  - 该 developer 在系统设置的「Developer Rules」里有**启用中**的可继承规则（`channel_model` / `channel_tags_model`）→ 不注入，保持既有渠道集合。此类模型本来就可路由，注入一条 priority 0、匹配所有渠道同名模型的规则只会**静默扩大**路由与计费面；规则全部被禁用时（请求期 `MatchAssociations` 会跳过 disabled）仍按"无有效规则"处理并注入。规则指向的渠道当前被禁用/删除属于渠道侧状态，不在创建期判定，保持 developer 配置的原始意图。
  - 显式关闭继承（`disableDeveloperSettingsInheritance`）或没有可继承的 developer 规则 → 注入。
- **规则 ID 原样**：注入的 `modelId` 使用与 `model_id` 完全相同的字符串（仅用 `TrimSpace` 判空），因此规则永远能匹配自己的模型 ID，不会因前后空格与落库值漂移。
- **不写穿调用方**：注入返回 settings 副本，批量创建按行使用本地副本，调用方传入的 `[]*CreateModelInput` 与其中的 `associations` 不被注入流程修改（既有校验仍会原地把空的负载均衡/粘性策略归一化为 `default`）。
- **只作用于创建**：`UpdateModel` 不注入，用户在「Manage Association」里清空规则后不会被悄悄加回来；备份恢复走 Ent 直写路径，恢复出的历史规则原样保留。
- **影响面**：单个创建对话框（此前发送空 `associations`，现由后端补齐）、GraphQL `createModel`/`bulkCreateModels` 调用方、以及批量添加对话框（本身已带规则，无行为变化）。已启用的旧模型不会被补齐；规则为空的旧模型只能在「Manage Association」里手动补一条规则（编辑对话框原样提交既有规则，不会补齐）。
- 版本号递增为 `v1.0.0-beta10+azusa.v0.6.4`。

### 3.19 渠道模型价格对话框的分级目录匹配与借价提示

价格目录（`providers.json`）只做精确 id 匹配时，渠道里按上游写法填写的模型名（仓库自带默认模型即有 `zai-org/GLM-4.6`、`Qwen/Qwen3-Coder-480B-A35B-Instruct`）拿不到价格，只能手填。

- **分级匹配**（`frontend/src/features/channels/utils/price-model-match.ts`）：候选按 `exact` → 去掉路径前缀（取最后一段）→ 去掉思考力度后缀（`max`/`xhigh`/`high`/`medium`/`low`/`thinking`，只剥一次；qwen 的 `-max` 守卫与 `internal/server/orchestrator/auto_reasoning_effort.go` 对齐）→ 前缀与后缀同时去掉 的顺序查找；同一候选内优先当前渠道类型对应的 provider，其余按 provider id 排序；只有至少一个有限正数 token 单价的目录条目能作为价格来源（0 价/无价条目不会被当成价格）。
- **大小写不敏感**：目录 id 全小写，而渠道模型名保留上游写法，因此比较时两侧折叠小写、查找串先 `trim`（保存的模型 ID 仍是渠道自己的 ID）。以 `config_channels.ts` 的 245 个字面量对真实 `providers.json` 实测：命中 85 → 95（+10，0 丢失）。
- **借价语义**：非 `exact` 命中时整表替换价格项并清空价格日程（`exact` 命中保持既有合并行为），避免沿用上一个模型的费率；卡片提示「价格来自：<目录模型>，请核对」，provider 与转换方式放在 hover title。
- **手动选价**：折叠在「手动选价」按钮后（按钮带手动采用计数），可从任意有价目录条目把价格复制到渠道支持的模型，一键匹配对已手动采用的模型跳过；来源提示与手动采用状态在关框、换渠道、服务端价格重载、导入时清空。
- **提交**：`f426b33a`（分级匹配、借价提示与手动选价）、`dc98cbd3`（对话框压缩重构与文案拆分）；目录匹配的大小写不敏感修复随本版本发布。

### 3.20 自用分支不在 fork 上运行官方 Release 流水线

推 `v*` tag 会触发从官方继承的 `.github/workflows/release.yml`（goreleaser）：它要跨平台编译全部产物十几到二十几分钟，最后把 Homebrew formula 推到**上游作者的** tap（`.goreleaser.yml:107-113` → `owner: looplj / name: homebrew-axonhub`）。本 fork 没有 `HOMEBREW_TAP_GITHUB_TOKEN`，回退用的 `GITHUB_TOKEN` 对该仓库无写权限，于是每次都以 `homebrew formula: could not update "Formula/axonhub.rb": ... 403 Resource not accessible by integration` 收尾，并留下一个 Draft Release。

- **守卫**：`jobs.goreleaser.if: github.repository_owner == 'looplj'`（与 `helm-chart.yml` 既有的同款守卫保持一致）。官方仓库照常发布；自用 fork 上该 job 直接 skipped，不再消耗 runner 时间、不再产生 Draft Release。
- **不影响自用产物**：自用镜像仍由 `.github/workflows/docker-selfhosted.yml` 构建并推送 GHCR，与 tag 一起构成自用发布流程。
- **不单独修改版本号**：纯 CI 守卫，不改变任何产物内容，随下次自用发布带上（同 3.16 的处理方式）。

### 3.21 Cline 配额刷新不再扫描消费账本（`598fc29e`）

> **2026-10-09 beta11 起已按决定改用上游 #2495**，本节自用实现已清理，见 2.8 节第 6 条。下文为历史记录。

- **限流修复**：Cline Pass 配额检查保留用户身份、套餐阈值、余额和 `/api/v1/users/me/plan/usage-limits` 请求；不再分页读取 `/api/v1/users/{id}/usages`。原流程会在已获取官方 5h/7d/30d 比例后因账本 429 使整次刷新失败、旧快照继续显示。改动仅作用于 Cline quota checker，不改对话转发、其他提供商或 GraphQL mutation 契约。
- **数据来源与缺失语义**：窗口使用比例、状态和重置时间以官方 usage-limits 为准；官方字段不完整时保持未知，不再用账本补算。套餐 `/plans` 仍提供各窗口的成本上限，余额独立展示。停止拉账本后不再提供精确已用金额、credits、账本条数及 `usage_fetch` 元数据；无账本数据不能写成零成本。
- **展示取舍**：Cline 配额行保留窗口名称、使用率、时间进度标记与原有行内金额位置，Cline 进度条固定绿色；其他提供商颜色逻辑不变。已用金额以官方比例 × 套餐上限估算，并明确标为「约」、只显示两位小数；比例或上限缺失时不展示估算。官方百分比可能已取整，因此估算值不能替代原账本的精确金额。
- **验证与发布边界**：Cline 回归测试覆盖完整/部分官方限额下不请求账本、缺失字段不伪造及成本不可用；`go test ./internal/server/biz/provider_quota -count=1` 通过。本地单次直连官方 usage-limits 返回 HTTP 200、未触发 429；开发页面已检查估算金额与绿色进度条。该单次结果不保证后续永不限流，也未作为全局手动刷新落库的验收。本次不单独更新版本号、tag 或镜像。
- **后续同步决定（2026-09-30，用户确认）**：不为 `598fc29e` 提交上游 PR。上游已于 2026-09-23 合入 [#2495](https://github.com/looplj/axonhub/pull/2495)（`487c2341`）：保留账本作为补充金额来源，账本失败不再导致整次配额刷新失败，并将每页条数提高到 200。下次同步包含该修复的正式 release 时，采用上游实现，不再重放或保留 `598fc29e` 这套自用修改；其配套 Cline 测试、金额估算、颜色覆盖、类型及 i18n 调整一并按上游实现清理，并更新本节。当前代码先保留，不立即回退，也不为此单独跟进 `unstable`。

### 3.22 CPA 凭据列表额度条右侧恢复预估额度胶囊（`6cb61961`）

- **样式恢复**：将 `EstimateBadge` 导出并更新为圆角药丸胶囊（`rounded-full`），保持与剩余百分比视觉风格一致；悬停展示已用估算金额。
- **布局与防挤占**：额度条第二列宽度固定保持 `267px` 绝不挤占；预估额度胶囊放置在额度条右侧第三列槽位，且与 `+N` 溢出按钮在同一位置支持 flex 横向并排排列。

### 3.23 自用新功能：CPA 模型一致性审计、请求监控样式与管理页紧凑页头

- **CPA 模型一致性审计**（`dec1c5b4` 中保留的部分）：`cpa_usage_events.response_model` 记录 CPA 上报的上游自报模型（CLIProxyAPI `25f40d8c`/`e9463ff5` 起提供），CPA 请求监控在模型列用与请求列表相同的审计图标标出状态：一致（绿勾）、不一致或请求失败（红色三角）、未上报（淡灰问号）。比较使用 `frontend/src/lib/model-mismatch.ts` 的宽松归一化（去前缀/大小写/thinking 后缀/`-latest`/日期快照）。请求执行侧的同类功能已改用上游 #2509/#2533（见 2.8 节第 2 条）。
- **CPA 请求监控表格样式**：与请求列表一致（圆角表格、粘性表头、行动画、ID+状态徽标、Tokens 总计/输入/输出、读缓存命中率、`yyyy-MM-dd HH:mm:ss` 时间）。
- **CPA 管理页紧凑页头**（`414c9f84`）：实例选择、可用/异常统计胶囊与「添加 CPA」并入页面标题栏；实例健康以状态点表示，详情悬停在「可用/总数」胶囊上；删除入口移入编辑对话框；视图切换右置到提供商筛选行。后续计划迁移到上游 #2542 的 `PageHeader`。

### 3.24 OpenCode Zen 匿名推理与工具兼容修复（`87a1e5d5`、`b52f51aa`）

- **匿名推理入口与客户端身份**：`public` 请求改写到 `https://opencode.ai/inference/v1`（用户 Key 与自定义地址不变）；三种协议共用 `identity.go` 的 OpenCode CLI 身份（User-Agent、四个 session header、稳定 project），不再发送 `x-opencode-request`；finalizer 从请求初始化时保存的私有 `requestIdentity` 恢复已选 Key，修复真实用户 Key 被误回退为 `public`。
- **官方工具与别名**：按原生协议补齐 MIT 许可官方 OpenCode 的 `shell/edit/glob/grep/read` 工具（`opencode_tools.json`，来源见 `OPENCODE_LICENSE.md`）；与官方保留名冲突的客户端工具改用 `axonhub_*` 内部别名，响应中还原为客户端名称；Responses 的自定义工具与 namespace 同样保留。详见 [OpenCode Zen 渠道](.agents/notes/implemented/feature/2026-09-18-opencode-zen-channel.md)。

### 3.25 RequestExecution 跨项目读取修复

- **问题**：`RequestExecution` 原本没有 ent Policy，持有 `read_channels` 的 service account key 可经 `channels { executions }` 读取任意项目的请求 URL、请求头与请求体（上游 `SECURITY.md` 将跨项目读取列为漏洞范围）。
- **修复**：策略与 `Request` 一致——API Key 需要 `write_requests` 且只能读本项目；项目成员沿用 Request 的个人 Key 可见性规则（`memberVisibleRequest`）。只有 `read_channels` 的 key 查询 `channels { executions }` 时与 `channels { requests }` 一样返回 FORBIDDEN。
- **不改动**：渠道可见范围（`read_channels` 仍可读全部渠道，见上游 #2565）以及代理、覆盖规则的显示保持上游原样。
- 回归测试：`internal/server/gql/admin_graphql_apikey_execution_visibility_test.go`。

### 3.26 Key Pool 多策略重试排除修复（`441acd63`）

- **问题**：渠道多 Key 选择分发到六种策略（粘性、随机、固定、优先级、普通轮询、成功轮询）后，池内重试虽然在 `outbound.go` 标记了 `ExcludeChannelAPIKey`，但新策略选择器未读取该排除集合，导致失败 Key 在达到禁用阈值前仍可能被同一次请求的重试重复选中。
- **修复**：多 Key context provider 保留原策略首选，仅当首选落在本次请求的排除集合中时调用 `channel_apikey_retry.go` 进行请求内备用挑选（不写回粘性缓存或共享游标、不触发全局禁用）；编排层在首次准备池内重试、刷新渠道前锁定重试预算上限，防止异步禁用后的渠道刷新吃掉最后一个备用 Key 的重试机会，并在候选耗尽时可靠进入渠道切换或失败路径。
- 决策记录与回归测试详见 [Key 池策略与请求内重试排除兼容](.agents/notes/implemented/bug-fix/2026-11-19-key-pool-strategy-retry-exclusion.md)、`internal/server/biz/channel_apikey_retry_test.go` 与 `internal/server/orchestrator/key_pool_strategy_retry_test.go`。

### 3.27 权重优先自适应负载均衡策略（`b7219135`）

- **调度与冷却语义**：新增 `weight-adaptive` 策略，以渠道权重为健康态排序优先级（健康层固定 3000 分，冷却层落在 `(0, 500]`，均严格高于限流耗尽惩罚 `-10000`）。仅在离开失败渠道或耗尽重试时提交渠道-模型粒度退避冷却（`1m → 2m → 4m → 8m → 15m` 封顶，30 分钟空闲自动重置），冷却期内并发老会话不重复叠加阶梯；冷却到期后由新会话以单飞试探租约探测恢复，老会话继续遵循粘性策略。
- **覆盖范围与前端**：后端接入对话编排器、Realtime、Responses 健康记录与测试器，并支持系统级/模型级/API Key 模板与 Profile 配置项及中英文文案。`01dd56aa` 补齐按渠道实际模型粒度追踪冷却键。
- **降级会话粘性与同权重随机初始路由（`54430d44`）**：仅在 `weight-adaptive` 策略生效（不改动其他策略或通用渠道排序）：
  - `Trace`/`Thread` 缺失或指向其他模型渠道时，按 `(project, apiKey/user, model)` 作用域推导稳定粘性键（优先显式 `prompt_cache_key`，其次前导系统/首轮用户消息前缀指纹；兼容字符串与 multipart text 并忽略 `CacheControl`），以独立每请求 `stickyKeySlot`（`ForkRequest` 自动隔离）及 `axonhub:routing:previous-channel:v1:sticky:<hash>`（30 分钟滑动 TTL，客户端取消保留，执行后终态失败才清理且 `ChannelID==0` 不误删）保持多轮会话粘性；强制单渠道选择器（Playground/测试器/指纹检测）跳过降级粘性读写。
  - Responses `previous_response_id` 续接无显式 `prompt_cache_key` 时跳过增量消息哈希，并在 `weight-adaptive` 中提前固定原属渠道（有状态续接强制保底不被随机截断，完整历史续接按粘性策略复用原渠道并保留同行回退）。
  - 同分同权重健康候选在初始路由时按每次排序随机打散（高权重仍严格优先于低权重，冷却层优先尊重关联优先级），避免固定顺序偏向或因渠道重载顺序变化导致突发漂移。
- **验证**：`go test -race ./internal/contexts/...`、`go test -race ./internal/server/biz -run 'Sticky|PreviousChannel'`、`go test ./internal/server/orchestrator/...` 及新增 `-race` 专项回归全部通过。

### 3.28 公开模型可用性状态页与混合自动发现（`1b2805bb`、`7655592c`、`e7600df3`、`7141282e`）

- **被动探测与查询**：新增独立 `model_probes` 表（`probe_key` + `timestamp` 唯一索引，4 天 GC 保留，含旧结构自动清理迁移），按 5 分钟 UTC 窗口被动统计终态 API 请求，独立于渠道探测配置；查询端提供匿名只读接口 `GET /public/model-status`（支持 `1h`/`6h`/`12h`/`24h`/`3d` 展示窗口），通过 24h SQL 热度预聚合 + `ProbeKeyIn` 精准加载与 singleflight 缓存防放大，兼容 `*dialect.DebugDriver`。
- **混合模式与统一设置**：支持模型卡显式开启公开展示、高频自动发现、自定义排序、隐藏模型与查询时无损别名重定向（支持显式带前缀卡终态消歧与严格写校验）；前端新增免登录 `/status` 页面及与模型管理页共用的统一设置弹窗。

### 3.29 模型卡多入口别名（`a739b38c`、`7141282e`）

- **统一入口路由与校验**：`ModelSettings.Aliases` 支持为单张模型卡绑定最多 50 个入口别名（单条 ≤ 256 字符、禁控制字符），覆盖 `CreateModel`/`BulkCreateModels`/`UpdateModel`/目录导入/备份恢复的全局主 ID 与别名唯一校验；写锁顺序统一为 `systems` → `models` 防止并发死锁。
- **缓存与接口暴露**：`ModelCacheService` 维护独立于 TTL 的 `aliasToPrimary` O(1) 索引与受影响键精确刷新，主卡缓存陈旧时自动重载；`/v1/models`、`RetrieveModel`、API Key 白名单、价格回退模板与公开状态页均按主 ID 优先、别名次之规则暴露与归因。

### 3.30 测试场 Dubias 模型指纹检测（`ef82ef56`）

- **能力与接口**：引入 `github.com/Ikaleio/dubias/sdk/go v0.4.0`，在管理端新增 `POST /admin/playground/fingerprint` SSE 接口，懒加载参考库并经内部编排器并发/串行采样 3 轮挑战后离线计算模型置信度排名；前端 Playground 新增一键指纹检测弹窗与流式进度展示。

## 4. 官方差异 — 相对官方发行 tag v1.0.0-rc.6

本次从 `自用@717f5d21` 整合官方 `v1.0.0-rc.6@8f550466`（合并提交 `05de04f9`）。取舍见 §2.12，64 个发行提交见附录 G；整合后发布 `v1.0.0-rc.6+azusa.v0.6.15`（`b4242d00`）与 `v1.0.0-rc.6+azusa.v0.6.16`（`dcf6ed24`），本轮基于同一官方基线发布 `v1.0.0-rc.6+azusa.v0.6.17`。

rc.5 记录：当时从 `自用@253794a3`（保留 `441acd63`，回退 `bfa1476f`）整合官方 `v1.0.0-rc.5@32e476e1`，取舍见 §2.11，71 个正式发行提交见附录 F。整合提交 `e423cdc9`，后续自用版本为 `v1.0.0-rc.5+azusa.v0.6.14`。

以下 rc.4/beta12/beta11/beta10 为历史记录，不代表当前整合目标。

rc.4 记录：当时从 `自用@008ca08e` 整合 `v1.0.0-rc.4@82442778`，取舍见 §2.10，115 个正式发行提交见附录 E，合并提交 `35245033`，发布 tag `v1.0.0-rc.4+azusa.v0.6.12`（`9dec3c6b`）。

beta12 记录：当时以 `自用@a6f04afb` 整合官方 `v1.0.0-beta12@2b1a0f93` 的 141 个已发行提交，取舍见 2.9 节，完整清单见附录 D。所有自用功能与削减约束继续有效；上游关于 System One 类型限制、渠道表格横向滚动和历史广告枚举的测试按自用契约调整，而不为通过测试恢复被删内容。本次发布以同名 git tag 标识，通过自用 Docker workflow 编译并推送 GHCR；构建是否成功以对应 Actions run 为准。

以下 beta11/beta10 内容为历史升级记录，不代表当前基线。

本次合并前 `自用` HEAD 为 `414c9f84`。官方 `v1.0.0-beta11`（`b8bb3421`）相对 `v1.0.0-beta10` 新增 **138 个提交**，除 #2453（已 revert）外全部吸收，重叠项取舍见 2.8 节；明确忽略 `v1.0.0-beta11..unstable` 的未发行提交。下文 beta10 部分为上一轮记录。

主要官方变化（beta11）：额度可配置路由与统一额度显示、System One / OpenAI Decisions / MiniMax 图像 / 百炼 Responses / ModelScope 图像、请求执行记录密钥后缀/序号与上游模型审计、请求与响应头持久化、安全修复（请求体上限、OIDC Host、伪造客户端 IP）、JWT 续期、可自定义侧边栏、新 logo 与多项流式/转换修复。

---

beta10 记录：本次合并前 `自用` HEAD 为 `14f27870`。官方 `v1.0.0-beta10`（`939b2bc0`）相对旧缓存基线 `a037c0bf` 新增 **62 个提交**；本次仅对齐发行 tag，明确忽略 `v1.0.0-beta10..unstable` 的未发行提交。

主要官方变化：

- **渠道与目录**：新增后端 catalog 热更新、模型级 protocol routing、渠道价格 JSON 导入导出、ZenMux/Command Code 渠道及配额、OAuth 配额展示。
- **请求与转换**：新增下游 Responses WebSocket、跨格式请求契约补全、usage cost、流中断分类、deadline 上报、OpenAI/Anthropic/Gemini 多项兼容修复。
- **数据与安全**：修复 SQLite 默认值误重建、请求索引命名、OIDC snake_case claims、用户删除时归档个人 API Key，并升级相关依赖。
- **前端体验**：API Key 选择器分页、100 行分页、HTTP 非安全上下文复制兼容、对话框移动端高度修复、渠道轮询错误降噪及图片 Playground。

### ✅ beta10 冲突决策记录

1. **渠道枚举逐值合并**：采用 `zenmux*` 与 `commandcode*`；拒绝重新加入 `atlascloud`、`qiniu*`、`fenno`。生成后的 Ent/GraphQL 枚举不含广告类型，旧值只存在于启动迁移、备份恢复及回归测试。
2. **渠道设置并集**：自用 `apiKeyPool`、`codexSimulation` 与官方 `modelProtocols`、Command Code quota 设置共存；统一 API Key 管理对话框继续作为入口。
3. **更新并发边界**：同一次渠道更新同时保护服务端 API Key 状态、ZenMux management key、Command Code quota Cookie、模型协议和 Codex Simulation 类型切换，不允许局部设置覆盖其他设置。
4. **自动处置链路**：继续使用自用持久化 failure state 与统一 action 入口，避免回退到上游旧内存计数实现；官方新增 webhook/恢复行为通过现有通知与缓存刷新边界吸收。
5. **迁移安全**：保留 beta9 完成标记、CPA schema、自用 `cooldown_until`/`auto_disable_state`，并吸收 beta10 schema default 过滤；Ent 仍启用 drop-column，生产升级前必须备份数据库。
6. **发布与工作流**：版本提升为 `v1.0.0-beta10+azusa.v0.5`；保留自用 Docker workflow，不恢复官方 unstable/Docker Hub 发布路径。README 继续无赞助横幅。

## 5. 版本号约定与基准规则

本仓库为 axonhub 自用版，版本号基于官方版本号追加增强后缀：

```
<官方最新发行版版本号>+azusa.v<增强版本号>
```

### 基准规则（2026-08-18 定）

- **基准版本**：始终为上游仓库**最新发行版（release tag）**的版本号，以发行版代码为主。
- **未发行代码**：官方 `unstable` 上超出最新发行版的提交**忽略**（不合并、不作为基准、不计入差异清单重点），除非用户明确要求跟进。
- **增强部分**：`azusa.v0.x` 为 build metadata（SemVer 规范中不参与版本比较），保证官方发布新版本时更新检查始终正确。
- **递增规则**：自用功能/修复发版的增强号及幅度由用户决定，没有固定步长；纯跟进官方发行且没有新增自用功能时，可以保留增强号（2026-11-15 本次方案）。正式发布时 VERSION 与完整同名 git tag 对齐；未提交整合可先更新 VERSION，不据此自动创建 tag。
- **跨官方版本（2026-10-09 定，2026-11-15 补充）**：增强号**不归零**；可按用户批准保留或继续递增。完整版本已因官方部分改变，Docker 新版本标签不冲突，SemVer 忽略 `+azusa` 元数据。
- **上次发布状态**：`2026-12-26` 发布 `v1.0.0-rc.6+azusa.v0.6.16`（`dcf6ed24`，整合提交 `05de04f9`，含公开模型状态页、模型卡多入口别名与 Dubias 指纹检测，基线 `v1.0.0-rc.6@8f550466`），同名 tag 已推送，`docker-selfhosted.yml` 构建成功并发布 `ghcr.io/moyucharm/axonhub:v1.0.0-rc.6_azusa.v0.6.16` 和 `latest`（digest `sha256:4c1486a5cda9a4b1fe93f3a2a67863ef8497232fed827f007b7a5812698b7bef`）。此前一轮为 `2026-12-23` 的 `v1.0.0-rc.6+azusa.v0.6.15`（`b4242d00`，Run `51296794976`）。

### 官方新发行版发布时的升级流程

```
1. 以官方新发行版（如 v1.0.0-beta8）代码为基准
2. 重放/合并自用功能（Key Pool 自动化、Codex 模拟、渠道冷却、本地配置等；官方 #2180/#2156 与本分支功能重叠，需逐项评审取舍）
3. 更新版本号为 <新发行版>+azusa.v<x>：internal/build/VERSION + git tag + 重新触发镜像构建
4. 更新本文件（DIFF.md）：基线信息、差异清单、附录 A/B
```

- **已确认的 Cline 升级取舍**：新 release 包含上游 #2495（`487c2341`）时，采用官方配额实现，舍弃自用 `598fc29e` 及配套展示调整，不重放该提交、不提交相关 PR；具体范围与时机见 §3.21。

### 生效路径与约束

- **生效路径**：本地/CI 构建经 `//go:embed VERSION` 与 Dockerfile 注入；正式发布经 goreleaser `{{ .Tag }}` 注入。
- **注意**：`VERSION` 文件只能包含纯版本号（代码用 `strings.TrimSpace` 后直接经 semver 解析），不可加注释。

## 附录 A：合并前自用独有提交清单（`upstream-tmp/unstable..自用`）

| 提交 | 类型 | 说明 |
|---|---|---|
| `2d7237ea` | chore(dev) | 本地开发配置（air/端口/workspace） |
| `22d22a56` | feat(channels) | Key Pool 自动化与 Codex 模拟（后端） |
| `15986258` | feat(channels) | Key Pool / Codex 管理 UI 与文档 |
| `5220cea5` | feat(system) | API Key 自动禁用策略配置 UI |
| `2986e9e9` | feat(frontend) | Key Pool 管理 UI 改进 |
| `30da18a0` | feat(channels) | 渠道冷却持久化与自动处置核心 |
| `8253fa48` | feat(api) | 冷却 GraphQL 数据链路 |
| `747ffca6` | feat(orchestrator) | 冷却路由过滤与测试流量隔离 |
| `531ff9d2` | feat(frontend) | 冷却 UI 与 i18n |
| `91de02a2` | fix(keypool) | RetryCount 总请求数语义 |
| `a80d2b89` | build | 自用版本号 v1.0.0-beta8+azusa.v0.1 |
| `1e9fb8af` | fix | 合并回归修复：beta9 迁移标记、API Key 规则守卫、AtlasCloud 再移除 |
| tag `v1.0.0-beta8+azusa.v0.3` | build | 自用版本号 v1.0.0-beta8+azusa.v0.3（含 3.4～3.5 节修复） |
| `7a7ae1d1` | docs | 新增 DIFF.md 差异记录 |
| `3558b214` | chore | 自用 Docker 构建工作流 + .agent 忽略 |
| `fa04299f` | fix(frontend) | pnpm 10 重新生成 lockfile（Docker 构建修复） |

## 附录 B：本次跟进的官方未发行提交清单（`v1.0.0-beta7..upstream-tmp/unstable`，62 个）

> 本清单记录本次经批准跟进的 `unstable` 未发行代码；正式版本基线仍为 `v1.0.0-beta7`。本地合并目标 `unstable`（`ef70812b`）另包含本地 Docker workflow 提交 `d928a278` 及其合并提交，已按无广告策略保留/删除相应内容。

```
b117c4bc opt: anthropic signature recognization (#2197)
800bb72f feat: unify auto-refresh controls and stabilize list animations (#2198)
4782a14f fix(i18n): change currency code example from RMB to CNY (#2202)
56747471 feat(quota): add Charm Hyper credit balance checker (#2199)
c8de8cf8 fix: align codex quota bar colors (#2166)
6027d959 feat(quota): track OpenCode Go quota via official usage API (#2204)
8597f5ef feat: hide unroutable configured models from public lists (#2215)
d81b4baf fix(trace): only persist explicitly identified traces (#2208)
3b7e8618 fix(responses): harden stream terminal, retry, and resource boundaries (#2196)
fae797d3 feat: add xai_responses channel type (#2212)
d232d343 fix(prompts): Parse project GUIDs in prompt schema (#2200)
31213e36 chore(actions): upgrade workflows to node24 actions (#2219)
d1cde099 fix(responses): preserve image tool_choice without pass-through (#2218)
fc1d27da fix(codex): skip pass-through for unsupported response limits (#2217)
24145b38 feat(requests): add reusable column reordering with drag-and-drop (#2222)
86f9829e feat: persit chunks for failed stream request (#2224)
f58ee08e feat(quota): allow exempting channels from quota filtering (#2214)
7a5a2927 feat: add xAI subscription SSO channel and Responses support for xai (#2225)
e06196a1 feat: provider quota estimate (#2228)
c0233704 feat: add codex missing headers (#2230)
852b8c6f fix(actions): derive unstable version from latest tag (#2231)
baacba6b fix: preserve top-level reasoning tokens from sglang (#2237)
2b4f0f5a fix: escalate nanogpt quota status to exhausted (#2236)
6f9bfc5f fix: fill reasoning context for codex responses lite (#2235)
4476e778 feat(frontend): add sans/serif/mono font options to theme menu (#2234)
8911bf04 chore: remove krill ai sponsor
9fb6f1af chore: minor ui/error optimization (#2238)
f2f80a9f fix: image outbound & override (#2241)
d8be5649 chore: update default docker compose config
f18f66a6 fix: restore meta muse lineup in model catalog (#2258)
86eac3a7 fix(channel): write UTC updated_at when saving model prices (#2257)
7f1e4082 fix(frontend): grant system-level route access to owner users (#2254)
fe74b95f fix(copilot): send Grok models through Responses API (#2250)
e8d1037c opt: gemini channel compatible (#2259)
877ff78b chore: sync model developers data (#2242)
38e36bad feat: introduce unified opencode transformer, close #2240 (#2260)
af423003 feat: GC 支持剥离已存储的请求/响应载荷 (#2246)
ed94329d fix(frontend): correct conversation sidebar height (#2267)
e4bf324d fix: skip postgres monotonic updated_at cleanup (#2266)
a96cc61e fix: use HTTP URL for WebSocket model discovery (#2265)
37eeaacc fix: should reload channels after txn commited, close  #2256 (#2261)
b229aeec fix: forward image parameter in /v1/images/generations (#2251)
92f81b32 fix: double count reasoning token for throughput (#2270)
02639bf5 fix(requests): expose personal key callers to project owners (#2269)
34d344d1 fix: use ping for Responses WebSocket channel tests (#2264)
24e07fb3 fix(requests): honor effective API key scopes (#2277)
27b56634 fix: stabilize auto-refresh list transitions (#2275)
49ade6f2 fix(codex): accept completed JSON Responses from compatible relays (#2243)
37e54737 chore: add Infistar.cc sponsor
29aa13e1 chore: add Infistar.cc banner
aa8e7c81 fix(channels): map ollama_anthropic to the ollama provider (#2299)
ead745c4 chore: sync model developers data (#2295)
970d9676 fix: i18n conversation viewer and tool_choice stat (#2298)
65d767be docs(i18n): clarify storage policy and payload storage copy (#2296)
6e0c2e3e fix: preserve conditional template overrides (#2287)
c2958976 chore: update sponsor layout
f5a13458 chore: update sposor layout
ef8809ff docs(i18n): clarify where store-chunks persists stream chunks (#2306)
32b60edd feat: support Codex alpha search proxy (#2274)
6f729f7c fix: accept boolean experimental flag in provider model schema (#2305)
66b896dd chore: add apikey fun sponsor
a037c0bf chore: add apikey fun banner
```

## 附录 C：本次正式发行对齐提交（`a037c0bf..v1.0.0-beta10`，62 个）

> 这些提交已进入官方 `v1.0.0-beta8`～`v1.0.0-beta10` tag。本分支按 2.7/第 4 节的冲突决策吸收；广告渠道与官方 unstable 发布 workflow 未恢复。

```
833853eb fix(gemini): preserve concrete MIME types for remote media (#2205)
4483c2e4 feat: hot-reload model catalog from upstream via backend (#2263)
de44f460 fix(channels): validate bulk ordering weight input (#2335)
7e07e245 fix(frontend): support clipboard copy on insecure HTTP origins (#2334)
a13d1ef3 feat(frontend): add 100-row pagination option (#2333)
4daf5665 fix: skip spurious default-value changes that trigger SQLite rebuilds (#2331)
189580c5 chore: sync model developers data (#2325)
2bfea194 fix(ui): add viewport height floor to DialogContent (#2328)
48e8b714 feat(channels): support export/import channel model prices as JSON (#2322)
c9ea3207 fix(frontend): trim price inputs before saving channel model prices (#2321)
b62d3bcd feat: auto set prompt cache key from trace id (#2339)
3f54f80b fix: request performance metric accurate (#2341)
94e0d7c7 feat: support add image in playground (#2340)
d856b588 fix: decode snake_case OIDC claims (#2320)
a0b37424 fix: classify upstream stream interruptions and keep latency metrics on failed executions (#2317)
94456c39 fix(frontend): paginate API key selectors and filters (#2346)
dbeed3e6 ci: validate bundled providers.json against its schema (#2315)
5ac75028 feat: return AxonHub cost on usage.cost across API formats (#2300)
16f08fed feat(api): support downstream Responses WebSocket (#2255)
f1d2c8c0 feat: add mine api keys tab, close #2271 (#2349)
67203f83 fix: requests db index name length & rules (#2351)
dfbe2259 feat: unify reasoning effort across protocols and add model endpoint routing (#2330)
f4bbbded fix: dialog double scrollbar introduced in 2bfea194 (#2355)
2f9dd1a9 feat: show codex reset details, close #2301 (#2360)
9b75cbb9 fix(frontend): repair height-constrained scroll layout in mobile dialogs (#2354)
147e6791 fix(codex): strip user field from outbound requests (#2352)
1908ca28 fix: preserve transformed Responses stream events (#2365)
fe268759 fix: dockerfile compitable, close #2367 (#2368)
c2cf9818 fix(anthropic): reject invalid tool input on clean EOF (#2363)
782b9521 feat: add opencode session header, close #2361 (#2369)
0210b151 fix(openai): tolerate object-shaped usage cost (#2373)
db7fe191 Pass the caller's context through the v0.3.0 and v0.4.0 migrations (#2348)
e2b726eb fix(openai): preserve request contracts across transports (#2374)
0e4ac151 fix(openai): prevent zero-status errors from returning HTTP 200 (#2372)
d46fbcf4 fix(images): accept application/json in passthrough mode for /images/edits (#2336) (#2370)
7444f537 fix(anthropic): preserve client cache_control breakpoints to keep prompt cache hits (#2342)
4c4556be fix(trace): stop persisting traces for embedding requests (#2378)
657db7f6 fix(frontend): silence transient channel polling errors (#2382)
7e706c0d fix(frontend): handle empty channel error messages (#2375)
e47fed9d fix(api): report server stream deadlines to SSE clients (#2362)
6742293a feat: add ZenMux channels and quota-aware UI (#2381)
466007e0 fix: window deploy scripts, close #2376 (#2386)
a0850956 fix(openai): complete cross-format request conversion (#2377)
2ed0bc0d fix(frontend): localize model developer selector (#2385)
68cb1b02 docs: move deployment to axonhub-skills (#2388)
0d85ba60 fix: include hy4 models in Tencent catalog (#2387)
fd4158ef fix(openai): merge multiple system messages for strict upstreams (#2384)
541f4452 feat: archive personal api keys when delete user, close #2272 (#2391)
3f4f37b2 feat: fire webhook when api key disabled, close #2380 (#2393)
b2d86fe3 feat: remove cc billing system message for non official channel, close #1932 (#2394)
d3132241 feat: add Command Code channel support (#2392)
6da749a4 fix: propagate OpenCode sessions to custom endpoints (#2389)
db239e0b feat: show OAuth channel quotas (#2366)
834eea2b fix(zai): support GLM-5.2+ reasoning_effort and GLM-5.3 always-on thinking (#2314)
58d7076e feat(codex): support gpt-6-astra (#2399)
96714b42 fix: render image-generation traces without GraphQL errors (#2297)
6c4cbaf1 ci: enable manual unstable Docker image publishing
49bfa63d chore(deps): bump google.golang.org/grpc in /integration_test/gemini (#2404)
cc5b2022 fix(requests): keep API key filter visible without results (#2405)
3ec59d14 chore: sync model developers data (#2412)
f3e89019 feat: add ZenMux native video generation (#2410)
939b2bc0 fix(frontend): preserve channel form focus and onboarding dismissal (#2411)
```

## 附录 D：beta12 正式发行对齐提交（`v1.0.0-beta11..v1.0.0-beta12`，141 个）

> 本清单只包含正式发行范围；取舍及自用保护见 2.9 节。附录 A/B/C 保留为历史记录，不作为本次待重放清单。

```
e863c6fe fix(responses): preserve additional tools across forwarding (#2627)
9ca15ea4 fix(antigravity): report merged 5h and weekly quota windows (#2626)
5659a526 fix(responses): keep tool outputs adjacent to the calls that requested them (#2633)
b6d184a8 fix: count message audio as content in empty response detection (#2634)
18cc192e fix(storage): disable default trailing checksums for S3-compatible object stores (#981) (#2637)
abd5bd73 chore: sync model developers data (#2643)
931fafff fix(codex): honour the user-agent pass-through switch and stop leaking client headers (#2635) (#2638)
8262e95a fix(orchestrator): refresh channel credentials before same-channel retry (#2545)
7a0cfbf4 fix: models association dialog have double vertical scrollbar (#2649)
3cb7e333 fix(images): forward Codex requests through native Images endpoints (#2651)
36364049 fix(responses): retry structured Codex overload failures (#2657)
94cd05b1 feat(responses): add HTTP and WebSocket protocol endpoints (#2656)
cc1c7e5d fix(billing): fall back to model library price when a channel has no price (#2655)
ca3059fe feat(codex): add PAT-compatible Codex provider surface (#2640)
c7573e4c feat(gemini): bind Vertex API keys to projects
490d91bd Revert "feat(gemini): bind Vertex API keys to projects"
f7e60232 fix(responses): restrict websocket ALPN to HTTP/1.1 (#2664)
aec4eff6 fix(codex): size usage-guide tabs to content and align setup examples (#2672)
1c695ac3 fix(responses): surface stale WebSocket failures instead of replaying (#2669)
ae491d69 feat(gemini): bind Vertex API keys to GCP projects and regions (#2673)
3dcfa3ce fix(stream): separate terminal outcome, delivery acknowledgement, and usage accounting (#2659)
de5f9039 fix(codex): preserve third-party channel credentials and catalog (#2675)
afb92c05 fix(stream): preserve delivery acknowledgement after cancellation (#2677)
1dd950d0 fix(stream): require delivery provenance after cancellation (#2678)
a946fca4 fix(stream): preserve delivery capabilities through response decorators (#2679)
697b13a5 feat(anthropic): enable cache for converted requests (#2697)
28cab912 fix(anthropic): normalize managed platform cache control (#2702)
8d3c3865 refactor(anthropic): share cache control slot traversal (#2703)
cbdf9a6d fix(httpclient): recover unterminated final SSE line at stream EOF (#2692)
71bdd328 chore: add new team member (#2716)
f30e3c9b Merge pull request #2667 from EJCrystal/fix/upstream-antigravity-pool-quota
a14d1013 fix(channels): add updateChannelSettings patch mutation (#2699)
090e542e feat(channel): let a channel override the global single-channel retry count (#2660)
c06e896e fix(responses): stop repeating tool call id and name in the arguments done chunk (#2686)
19862baf fix(openai): index streamed tool calls that arrive without an index (#2707)
8bd3e931 fix(openai): drop tool_choice when no tools are sent (#2706)
b7cf0524 fix(metrics): record chat request and token metrics (#2698)
48984732 feat(channel): support typesafe/systemone endpoint for openai channels (#2685)
6250e7d3 ci: Scope Docker GHA cache by arch in workflows (#2712)
1ced7546 chore(deps-dev): bump vite from 7.3.5 to 7.3.7 in /frontend
57f15ffc fix(deps): synchronize compress 1.18.7 across Go modules (#2723)
128e5d7f build: pin Go builder image to 1.27.3 and Alpine 3.24
73151f77 chore(deps): configure Dependabot for all dependency surfaces (#2725)
204644b4 chore(deps): bump github.com/alicebob/miniredis/v2 in / (#2734)
78fd232b chore(deps): bump cloud.google.com/go/storage in / (#2732)
d2e6faee chore(deps): bump github.com/openai/openai-go/v3 (#2731)
ef768894 chore(deps): bump go.uber.org/zap in / (#2729)
b35ced17 chore(deps): bump google.golang.org/genai in /integration_test/gemini (#2728)
49cb7a31 chore(deps): bump node from 22-alpine to 25-alpine (#2726)
ebdf97ef chore(deps): bump github.com/anthropics/anthropic-sdk-go (#2727)
2acd7b9e chore(deps): bump ariga.io/atlas in / (#2735)
9eaf0fb7 chore(deps): bump golang.org/x/sync in / (#2730)
42b9bb6c chore(deps): bump github.com/aws/aws-sdk-go-v2 in / (#2736)
4d2c2edd chore(deps): bump github.com/Masterminds/semver/v3 in / (#2733)
c0e3374c chore(deps): bump vite, @vitejs/plugin-react-swc and @tailwindcss/vite (#2738)
4d4cfb3f chore(deps): bump github.com/aws/aws-sdk-go-v2/feature/s3/manager in / (#2737)
a8a78c5e chore(deps): bump @google/genai in /integration_test/gemini/node (#2739)
03437bb1 feat: add server-side Claude auto-mode reviewer (#2722)
6980148a feat(ui): categorize channels with filter pills and section headers in provider quota popover (#2688)
605b828d feat(requests): show the cache hit rate in the tokens column (#2661)
f8f12109 fix(channels): make channel table responsive on mobile and narrow viewports (#2689)
9c1ea3bf feat(channel): configurable multi-key selection strategies (sticky/random/round-robin/priority/fixed) (#2548)
0d82a8e4 feat(channels): add Cloudflare Workers AI channel type (#2674)
6c137e31 feat(quota): support Synthetic search and weekly credits (#2743)
5b9b2e96 fix(build): restore Corepack and validate Docker builds (#2744)
e06cf9eb feat(provider-quota): remove Wafer quota provider (#2745)
5503b112 docs: document OpenCode V1 and V2 tracing config (#2748)
513a7822 fix: support Claude Code WebSearch through Responses backends (#2750)
847e5919 fix(anthropic): estimate and calibrate initial input usage for Claude Code (#2749)
a7ad1f9b chore(deps): bump zod from 4.3.6 to 4.6.6 in /frontend (#2746)
e6c67fe4 fix(ui): repair provider quota popover grouping and sort (#2751)
3cd5b590 ci: add Go vulnerability scanning (#2753)
1c41403d fix(users): use AutoCompleteSelect for Add User picker (#2752)
07ce14d8 fix(system): raise the per-channel max retry limit to 10 (#2663)
66ad2fc3 chore: sync model developers data (#2693)
532a8032 perf(dashboard): reduce aggregate load (#2755)
0348663b chore: sync model developers data (#2756)
0b6c9bf0 chore(deps): bump @radix-ui/react-scroll-area in /frontend (#2759)
90b2a154 chore(deps): bump @radix-ui/react-avatar in /frontend (#2760)
461e3c9e chore(deps): bump @tanstack/react-router in /frontend (#2761)
bb4e4aae chore(deps): bump i18next from 25.8.18 to 26.5.5 in /frontend (#2762)
d566398e chore(deps): bump cloud.google.com/go/storage in / (#2764)
15744c7c chore(deps): bump github.com/anthropics/anthropic-sdk-go (#2765)
fad1c52e chore(deps): bump github.com/openai/openai-go/v3 (#2766)
a1047e20 chore(deps): bump github.com/aws/aws-sdk-go-v2/config in / (#2767)
e828b7a6 chore(deps): bump github.com/coreos/go-oidc/v3 in / (#2770)
dc68318c perf(dashboard): use PostgreSQL DISTINCT ON for fastest rankings (#2780)
f322df79 fix(biz): strip NUL escapes before storing bodies in jsonb (#2779)
5731bbd3 chore(deps): bump google.golang.org/genai in /integration_test/gemini (#2778)
19123186 fix(deploy): verify PID ownership before trusting the PID file (#2772)
1c4fedda fix(anthropic): accept thinking.type=between_tools and pass it through (#2771)
c31867e0 fix(orchestrator): let a channel opt 429 into same-channel retry (#2668)
859a0dd0 feat(minimax): suggest Flash and M3 while preserving saved models (#2715)
2851a192 feat(analytics): filter by a second-precision time range (#2775)
5e81f252 style(analytics): use tabular numerals for numeric cells in usage detail table (#2774)
3183be2a chore(deps): bump github.com/aws/aws-sdk-go-v2/service/s3 in / (#2769)
c64a81c8 chore(deps): bump nanoid from 6.0.0 to 6.0.2 in /frontend (#2758)
d6e638ad fix(gemini): keep tool_calls finish reason across stream chunks (#2713)
1e45a7af feat(quota): read Ollama Cloud quota with the account API key (#2628)
8e467537 feat(safeguards): configure Claude Code review policies and system settings (#2777)
0896305e chore(deps): bump node from 24-alpine to 26-alpine (#2763)
ec1e65a7 chore(deps): bump use-stick-to-bottom from 1.1.3 to 1.1.6 in /frontend (#2795)
85b91311 chore(deps): bump github.com/gin-contrib/static in / (#2794)
29770839 chore(deps): bump tailwind-merge from 3.5.0 to 3.7.0 in /frontend (#2792)
3f1a99e8 chore(deps): bump github.com/dlclark/regexp2/v2 in / (#2789)
66d0bedf chore(deps): bump @tabler/icons-react from 3.40.0 to 3.49.0 in /frontend (#2788)
3d2fb929 chore(deps): bump github.com/openai/openai-go/v3 (#2787)
cf11a438 chore(deps): bump @vvo/tzdb from 6.198.0 to 6.201.1 in /frontend (#2785)
44ea3eef chore(deps): bump zod from 4.6.6 to 4.6.7 in /frontend (#2786)
42235c3c chore(deps): bump github.com/eko/gocache/lib/v4 in / (#2790)
fc881111 chore(deps): bump github.com/gin-contrib/cors in / (#2793)
c9c1fb75 chore(deps): bump github.com/eko/gocache/store/go_cache/v4 in / (#2791)
6c181e01 chore(deps): bump github.com/go-jose/go-jose/v4 from 4.1.4 to 4.1.6 (#2796)
e5c904ef fix(api-keys): enforce scope grants for service account keys (#2741)
7313fbc9 chore(*): upgrade deps to resolve security issues (#2811)
c51972c6 fix(typesafe): unwrap provider result envelopes in responses (#2631) (#2636)
8cdc33a1 fix(anthropic): carry allowed_callers through the tool conversion (#2504) (#2639)
9142eb6a feat(channels): support per-channel response timeout override (#2630)
f272549f docs: add reveric link to the readme
b9415562 fix(gql): raise the multipart upload cap so large restores work (#2625)
959cb2f9 chore: sync model developers data (#2829)
677166b4 feat: add provider quota state change webhook events (#2828)
73f8c845 chore(deps): bump @google/genai in /integration_test/gemini/node (#2837)
86e1ecd5 chore(deps): bump @hookform/resolvers from 5.2.2 to 6.0.2 in /frontend (#2835)
2a8ccea3 chore(deps): bump google.golang.org/genai in /integration_test/gemini (#2836)
db5fd803 chore(deps): bump js-cookie from 3.0.7 to 3.0.8 in /frontend (#2834)
42040fee chore(deps): bump @radix-ui/react-tabs from 1.1.13 to 1.2.1 in /frontend (#2833)
afb08817 chore(deps): bump @radix-ui/react-separator in /frontend (#2832)
b9844410 fix(openai): preserve explicit image response format (#2838)
9e8b494d fix(gemini): preserve multipart thought summaries (#2831)
ab621571 chore(deps): bump github.com/jackc/pgx/v5 in / (#2818)
832a42a5 chore(deps): bump github.com/aws/aws-sdk-go-v2/config in / (#2816)
5aed6e45 chore(deps): bump github.com/openai/openai-go/v3 (#2815)
5c0346e1 chore(deps): bump github.com/redis/go-redis/v9 in / (#2820)
deaa6b49 fix(gql): preserve dashboard helpers during generation (#2830)
3227edde fix(anthropic): apply repaired tool input in stream aggregation (#2827)
ca2809c9 fix(gemini): map blocked finish reasons to content_filter (#2826)
35eef0e0 feat(overrides): delete fields across request body arrays (#2824)
5c5da019 chore(deps): bump github.com/aws/aws-sdk-go-v2/credentials in / (#2817)
aa3a265d fix(gemini): accept GenerateContent field aliases (#2798)
2b1a0f93 chore(deps): bump github.com/kaptinlin/jsonrepair in / (#2819)
```

## 附录 E：rc.4 正式发行对齐提交（`v1.0.0-beta12..v1.0.0-rc.4`，115 个）

> 仅包含固定正式 tag 的范围，不包含后续 unstable。决策见 §2.10。

```
03ffac6f feat(channels): apply an exchange rate when filling prices from the model library (#2662)
14605b66 chore(deps-dev): bump typescript-eslint in /frontend (#2840)
c12f9486 chore(deps): bump @xyflow/react from 12.10.1 to 12.12.0 in /frontend (#2841)
6c68a7a1 chore(deps): bump framer-motion from 11.18.2 to 14.9.0 in /frontend (#2842)
4e02d64b chore(deps): bump @radix-ui/react-switch in /frontend (#2844)
f485fc66 chore(deps): bump github.com/openai/openai-go/v3 (#2845)
0539e858 chore(deps): bump github.com/aws/aws-sdk-go-v2/config in / (#2846)
56f36e68 chore(deps): bump github.com/dlclark/regexp2/v2 in / (#2849)
0f44e240 chore(deps): bump github.com/samber/lo in / (#2850)
1cf47c93 fix(safeguards): use short IDs for primary reviewer tool calls (#2853)
2e7eb14b fix(aisdk): keep tool call ID across index-only stream deltas (#2852)
623e866e chore(deps): bump github.com/aws/aws-sdk-go-v2/service/s3 in / (#2848)
8a9df522 chore(deps): bump streamdown from 1.6.11 to 2.7.1 in /frontend (#2843)
e1feaaf8 chore(deps): group routine updates on a weekly schedule
29267ce5 chore(deps): apply pending dependabot upgrades
3294d852 chore(deps-dev): bump @vitejs/plugin-react in /frontend (#2891)
eddc6c8a chore(deps): bump shiki from 3.23.0 to 4.5.0 in /frontend (#2890)
f7af0bfb chore(deps): bump react-i18next from 15.7.4 to 17.1.10 in /frontend (#2888)
01d43287 chore(deps-dev): bump knip from 5.87.0 to 6.44.1 in /frontend (#2887)
bb1d00ae chore(deps): bump the npm-minor-patch group across 1 directory with 41 updates (#2886)
d1395b26 chore(deps): bump the shared-go-modules group across 3 directories with 18 updates (#2889)
a5e49d01 fix(openai): map reasoning_text from Copilot chat completions to reasoning (#2894)
a95d2247 fix(anthropic): map content_filter finish reason to refusal stop reason (#2892)
4d5cf665 fix(anthropic): map refusal and pause_turn stop reasons in streaming outbound (#2884)
831c95d7 ci: run frontend/backend checks only when relevant files change (#2897)
69f39b8d fix(responses): prefer transport family when selecting endpoints (#2881)
bf21e8cf fix(channels): update Anthropic default models away from retiring Claude 4.5 (#2902)
f85d7173 docs: introduce plugin system solution (#2896)
ef983306 feat(plugins): add plugin management and sandboxed UI pages (#2903)
e2759aad fix(openai): record streamed usage emitted before the finish chunk (#2705)
0fa12b22 fix(stream): key terminal usage on real counts, not on chunk shape (#2696)
98b8195e fix(responses): preserve Anthropic non-strict tool defaults (#2904)
b7b430de fix(ollama): keep tool calls that arrive in separate stream chunks (#2851)
a096e373 feat(models): show priority and weight in association previews (#2857)
52727fd5 feat(orchestrator): add matching functions to override conditions (#2901)
d48c4473 perf(requests): cache missing system settings and skip payload re-reads (#2900)
c22397c3 fix(codex): expose image models missing from catalog (#2911)
e51fa198 fix(quota): ignore expired reset credits when picking the next expiry (#2909)
a7bea8b2 feat(plugins): deliver gateway events to JS plugins (#2912)
ce0e1325 fix(quota): allow redeeming Codex reset credits before they expire (#2908)
6c5cfe6e feat(plugins): run plugin requests under a dedicated Plugin principal (#2917)
7471d681 docs(frontend): show a plain boolean condition in the override placeholder (#2915)
7b1e06cc feat(antigravity): support selecting Google base URLs in channel settings (#2914)
479f700c fix(responses): map content_filter and cancelled finish reasons in non-streaming responses (#2907)
294045da feat(plugins): inject system styles to plugin ui (#2918)
7f961ddb refactor(frontend): reorganize navigation and settings pages (#2919)
a44a44b2 feat(plugins): proxy outbound HTTP through owner-granted network rules (#2923)
38dac947 fix(frontend): unify dialog footer layout and touch targets (#2925)
47c8323d fix(oidc): bind UserInfo email verification to its email
dbdb38c8 feat(plugins): add marketplace and scoped request hooks (#2926)
6e20f52d fix(override): set every element a query path matches (#2924)
f17e5aba fix(anthropic): normalize tool use IDs in responses (#2928)
780259f9 fix: wrap token stats card title at narrow widths (#2929)
70a9f084 feat(plugins): add string-list config and publish Jev Guard (#2930)
adee9c00 feat(plugins): add app header slot (#2931)
4b1d0ad8 chore: sync model developers data (#2933)
92409082 feat(plugins): optimize the pack cmd develop experience (#2934)
423e14dd feat(plugins): register request-live plugin (#2935)
7d3a5191 feat: add opt-in pprof listener & optimize the memory footprint from catalot (#2936)
984394c0 fix(provider): retry storms, headerless 429 cooldown, error mapping and log noise (#2609)
c4cdae94 fix(frontend): use catalog IDs for OpenRouter and AiHubMix channel defaults (#2921)
1bc54370 feat(traces): sort traces by last request time (#2932)
fd9357e5 fix(llm): tolerate object-shaped usage cost in unified Usage (#2877)
4eebba5f refactor(orchestrator): snapshot system settings once per request (#2937)
e115a216 refactor(orchestrator): fetch channel metrics once per load-balancer candidate (#2938)
5831a046 fix(gemini): map LANGUAGE finish reason to content_filter (#2939)
55a8eae7 chore(deps): bump github.com/openai/openai-go/v3 (#2940)
e1b488e3 chore(deps): bump docker/login-action (#2941)
2c87ffae chore(deps): bump react-day-picker from 9.7.0 to 10.0.2 in /frontend (#2948)
c66be55b chore(deps): bump the npm-minor-patch group across 1 directory with 16 updates (#2950)
4af420ca refactor(orchestrator): drive stream pass-through through the transform chain (#2951)
bbcb9f31 docs: point docker badge to the published image on Docker Hub (#2949)
3db34375 chore(deps-dev): bump @eslint/js from 9.39.4 to 9.39.5 in /frontend (#2947)
b59d9fce chore(deps-dev): bump eslint-plugin-react-hooks in /frontend (#2946)
3a14ce8e chore(deps): bump the shared-go-modules group across 2 directories with 8 updates (#2945)
3be08c28 refactor(orchestrator): collect stream tail in OutboundPersistentStream.Close (#2952)
c94b267a chore(deps-dev): bump @trivago/prettier-plugin-sort-imports in /frontend (#2944)
b8b0787c chore(deps): bump dorny/paths-filter from 3 to 4 (#2942)
16329952 perf(orchestrator): consolidate persistence and eliminate update readbacks (#2954)
986e56b6 fix(anthropic): map model_context_window_exceeded stop reason to length (#2955)
d2935453 fix(frontend): avoid unnecessary permission checks in project pages (#2957)
f544bbd5 fix(responses): preserve tool output names without call IDs (#2960)
16084817 feat: introduce axonhub desktop (#2959)
6aae863c chore(deps): bump the npm-minor-patch group across 1 directory with 11 updates (#2963)
b9eb80f9 chore(deps-dev): bump globals from 16.5.0 to 17.14.0 in /frontend (#2965)
4b3e2287 chore(deps-dev): bump lint-staged from 15.5.2 to 17.6.0 in /frontend (#2964)
f4051142 chore(deps): bump @hookform/resolvers from 6.0.2 to 7.0.3 in /frontend (#2969)
3db55064 fix(plugin): stop syncing extracted plugin files (#2966)
4ef113b9 chore(deps): bump the shared-go-modules group across 2 directories with 9 updates (#2968)
1e2b8a7b chore(deps-dev): bump eslint from 9.39.4 to 10.14.0 in /frontend (#2967)
ac83a599 docs: update demo URL and OpenRouter model information (#2971)
19a0984f feat(channels): preview model aliases and expose alias settings (#2859)
59bb6734 fix(gemini): keep JSON Schema $ref in tool results as text (#2972)
8529df6a feat(quota): retry backpressure sticky-only channels after preferred channels fail (#2974)
7def6e43 ci: reuse the frontend build and publish a download table (#2975)
35d3c27f feat: support display DeepSeek usage quota (#2973)
31d685ae fix(auth): keep the OIDC callback from redirecting on 401 (#2977)
8f6b98c7 fix(plugins): let sandboxed plugin UI bypass credentialed CORS (#2979)
8c677814 feat(desktop): manage keys, channels, and models from the panel (#2980)
d8455a8d fix(orchestrator): retry upstream HTTP/2 stream resets and GOAWAY (#2910)
84533aba fix(gemini): count toolUsePromptTokenCount in prompt usage (#2906)
04aab1e6 perf(trace): cache request trace and thread identity (#2981)
e70fb2a2 fix(plugins): let plugin pages copy and save what they show (#2982)
c42d57de fix(build): build release images with Go 1.27.4 (#2983)
20970e0c feat(requests): configurable metric colours and a total-throughput line (#2883)
2c3f67a3 perf(model): cache model lookups for routing and price fallback (#2984)
4369a606 feat(quota): let Claude channels redeem a chosen reset credit (#2985)
029e1eda fix(channel): return an error when no API key is available (#2913) (#2986)
37dc356f chore(plugins): add day card to registry (#2987)
01d3aa9e fix(codex): allow HTTP model catalogs for local providers (#2989)
e3a2b844 docs: add Infistar sponsor to multilingual READMEs
59341e86 Revert "fix(codex): allow HTTP model catalogs for local providers (#2989)" (#2990)
23893b15 fix(plugins): use nanoid for IDs on insecure HTTP origins (#2992)
6770e520 refactor(request): persist response headers with terminal update (#2993)
82442778 fix(codex): allow HTTP model catalogs for local providers (#2994)
```

## 附录 F：rc.5 正式发行对齐提交（`v1.0.0-rc.4..v1.0.0-rc.5`，71 个）

> 仅包含固定正式 tag 的范围，不包含后续 unstable。合并提交 `e423cdc9`，决策见 §2.11。

```
fba2d648 fix(codex): normalize standalone bootstrap outputs for HTTP gateways (#2998)
77d2f8ff fix(codex): normalize companion page outputs for HTTP gateways (#3000)
1d934351 feat: show neuralwatt daily free energy quota (#3002)
dd364d6a fix(responses): keep json in json_object input (#3005)
451c80ea fix(responses): keep websocket error frame details (#3006)
fde8c567 fix(responses): map incomplete content_filter to content_filter in non-stream responses (#3008)
33f76e3c fix(anthropic): map unknown finish reasons to end_turn in non-stream responses (#3007)
7af565b5 perf(request): deduplicate database request bodies (#2999)
5f84c955 fix(channels): allow SystemOne endpoints for OpenAI-compatible channels (#3001)
328b27eb feat(quota): show each API key's quota and disable exhausted keys (#2995)
a47f4a56 chore(deps): bump go.opentelemetry.io/otel/trace (#3009)
724fc8cb chore(plugins): add bucket rotate to registry (#3019)
31a78692 chore: sync model developers data (#3018)
7a495ed5 fix(ui): scroll long lists clipped by max-height dialogs (#3011) (#3020)
29f3f5f4 fix(pipeline): preserve content-filtered terminal responses (#3015)
7be600c6 fix(anthropic): preserve web_search_20260209 tool version and parameters (#3014)
698c37c3 fix(quota): classify Codex usage 401 as invalid credentials (#3012)
9829a25a fix(oauth): add bounded backoff and stop auto-refresh on permanent errors (#3013)
47252799 fix(storage): sanitize unpaired surrogate escapes in JSONB payloads (#3016)
53d0f0ef feat(channels): add forceArrayStop transform option for strict stop-array upstreams (#3017)
2f5db37b chore(deps-dev): bump @eslint/js from 9.39.5 to 10.0.1 in /frontend (#3029)
000ea7ad chore(deps-dev): bump typescript from 5.8.3 to 6.0.3 in /frontend (#3028)
da98898e chore(deps): bump the shared-go-modules group across 3 directories with 18 updates (#3025)
a17831df chore(deps): bump actions/download-artifact from 4 to 8 (#3023)
42765b69 chore(deps): bump actions/upload-artifact from 4 to 7 (#3024)
b0deb822 chore(deps): bump github.com/openai/openai-go/v3 (#3022)
2a218f2c chore(deps): bump github.com/cloudflare/circl in /cmd/axonhub-desktop (#3033)
47442338 chore(deps): bump i18next from 26.7.2 to 27.1.1 in /frontend (#3027)
ce2ba49f fix(llm/responses): report abnormal terminal status over tool_calls in non-stream responses (#3032)
68ba9fce chore(deps): bump the npm-minor-patch group across 1 directory with 17 updates (#3026)
82740464 Revert "docs: add Infistar sponsor to multilingual READMEs"
7b98b672 docs: add noonoo.ai sponsor
3b829079 fix: preserve Copilot reasoning signatures and record stream chunks once (#3035)
fba1a863 fix(openrouter): keep reasoning.summary text from OpenAI reasoning models (#3036)
9aca39c0 fix(ollama): decode ollama.com streams by API format, not Content-Type (#3037)
5e31b7f4 feat(server): add configurable upstream stream idle timeout (#2905)
27134626 fix(ollama): select the stream decoder per request (#3040)
004ee82a fix(quota): average multi-key window usage in the collapsed view (#3046)
4af46665 feat: sync channel model prices from endpoints (#3038)
3fff8b1a fix(gemini): surface mid-stream error chunks from outbound stream (#3048)
c302d881 fix(prompt-protection): apply rules to tool call arguments (#3044)
eb020516 fix(xai): strip unsupported penalty/stop params for all grok-4.x reasoning models (#3047)
e89eaf77 fix(orchestrator): apply reasoning effort mapping to pass-through bodies (#3052)
fcd1f0a3 feat(channels): scheduled disable and re-enable by cron (#3050)
daa5d971 fix(codex): replace the hardcoded Codex version in model discovery with npm lookup (#3045)
2a3e6f3a feat: Serve the AxonHub dashboard and API under a URL prefix (#3058)
c2826aa4 fix(gc): detach manual cleanup from the GraphQL transaction (#3059)
c25586d3 chore: read the plugin registry from axonhub-plugins
f86f7f7d chore: sync model developers data (#3066)
0a08d645 feat(channels): save a default exchange rate for model prices (#3060)
2edb4c9a feat(plugins): add gateway server middleware (#3069)
7468cf8d chore(deps): bump @google/genai in /integration_test/gemini/node (#3076)
8ef403ea chore(deps): bump @xyflow/react from 12.12.1 to 13.0.2 in /frontend (#3075)
ab7b9f34 chore(deps): bump react-i18next from 17.1.13 to 18.0.3 in /frontend (#3074)
287c935b chore(deps): bump actions/setup-go (#3071)
d94537dd chore(deps): bump the shared-go-modules group across 3 directories with 14 updates (#3072)
5e56bec2 chore(deps): bump the auxiliary-go-modules group across 2 directories with 2 updates (#3070)
a609d6e7 chore(deps): bump the npm-minor-patch group across 1 directory with 23 updates (#3077)
9f5cef8c feat(safeguards): link Codex Guardian reviews to parent requests (#3078)
85502c5a feat(models): bulk import global models and sync reference prices (#3067)
022335d3 fix(ollama): send tool_calls finish_reason only on the done chunk of a stream (#3064)
6d138d10 feat(plugins): add scheduled tasks and dynamic SQL (#3080)
7dfd509d feat(plugins): add managed tables and page access (#3086)
3446dcaa feat(plugins): host community plugin source and dispatch releases (#3088)
e48f2b6d feat(channels): fetch models for Claude Code OAuth channels (#3061)
c5795678 fix(ollama): forward seed, frequency_penalty and presence_penalty in outbound options (#3083)
f1e20434 fix(openai): keep the final Gemini stream chunk that carries a thought signature, close #2714 (#2721)
c140a988 chore: migrate Responses WebSocket transport to coder/websocket (#3091)
e46f9c1e feat: support watermark prompt_extend parameters for image edit (#3082)
a5b48237 chore: bump integration tests and examples to Go 1.27.4
32e476e1 fix: improve security and compatibility
```

## 附录 G：rc.6 正式发行对齐提交（`v1.0.0-rc.5..v1.0.0-rc.6`，64 个）

> 固定正式 tag，不含后续 unstable，取舍见 §2.12。

```
c4874178 fix(frontend): separate Codex compatibility config blocks for independent copy (#3081)
c7484798 test(llm): cover WebSocket CONNECT handshake regressions (#3094)
8b7fb03a feat(routing): prefer explicitly configured Responses WebSocket (#3079)
99bd8578 fix(responses): keep upstream WebSockets reading between requests (#3096)
9d7e2e94 feat(plugins): add task GraphQL and navigation badges (#3095)
10ae626f fix(moonshot): omit fixed sampling parameters for Kimi K2.6, K2.7 Code and K3 (#3097)
9be15a35 fix(responses): isolate WebSocket uploads and preserve turn state (#3098)
c5bea49b feat(vertex): support mixed API key and service account credentials (#2855)
c4506769 feat(plugins/jev-guard): add a maxTurns limit for the transcript (#3103)
69569658 fix(plugins/jev-guard): block by default when the check fails (#3104)
f98e1f5f feat: add OpenAI and Bailian Realtime WebSocket gateway (#3051)
5e4ed447 feat(plugins): add read-only model catalog checks (#3110)
043fa620 fix: 统一渠道限流状态 (#3101)
6d7989b0 fix(realtime): improve channel configuration and endpoint URLs (#3114)
7da8ad68 chore: sync model developers data (#3115)
9264b39b fix(ollama): map max_completion_tokens to options.num_predict (#3112)
0398cf2c fix(channels): expose Decisions endpoints for OpenCode Go (#3124)
b182e60e fix(ollama): map response_format to the native format field (#3126)
6f2fc0c4 fix(apikeys): list system-level scopes for service account keys (#3130)
5d6aeb85 chore(deps): bump the shared-go-modules group across 2 directories with 17 updates (#3122)
736a465a chore(deps): bump the npm-minor-patch group across 1 directory with 23 updates (#3121)
1040e6e1 chore(deps): bump github.com/openai/openai-go/v3 (#3120)
88cd5ff5 fix(codex): normalize standalone goal outputs (#3119)
4015e770 fix(jina): 兼容 Voyage Rerank 响应的 data 数组格式 (#3131)
0aa8cb60 fix(routing): clear previous channel cache when request fails (#3134)
e5ff7d6d feat(plugins): upgrade request-live to 0.4.0 (#3133)
8e365eb5 fix(security): block SSRF in media downloads and scope Redis cache clearing (#3139)
13e9d323 fix(antigravity): reuse persisted OAuth credentials across channel reloads (#3146)
40b9cc23 fix(biz): truncate request execution error_message to the column width (#3147)
d124968d fix(frontend): redirect away from initialization page once system is initialized (#3148)
ee720632 fix(responses): preserve web search output indexes across stream completion (#3149)
d29f6a40 feat(requests): include retried channels and add retried status filter (#3152)
c60757f4 fix(channels): honor re-enable rules added after a scheduled disable (#3143)
401c60de chore: sync model developers data (#3163)
e79acd31 feat(plugins/day-card): add weekly and monthly periods (#3161)
c88cabea fix(openai): clamp fallback prompt_cache_key to 64 chars (#3160)
08a74cad fix(frontend): keep tag autocomplete popovers as wide as their fields (#3156)
ea38b5fe feat: add Mistral Studio and Mistral Vibe channel support (#3162)
e73be985 test: stabilize model catalog canonical alias coverage (#3172)
db3f223e chore(deps): bump the npm-minor-patch group across 2 directories with 20 updates (#3168)
cd55b864 chore(deps): bump ws in /integration_test/gemini/node (#3174)
5b6aee76 chore(deps): bump cross-spawn in /integration_test/gemini/node (#3173)
6f55874b feat(plugin)!: remove the hook input and KV write limits (#3171)
af568442 fix(openai): skip chat stream chunks without choices or usage (#3153)
7771e869 fix(gemini): fit thinking settings to model capabilities (#3159)
fc994e65 fix(frontend): translate the profile security and OIDC tabs (#3179)
f25edb42 fix(gemini): honor the Base URL version override marker (#3182)
6366b052 fix(ollama): send think=false when reasoning_effort is none (#3188)
4aa22168 fix(channels): default the model price exchange rate to 1 unless the system currency is CNY (#3184)
a29272f4 fix(minimax): use denylist for retired model suggestions (#3186)
f20e1305 fix(price): reject tier bounds that do not increase (#3189)
7c77b0b6 fix(xjson): apply schema transforms inside additionalProperties (#3190)
a4f0765a fix(gemini): accept quoted integer keywords in tool schemas (#3175)
f6c67f67 fix(channels): don't assume an exchange rate when the system currency is unknown (#3196)
254cd0c2 chore: upgrade go version (#3203)
ce6823ed fix(gemini): keep grounding-only chunks in the Gemini inbound stream (#3201)
8fc5af7c test(override): handle skipped writes for nested all-matches queries (#3205)
11aae6c4 chore(deps): bump the shared-go-modules group across 3 directories with 27 updates (#3204)
ffe281f2 feat: add Gemini Interactions API support (#2839)
6d0373d7 Merge commit from fork
a7b0d039 chore: sync model developers data (#3207)
54f080dd fix(httpclient): reject empty hosts in isAllowedHost (#3199)
02fbc6bc fix(httpclient): handle nil dest and canonicalize keys in MergeHTTPHeaders (#3198)
8f550466 fix(llm): accept the data URL base64 token in any case (#3209)
```
