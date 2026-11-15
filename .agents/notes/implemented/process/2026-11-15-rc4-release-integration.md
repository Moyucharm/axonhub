# Agent Note: rc.4 正式发行整合与自用功能保护

Status: implemented

## Problem

自用分支 `008ca08e` 基于 beta12。该发行的 Dialog 和菜单分别使用 Radix dismissable-layer 1.1.11 与 1.2.1，菜单切换到配置弹窗会发生页面鼠标锁泄漏。上游 rc 系列解决依赖多实例，同时带来插件、导航、额度路由、请求持久化及共享缓存的大范围改动。机械选取任一侧会丢失安全修复或自用行为。

## Decision

整合固定正式 tag `v1.0.0-rc.4@824427782241086f3a3632c5e451cdfd0d62c819`，不吸收此 tag 之后的 unstable。从 `自用@008ca08e` 使用 `git merge --no-commit --no-ff`，保留历史，不新建分支。用户先批准冲突调查，随后以“做吧”批准实施；整合阶段授权止于代码整合、兼容修复、测试与记录。用户随后批准合并提交 `35245033`，并明确确认发布记录提交、同名 tag、普通 push 与自用 linux/amd64 镜像编译发布（版本标签和 latest）；不授权部署、服务重启或生产数据库操作。

工作树 VERSION 为 `v1.0.0-rc.4+azusa.v0.6.12`。本次只跟进上游与完成必要适配，不新增自用功能，增强号保留；完整版本和未来镜像标签因官方部分改变而不同。发布使用同名 tag 和 `docker-selfhosted.yml`，镜像构建结果以对应 Actions run 为准；此前已发布版本为 beta12+azusa.v0.6.12。

## Integration boundaries

### 凭证、插件与路由

- 自用 `mutateChannelAPIKeyState` 保持渠道分片锁、UpdatedAt CAS、运行态保护和提交后缓存刷新。
- 插件凭证事件从成功保存的新旧快照差异产生，注册在原事务的 commit hook；不在 CAS 回调、失败尝试或外部事务提交前派发。批量变更逐个发布实际变化，回滚和无变化重试不重复发事件。临时到期清理保留 expired trigger，仍保有同一故障的单一处置维度。
- 新插件入口使用同一 GraphQL schema。自用 Key 导出/测试等原本不依赖一次数据库 mutation 的入口现在显式校验 write_channels；全部密钥管理 mutation 同样在边界校验，空批次也不能跳过权限。仅有 read_channels 的插件不能从导出绕过 credentials 字段保护，也不能发起探测、导入、批量修改或冷却/模拟操作；未获 settings scope 的插件在 CPA resolver 边界拒绝，不触发远端请求。
- 接受无可用 API Key 时返回错误的接口，保留 GetAllAPIKeys 的旧单 Key/多 Key 兼容，不恢复广告类型。
- 接受请求级 settings snapshot、插件 hooks、HTTP/2 重试、额度 backpressure 最后回退及终态持久化重构；自用 Pool 总请求数改读同一快照，不恢复多次全局读取。已尝试 Key 集合、冷却过滤、Codex Simulation 中间件顺序、Stream/StreamOptions 镜像和既有流终止回归保留。
- 冷却过滤位于 quota gate 之前；普通与负载均衡 fallback 都只能使用已过滤的候选，不允许冷却渠道经最后回退重新入场。

### CPA、模型目录与生成

- FX 保留 CPA 调度和 usage stream 生命周期。目录按上游改为按需短 TTL，不保留已删除的 CatalogService.RegisterScheduledTasks；旧 Catalog/CPA 代码块必须拆分处理。
- GraphQL newSchemaFromDeps 同时传入 CPAService/PluginManager，共享 skipGraphqlTransaction 保留并补全创建/更新、刷新、凭证开关、Codex/Claude 重置和 CPA 冷却重置的网络操作；数据库内删除仍使用事务。
- 接受共享只读 ModelCache、Trace.last_request_at、Plugin/PluginStorage 和 DeepSeek quota enum。自用 CPA、冷却字段、默认模型关联与 legacy 广告/Zen 迁移不丢失。
- Ent/GraphQL 从合并后的源 schema 重新生成，路由树用 TanStack generator 更新，同时包含 CPA、插件和新设置路由；重复生成的代表文件校验和稳定。

### 前端与依赖

- 接受两级导航模块和设置分区，CPA 放入管理模块的网关组，保留系统级 read_settings 作用域。
- 接受模型别名预览、Antigravity Base URL 选择和共享 footer，保留 URL 归一化、Pool→single 保留 Key 确认、Key Pool 面板和自用自动处置编辑器，不恢复旧 disabled-keys 弹窗或 #2453 配置。
- 关闭状态使用上游集中 reset helper，并保留自用有效协议回显和嵌套状态清理；行清理由可取消 effect 统一执行，旧 timeout 不误删新打开的行。
- 价格换算同时覆盖精确匹配、分级借价、手动采用、批量填充和新增卡片；保留来源提示、手动采用跳过以及借价清除旧 schedule。hook 依赖保留 exchangeRate，改变汇率不会继续使用旧闭包。
- 使用 packageManager 指定的 pnpm 10.34.5，而不是 PATH 中的 pnpm 12；保留 workspace 安全 overrides、allowBuilds 和 Docker 对 workspace 的复制。实际安装中 Dialog/menu/Popover/Tooltip/Select 共用同一 dismissable-layer 路径。

