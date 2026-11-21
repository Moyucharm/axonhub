# Agent Note: 内置识别 DSH 会话请求头

Status: implemented

## Problem

DSH 原生 DeepSeek 适配器发送 `x-deepseek-harness-session-id`，AxonHub 未内置识别该字段。没有其他 trace 来源时，请求不进入持久化追踪，渠道内 Key 粘性退回随机。

## Decision

沿用 Codex、OpenCode 的客户端专用解析模式：`internal/tracing/tracing.go` 增加 `DSHTraceEnabled`，`conf/conf.go` 注册新配置 `server.trace.dsh_trace_enabled` 并默认启用，`config.example.yml` 给出相同开关。

`internal/server/middleware/trace.go` 在 Codex 来源之后、自定义请求体字段之前尝试 DSH 头，去除首尾空白，空标识不参与追踪。保留现有 trace 创建／查找、项目作用域、非消息端点排除、响应头回写和 session 上下文逻辑。Key 选择算法和缓存结构不变。

既有配置默认值全部保持不变，尤其 `extra_trace_headers` 仍为空；用户的额外头列表只用于自定义扩展，不承担 DSH 内置支持。新开关可以关闭识别，不借用其他客户端的开关。不推断 Responses 请求体中的 `prompt_cache_key`。

## Alternatives considered

- 将 DSH 头加入默认 `extra_trace_headers`：用户配置会覆盖内置支持，且混淆客户端兼容与用户扩展；已撤回该方案。
- 无开关的硬编码兜底：与既有客户端模式不一致，无法独立关闭持久化识别；使用独立开关。
- 根据缓存命中率或提示词猜测会话：不等价于明确会话标识，不纳入本次改动。
- 整合上游 #3043：该 PR 处理渠道提示词亲和性，不是 DSH trace 或渠道内 Key 识别。

## Verification

最初按用户的一次性测试约束运行临时测试：`go test -overlay /tmp/axonhub-dsh-check-u5xEBw/overlay.json ./conf -run '^TestDSHTraceOnce$' -count=1 -vet=off`，退出码 0，耗时 0.038s。该测试针对已撤回的额外头默认值方案，不作为当前专用开关与解析分支的测试证据。

用户随后明确授权测试修正后的方案。仅补跑一次 `go test -overlay /tmp/axonhub-dsh-native-check-Z66QCP/overlay.json ./conf -run '^TestDSHNativeTraceOnce$' -count=1 -vet=off -v`，退出码 0，包耗时 0.051s。验证 DSH 默认开启、头值去除首尾空白、两次请求复用同一条持久化 trace、session 上下文一致、额外头默认值仍为空，以及关闭 DSH 开关后不创建 trace 或 session。

临时测试通过 `/tmp` overlay 注入，仓库未新增或修改长期测试。格式与差异检查通过，未运行 build/lint，未重启服务。

### 本地真实 DSH 联调

用户授权启动开发服务后，以当前源码运行 `go run ./cmd/axonhub`，后端绑定 `127.0.0.1:8090`，前端开发服务位于 `127.0.0.1:5174`。使用 `/tmp/axonhub-dsh-live-MNJbs9/axonhub.db` 独立数据库、独立 `DSH_HOME` 和本地模拟上游 `127.0.0.1:18091`，不读取原有 DSH 凭证或调用付费上游。

本机 dsh headless 首轮及通过 `--session-id` 恢复会话的第二轮均退出码 0。会话 ID 为 `session-a1f48955-43d3-4e8c-b33a-b494a26ab202`。数据库仅一条 trace（ID 1），两条请求均为 completed 且关联 trace ID 1；两条 execution 均使用 channel 1、Key index 1。本地模拟上游实际收到两次请求，DSH 头均为该会话 ID，鉴权均使用三个假 Key 中的 `local-mock-key-1`。只读数据库断言全部通过。

隔离环境关闭了自动会话标题，DSH 提示依赖该服务的标题插件未激活；两轮模型请求正常完成，与追踪验证无关。未新增长期测试文件。

## Consequences

DSH 与既有客户端同样通过专用识别进入 trace，不再依赖用户的额外头列表。默认识别会使携带 DSH 会话头的消息请求新增或复用追踪记录；需要禁用时使用新开关。非消息端点仍不持久化 trace。

本地决策记录不放入上游 PR。用户批准先提交自用版修改；推送与创建 PR 仍等待用户审核最终中文内容并明确批准。临时测试验证配置加载至 HTTP 中间件和数据库持久化链路；后续真实本机 DSH 联调确认同一会话的两轮请求共享 trace，并在三个假 Key 的池中使用同一 Key。生产部署及真实供应商缓存行为未验证。
