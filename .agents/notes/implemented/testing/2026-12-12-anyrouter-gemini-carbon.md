# Agent Note: AnyRouter Gemini Carbon 直连和 AxonHub 伪流式联调

Status: implemented

## Problem

模型列表可见不代表渠道可用。需要分别验证客户端直连、AxonHub 降级和响应合成。

## Decision

2026-12-12 在 `2c8ccc89` 测试 `https://anyrouter.top`。临时凭证查询 `/v1/models` 返回 200，包含 `gemini-4-carbon`。

Python requests 使用 `x-goog-api-key` 直连 `/v1beta/models/gemini-4-carbon:generateContent` 和 `:streamGenerateContent?alt=sse`，都返回 503 `model_not_found`，平台报告 default 分组没有可用渠道。

通过临时 Go overlay 将 `TestOrchestrator_ForbidStreamChannel_GeminiStreamFallbackToNonStream` 改为 Carbon，Gemini 渠道设为 Forbid、透传请求体。经本机单次转发器观察到下游流式请求已转为 `:generateContent`，无 SSE 查询参数。真实上游仍返回 503；本地转发器限制重试返回的 400 不是平台响应。原版模拟测试通过。

Pi CLI 临时 provider 使用 `google-generative-ai`，经本机转发器向同一 AnyRouter 地址发送 `:streamGenerateContent?alt=sse`，仍返回 503 `model_not_found`（`default`）。未测试现有 `ax-gemini` 网关。应先核对令牌分组、模型路由和接口地址，不能推断全平台停服。

Pi → 本地 AxonHub 编排器（Forbid）→ 非流式上游复测：模拟上游返回完整 JSON 时，Pi 成功收到 `OK`。真实复测只放行一次 `POST /v1beta/models/gemini-4-carbon:generateContent`，无查询参数，正文仅有 `contents`、`systemInstruction`、`generationConfig`。AnyRouter 返回 503 `model_not_found`（default）。Pi 最后看到的 HTML 错误来自本地测试适配器。

隔离 agyp 1.5.20 对照测试：使用临时 `modelProvider: gemini`，绕过 AxonHub，本地适配器保留客户端 User-Agent、X-Goog-Api-Client 和请求体，向 AnyRouter 只发 `generateContent`，将成功响应包装为 SSE。相同密钥、代理和提示下，Carbon High / Medium / Low 分别在 1.43 / 1.45 / 1.49 秒返回 503 `model_not_found`（default）；Neon High 在 30.52 秒返回 200，总计 9276 tokens，agyp 输出 `OK` 并正常退出。该结果不等于 Neon 已通过 AxonHub 验证。

## Alternatives considered

仅凭模拟测试无法判断真实渠道可用性；仅查模型列表也无法判断客户端限制。

## Consequences

随后在同一密钥、同一代理下用不同中文技术问题复测，每条仅放行一次真实 `generateContent`。本地 AX 编排器非流式请求 Neon（订单金额精度）200，13.20 秒，738 tokens；agyp → AX → Neon（Go context 取消）200，16.30 秒，9658 tokens；Pi → AX → Neon（游标分页）200，12.75 秒，1053 tokens。两个 CLI 均收到正文并退出 0。AX 合成事件，由临时适配器写入 SSE；未测试已部署的 HTTP 服务。

agyp → AX → Carbon（Go map 并发）仍为 503 `model_not_found`，1.44 秒，default 分组无可用渠道。不能据此认定全站 Carbon 不可用。