### 削减与发布

广告渠道和 OpenCode Zen 不恢复，历史迁移保持；README 不恢复推广块，官方 docker-publish/docker-unstable workflow 保持删除。旧 5174/strictPort、air 和自用 Docker workflow 不变。

官方 Release 新增 frontend 和 desktop jobs，保护不再只覆盖 goreleaser：release.yml 的 frontend/goreleaser/desktop、独立 desktop-release.yml 的 build/notes 均要求 upstream owner。上游桌面源码和依赖作为正式发行的一部分保留，本次只测试、不打包或发布桌面版。

## Verification

- 固定范围：115 个上游提交、858 个上游变更文件，113 个双方交集文件；39 个原始冲突文件全部解决，索引无 unmerged entry。
- make generate 成功；重复生成后 client.go/generated.go/ent.graphql 校验和一致；冻结依赖安装成功。
- 根模块 go test ./...、llm 模块 go test ./...、桌面独立模块 go test ./... 均通过。
- 新增事务提交/回滚和 CAS 失败重试/空变化批次的插件事件回归；新增自用插件接口权限、CPA 网络事务 helper、两种额度 fallback 冷却隔离回归，均通过。
- 新增隔离 SQLite schema 升级测试：从缺少 Plugin/PluginStorage 和 Trace.last_request_at 的旧 schema 升级两次，验证已有 CPA 加密字段、自动开关、Key Pool 配置/运行态及冷却时间保持，旧 Trace 得到 1970-01-02 sentinel，新增表和索引存在。旧 Zen 迁移等原有测试也随根模块测试通过；这不替代 MySQL/PostgreSQL 的生产升级验证。
- 前端单元测试：514 通过、1 跳过、0 失败。新增价格 helper/更新闭包/全部追加路径的换算测试，以及实际安装依赖路径的 Radix 单实例测试。
- 完整检查使用 tsc -p tsconfig.app.json --noEmit，不将根 tsconfig 空 files 检查作为通过依据。同一安装依赖下，临时导出的升级前 HEAD 为 198 条诊断，当前为 193；按文件+TS 错误码计数没有新增/增加。既存类型错误仍存在。
- 本地相对合并索引的 diff --check 通过；相对旧 HEAD 的完整发行差异有三处上游设计技能打包 JS 的尾随空白，与官方 beta12..rc.4 一致，未改写第三方内嵌字符串或掩盖诊断。
- 整合验证阶段不运行 lint、应用 build、桌面打包、镜像构建或发布；不操作桌面/浏览器、不重启服务、不访问生产数据库。弹窗反复开关的浏览器验收未执行，单实例回归只证明该依赖根因得到消除。

## Alternatives considered

- **只修 Radix**：改动更小，但不满足用户跟进整轮正式发行的目标。
- **追踪 unstable**：违背 release tag 基线约定，不执行。
- **整文件选上游**：会丢失 CAS、CPA、冷却、自用价格语义和削减约束。
- **整文件选本地**：会漏掉插件与安全修复，且旧 Catalog 生命周期引用已删除接口。
- **恢复官方自动禁用以满足原测试**：改变既定自用策略；测试改为验证现有凭证到期恢复，保留事件投递与权限断言。
- **强制增加增强号**：无技术必要；完整版本、未来 tag 和镜像标签已经改变，保留增强号表达自用功能集未新增。
- **清理上游打包 JS 尾随空白**：这些空白位于模板/嵌入内容中，机械剥离可能改变资源语义；保留原发行内容并明确验证限制。

## Consequences

收益是正式发行修复和自用行为同时保留，并对新增插件入口、CAS 后事件和额度 fallback 的交集提供可执行回归。代价是凭证生命周期、权限、设置快照、导航及生成代码仍需在未来升级时人工审查；前端完整类型检查仍不通过，不能据单元测试声称整个前端已类型安全。

整合由 `35245033` 合并提交保留，后续发布记录提交与同名 tag 标识本次发布。用户已授权通过自用 Docker workflow 编译并发布 GHCR 镜像，不构建桌面安装包。生产升级前必须备份数据库并评估新增 schema/索引，部署与服务操作仍需单独授权。应用中的实际弹窗卡死是否完全消失仍需之后另行授权的浏览器验收。

## References

- [上一轮 beta12 整合决策](2026-11-03-beta12-release-integration.md)
- [上游 rc.4 发行](https://github.com/looplj/axonhub/releases/tag/v1.0.0-rc.4)
- [弹窗问题与更新后恢复反馈](https://github.com/looplj/axonhub/issues/2956)
