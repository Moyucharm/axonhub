// 职责: 为无显式 Trace/Thread 或 Trace 未命中同模型渠道的请求推导稳定的会话级粘性键（优先 prompt_cache_key，其次对话前缀指纹）。
// 关联文件:
//   internal/server/orchestrator/candidates.go
//   internal/server/biz/request.go
//   internal/contexts/context.go
//   llm/transformer/openai/responses/cache_anchor.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
//   .agents/rules/cache-compat.md
// 注意事项:
//   纯文本 Content 与单段 text 类型 MultipleContent 统一按 text 分段哈希，并忽略 CacheControl，避免客户端续轮添加缓存断点导致指纹漂移。
//   单段内容先截断至固定前缀上限再写入长度帧，避免超长系统提示词尾部动态追加状态导致多轮粘性失效。
//   仅在出现首个 user 消息后才产出前缀指纹，避免系统提示词单独调用或非对话请求互相串粘。

package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"strconv"
	"strings"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/llm"
)

const (
	stickyAnchorMaxBytesPerUnit   = 4096
	stickyAnchorMaxLeadingMessage = 16
)

// deriveRequestStickyKey derives a scoped, fixed-length sticky routing key for a
// chat/conversation request so multi-turn clients without explicit Trace/Thread
// headers (and traces mixing multiple models) still preserve channel affinity.
//
// Identity priority:
//  1. Explicit PromptCacheKey on the request.
//  2. Stable leading conversation prefix fingerprint (leading system/developer/
//     assistant messages up through the first user message).
//
// Returns "" for non-conversation requests (no PromptCacheKey and no user turn).
func deriveRequestStickyKey(ctx context.Context, req *llm.Request) string {
	if req == nil {
		return ""
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		return ""
	}

	var identityKind, identityValue string
	if req.PromptCacheKey != nil {
		if key := strings.TrimSpace(*req.PromptCacheKey); key != "" {
			identityKind = "pck"
			identityValue = key
		}
	}
	if identityKind == "" && req.Compact != nil {
		if key := strings.TrimSpace(req.Compact.PromptCacheKey); key != "" {
			identityKind = "pck"
			identityValue = key
		}
	}

	if identityKind == "" {
		// Responses API continuations using previous_response_id carry only the
		// incremental turn in req.Messages during candidate selection; hashing
		// that delta would never match turn 1 and would write one-off noise.
		if req.PreviousResponseID != nil && strings.TrimSpace(*req.PreviousResponseID) != "" {
			return ""
		}
		anchor := conversationStickyAnchor(req.Messages)
		if anchor == "" {
			return ""
		}
		identityKind = "anchor"
		identityValue = anchor
	}

	projectID, _ := contexts.GetProjectID(ctx)

	apiKeyID := 0
	if apiKey, ok := contexts.GetAPIKey(ctx); ok && apiKey != nil {
		apiKeyID = apiKey.ID
	}

	userID := 0
	if apiKeyID == 0 {
		if user, ok := contexts.GetUser(ctx); ok && user != nil {
			userID = user.ID
		}
	}

	h := sha256.New()
	writeStickyUnit(h, strconv.Itoa(projectID))
	writeStickyUnit(h, strconv.Itoa(apiKeyID))
	writeStickyUnit(h, strconv.Itoa(userID))
	writeStickyUnit(h, model)
	writeStickyUnit(h, identityKind)
	writeStickyUnit(h, identityValue)

	return hex.EncodeToString(h.Sum(nil))[:32]
}

// conversationStickyAnchor derives a stable 128-bit hex fingerprint for the
// conversation head: contiguous leading system/developer/assistant messages up
// through the first user message. Later turns append after the first user
// message, leaving this prefix unchanged.
func conversationStickyAnchor(messages []llm.Message) string {
	if len(messages) == 0 {
		return ""
	}

	h := sha256.New()
	sawUser := false
	leadingCount := 0

	for _, msg := range messages {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		switch role {
		case "system", "developer", "assistant":
			if leadingCount >= stickyAnchorMaxLeadingMessage {
				return ""
			}
			leadingCount++
		case "user":
			sawUser = true
		default:
			return ""
		}

		_, _ = h.Write([]byte(role))
		_, _ = h.Write([]byte{0x00})
		writeStickyMessageContent(h, msg.Content)
		_, _ = h.Write([]byte{0x1e})

		if sawUser {
			break
		}
	}

	if !sawUser {
		return ""
	}

	return hex.EncodeToString(h.Sum(nil))[:32]
}

func writeStickyMessageContent(h hash.Hash, content llm.MessageContent) {
	if len(content.MultipleContent) > 0 {
		for _, part := range content.MultipleContent {
			writeStickyContentPart(h, part)
		}
		return
	}

	if content.Content != nil {
		writeStickyContentPart(h, llm.MessageContentPart{
			Type: "text",
			Text: content.Content,
		})
	}
}

func writeStickyContentPart(h hash.Hash, part llm.MessageContentPart) {
	partType := part.Type
	if partType == "" && part.Text != nil {
		partType = "text"
	}

	_, _ = h.Write([]byte(partType))
	_, _ = h.Write([]byte{0x1f})

	switch {
	case part.Text != nil:
		writeStickyUnit(h, *part.Text)
	case part.ImageURL != nil:
		writeStickyUnit(h, part.ImageURL.URL)
	case part.VideoURL != nil:
		writeStickyUnit(h, part.VideoURL.URL)
	case part.Document != nil:
		writeStickyUnit(h, part.Document.MIMEType)
		writeStickyUnit(h, part.Document.URL)
		writeStickyUnit(h, part.Document.FileID)
		writeStickyUnit(h, part.Document.Filename)
	case part.InputAudio != nil:
		writeStickyUnit(h, part.InputAudio.Format)
		writeStickyUnit(h, part.InputAudio.Data)
		writeStickyUnit(h, part.InputAudio.URL)
		writeStickyUnit(h, part.InputAudio.MIMEType)
	case part.Compact != nil:
		writeStickyUnit(h, part.Compact.ID)
		writeStickyUnit(h, part.Compact.EncryptedContent)
	}

	_, _ = h.Write([]byte{0x1f})
}

func writeStickyUnit(h hash.Hash, s string) {
	if len(s) > stickyAnchorMaxBytesPerUnit {
		s = s[:stickyAnchorMaxBytesPerUnit]
	}

	_, _ = h.Write([]byte(strconv.Itoa(len(s))))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(s))
}
