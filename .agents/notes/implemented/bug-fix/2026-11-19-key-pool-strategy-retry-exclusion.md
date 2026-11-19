# Agent Note: Key 池策略与请求内重试排除兼容

Status: implemented

## Problem

渠道多 Key 运行时由 `internal/server/biz/channel_llm.go` 的 `getAPIKeyProvider` 分发到六种策略。池内重试在 `internal/server/orchestrator/outbound.go` 标记 `ExcludeChannelAPIKey`，但新策略未读取该标记；只有旧 `TraceStickyKeyProvider` 处理排除。因此正常策略生效，但失败 Key 尚未禁用时，重试可能再次使用它。

旧测试分别验证策略和重试排除标记，没有验证真实策略选择器与重试链路组合后的鉴权凭证。新增复现测试在修复前失败，包含粘性、固定、优先级和两种轮询返回已尝试 Key 的确定性反例。

## Decision

多 Key 的 context provider 保留正常策略生成的首选，只在首选已被本次请求排除时调用 `channel_apikey_retry.go` 的请求内备用选择。备用选择不再次调用 provider.Get，不写回粘性缓存、固定游标或成功轮询游标，也不读取共享状态中的其他渠道快照。

备用规则：粘性对剩余 Key 按 trace 做 rendezvous，无 trace 时随机；随机策略从剩余 Key 随机；优先级取第一个剩余 Key；固定和两种轮询从正常首选位置向后查找。最终选择覆盖 context 中的实际 Key，供鉴权、请求记录和错误处理保持一致。

请求内避让不触发全局禁用。后续请求仍按原策略选取；只有禁用、移除等既有事件按原规则改变长期选择。普通轮询每次调用只计数一次。成功轮询保持现有身份检查：临时备用 Key 的成功不推动原游标，只有当前共享游标 Key 的成功计数。

### 重试边界

编排层在首次准备池内重试、刷新渠道之前固定预算上限，并记录实际失败 Key。刷新后单独检查未尝试候选，而不是将缩小后的可用 Key 数再减一当成总预算，避免已禁用的失败 Key 挤掉最后一个备用 Key 的机会。刷新后更低的配置上限仍生效，尝试数不超过原预算。

预算或候选耗尽时，PrepareForRetry 返回错误，沿用流水线已有的渠道切换或最终失败路径。TransformRequest 在调用下游 transformer 之前再检查候选，阻止生成使用空凭证或已尝试凭证的请求。provider 的防御性耗尽结果为空，不回退复用失败 Key；该结果不作为正常错误协议发送到上游。

切换候选同时重置排除集合、池内重试计数和固定预算。同一 Key 字符串在另一个渠道仍可选取。显式指定 Key 的检测流程绕过备用选择和耗尽保护，继续检测指定 Key，不把检测变成池内挑选。

不修改前端、数据库、GraphQL schema、配置格式、Redis 缓存格式或版本号，不增加重试次数、不扩大可重试错误范围。单 Key、OAuth 和无凭证渠道不进入新的池内备用选择路径。

## Alternatives considered

- 分别重写六种策略过滤：重复实现多，容易让禁用过滤、请求内排除和共享状态产生不同语义；使用统一备用层。
- 循环调用现有 Get 直到得到新 Key：固定、粘性可能一直返回同一 Key，轮询会额外计数；每次只生成一次正常首选。
- 失败就全局禁用或移动共享游标：绕过自动禁用阈值，影响其他并发请求；仅在当前请求中避让。
- 仅调整重试次数：不能保证实际鉴权变化；直接验证上游收到的 Authorization。
- 修改全局 auth.APIKeyProvider 接口增加 error：会扩大到独立 llm 模块及大量 transformer；使用编排层已有错误/failover 边界，保持接口兼容。

## Verification

- 修复前：`go test ./internal/server/biz -run '^TestGetAPIKeyProvider_ExcludesAttemptedKeys$' -count=1` 失败，确认旧选择器返回已尝试 Key。
- 修复后：`go test ./internal/server/biz ./internal/server/orchestrator -count=1` 通过，最终两包耗时分别为 13.361s 和 7.081s。
- `go test -race ./internal/server/biz ./internal/server/orchestrator -run 'Test(APIKeyRetry|GetAPIKeyProvider|KeyPoolStrategyRetry|KeySelectionState_|RoundRobinState_|StickyState_|FixedState_|RoundRobinSuccessState_|RefreshChannelBeforeRetry)' -count=1` 通过，最终两包耗时分别为 1.942s 和 5.131s。
- 测试覆盖六种策略和默认值、有无 trace、禁用过滤、实际鉴权与 context 一致、备用顺序、共享游标和计数不污染、并发请求隔离、旧快照凭证、显式 Key 检测、重复凭证耗尽、配置预算、禁用刷新后剩一个或两个备用 Key，以及切换渠道后同名 Key 可用。
- 本地 HTTP 流水线集成测试验证连续 429 时实际发送 k1、k2，随后切换备用渠道并重新允许 k1；无备用渠道时只发送两次并失败。直接鉴权测试另外覆盖 503；400 不新增重试资格。
- 既有刷新测试夹具显式配置一次重试预算；生产行为不再依赖测试夹具缺省的零预算来放行 PrepareForRetry。
- 未运行 build/lint，未重启服务，未推送或部署。

## Consequences

六种策略可以保留正常选择语义，同时在池内重试时可靠避开本次已尝试 Key。候选耗尽不会回退发送失败凭证，异步禁用后的渠道刷新不会错误缩减剩余机会，日志中的 Key 与实际鉴权一致。

代价是多 Key 首选落在排除集合中时，需要扫描当前快照并分配剩余候选列表；渠道候选增加一个请求内预算指针。长期策略状态仍在进程内，重启会重置。临时备用成功不会推动成功轮询原游标，这保持既有计数归属，但不等于把所有成功调用合并为一个全局计数器。
