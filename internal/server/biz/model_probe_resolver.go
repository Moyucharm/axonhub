// 职责: 提供公开状态页探测键构造、纯本地自动模型规范化、零脏名准入判定、别名重定向解析与零阻塞目录元数据补全。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/system.go
//   internal/server/biz/catalog.go
//   internal/server/biz/model_catalog_preview.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   严禁使用外部社区目录的 canonical_model_id 合并不同模型 ID；目录仅用于精确 ID 匹配补全展示名称、开发者与图标。
//   自动模型规范化仅做确定性去路由前缀与小写转换，不规则别名合并由管理员显式配置 aliasRedirects 并在查询时实时加总。
package biz

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/looplj/axonhub/internal/ent/model"
)

const (
	probeKeyCardPrefix        = "card:"
	probeKeyAutoPrefix        = "auto:"
	maxProbeKeyLen            = 191
	maxAutoProbeKeysPerWindow = 100
)

func modelCardProbeKey(modelDBID int) string {
	return probeKeyCardPrefix + strconv.Itoa(modelDBID)
}

func parseModelCardProbeKey(key string) (int, bool) {
	raw, ok := strings.CutPrefix(key, probeKeyCardPrefix)
	if !ok || raw == "" {
		return 0, false
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func autoModelProbeKey(normalizedID string) (string, bool) {
	if normalizedID == "" || len(probeKeyAutoPrefix)+len(normalizedID) > maxProbeKeyLen {
		return "", false
	}
	return probeKeyAutoPrefix + normalizedID, true
}

func parseAutoModelProbeKey(key string) (string, bool) {
	raw, ok := strings.CutPrefix(key, probeKeyAutoPrefix)
	if !ok || raw == "" {
		return "", false
	}
	return raw, true
}

// NormalizeAutoModelID strips leading provider/router prefixes separated by '/' and lowercases the model ID.
// It performs only deterministic prefix stripping and never merges distinct model names.
func NormalizeAutoModelID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimRight(s, "/")
	if s == "" {
		return ""
	}
	s = catalogLastIDSegment(s)
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(probeKeyAutoPrefix)+len(s) > maxProbeKeyLen {
		return ""
	}
	return s
}

func buildKnownChannelAutoModelIDs(channels []*Channel) map[string]struct{} {
	known := make(map[string]struct{})
	add := func(raw string) {
		if norm := NormalizeAutoModelID(raw); norm != "" {
			known[norm] = struct{}{}
		}
	}

	for _, ch := range channels {
		if ch == nil || ch.Channel == nil {
			continue
		}
		for _, id := range ch.SupportedModels {
			add(id)
		}
		for reqModel, entry := range ch.GetModelEntries() {
			add(reqModel)
			add(entry.RequestModel)
			add(entry.ActualModel)
		}
	}

	return known
}

// resolveAutoModelID returns the normalized auto model ID for an unmatched request, or empty string
// when the request should be ignored (e.g. unconfigured typo/404 model that never succeeded).
func resolveAutoModelID(req *modelProbeRequestRow, knownChannelAutoIDs map[string]struct{}) string {
	if req == nil {
		return ""
	}
	norm := NormalizeAutoModelID(req.modelID)
	if norm == "" {
		return ""
	}
	if req.status == "completed" {
		return norm
	}
	if _, ok := knownChannelAutoIDs[norm]; ok {
		return norm
	}
	return ""
}

func buildAliasRedirectMap(redirects []PublicStatusAliasRedirect) map[string]string {
	m := make(map[string]string, len(redirects))
	for _, r := range redirects {
		from := NormalizeAutoModelID(r.From)
		to := strings.TrimSpace(r.To)
		if from == "" || to == "" {
			continue
		}
		m[from] = to
	}
	return m
}

// resolveAliasRedirectTarget follows configured alias redirects safely without cycling.
// It returns both the final trimmed target string (for exact model card matching) and its normalized auto ID.
func resolveAliasRedirectTarget(normID string, redirects map[string]string) (finalTarget string, finalNormID string) {
	curr := normID
	rawTarget := normID
	visited := make(map[string]struct{}, 4)

	for curr != "" {
		if _, seen := visited[curr]; seen {
			break
		}
		visited[curr] = struct{}{}
		nextRaw, ok := redirects[curr]
		if !ok {
			break
		}
		nextNorm := NormalizeAutoModelID(nextRaw)
		if nextNorm == "" {
			break
		}
		rawTarget = nextRaw
		curr = nextNorm
		// An explicit provider-prefixed target (e.g. "azure/gpt-4o") names a specific card
		// and terminates resolution rather than stripping its prefix to follow bare-ID rules.
		if strings.Contains(nextRaw, "/") {
			break
		}
	}

	return rawTarget, curr
}

type autoModelMeta struct {
	Name      string
	Developer string
	Icon      string
	Type      string
	official  bool
}

type autoModelMetaCache struct {
	mu          sync.RWMutex
	contentHash string
	byNormID    map[string]autoModelMeta
}

var developerIconByID = map[string]string{
	"moonshot":   "Moonshot",
	"xai":        "XAI",
	"zai":        "ZAI",
	"deepseek":   "DeepSeek",
	"google":     "Gemini",
	"anthropic":  "Claude",
	"openai":     "OpenAI",
	"minimax":    "Minimax",
	"kwaipilot":  "KwaiKAT",
	"alibaba":    "Qwen",
	"tencent":    "Hunyuan",
	"xiaomi":     "XiaomiMiMo",
	"longcat":    "LongCat",
	"mistral":    "Mistral",
	"nvidia":     "Nvidia",
	"bytedance":  "Doubao",
	"stepfun":    "Stepfun",
	"meta":       "Meta",
	"ibm":        "IBM",
}

func (c *autoModelMetaCache) lookup(catalogSvc *CatalogService, normID string) autoModelMeta {
	if normID == "" {
		return autoModelMeta{Type: string(model.TypeChat)}
	}

	data, hash := catalogSvc.CachedOrFallbackData()
	index := c.getOrBuildIndex(data, hash)
	if meta, ok := index[normID]; ok {
		return meta
	}

	dev, icon := inferDeveloperAndIcon(normID)
	return autoModelMeta{
		Name:      normID,
		Developer: dev,
		Icon:      icon,
		Type:      inferModelType(normID),
	}
}

func (c *autoModelMetaCache) getOrBuildIndex(data []byte, hash string) map[string]autoModelMeta {
	c.mu.RLock()
	if c.contentHash == hash && c.byNormID != nil {
		idx := c.byNormID
		c.mu.RUnlock()
		return idx
	}
	c.mu.RUnlock()

	built := buildExactCatalogMetaIndex(data)

	c.mu.Lock()
	c.contentHash = hash
	c.byNormID = built
	c.mu.Unlock()
	return built
}

func buildExactCatalogMetaIndex(data []byte) map[string]autoModelMeta {
	result := make(map[string]autoModelMeta)
	if len(data) == 0 {
		return result
	}

	var catalog catalogFile
	if err := json.Unmarshal(data, &catalog); err != nil {
		return result
	}

	providers := sortedStringKeys(catalog.Providers)
	for _, provider := range providers {
		isOfficialProvider := slices.Contains(DefaultDeveloperIDs, provider)
		for _, entry := range catalog.Providers[provider].Models {
			id := modelString(entry, "id")
			normID := NormalizeAutoModelID(id)
			if normID == "" {
				continue
			}

			developer := catalogEntryDeveloper(provider, entry)
			icon := developerIconByID[developer]
			if icon == "" {
				inferredDev, inferredIcon := inferDeveloperAndIcon(normID)
				if developer == "" {
					developer = inferredDev
				}
				icon = inferredIcon
			}

			name := modelString(entry, "display_name")
			if name == "" {
				name = modelString(entry, "name")
			}
			if name == "" {
				name = normID
			}

			modelType := catalogModelType(modelString(entry, "type"))
			if modelType == "" {
				modelType = inferModelType(normID)
			}

			candidate := autoModelMeta{
				Name:      name,
				Developer: developer,
				Icon:      icon,
				Type:      modelType,
				official:  isOfficialProvider && (developer == "" || provider == developer),
			}

			existing, exists := result[normID]
			if !exists || (!existing.official && candidate.official) {
				result[normID] = candidate
			}
		}
	}

	return result
}

func catalogEntryDeveloper(provider string, entry map[string]any) string {
	canonical := modelString(entry, "canonical_model_id")
	developer, _, ok := strings.Cut(canonical, "/")
	if !ok {
		developer = ""
	}
	switch developer {
	case "moonshotai":
		developer = "moonshot"
	case "deepseek-ai":
		developer = "deepseek"
	case "qwen":
		developer = "alibaba"
	case "zhipuai", "z-ai":
		developer = "zai"
	}
	if developer == "" && slices.Contains(DefaultDeveloperIDs, provider) {
		developer = provider
	}
	return developer
}

func inferDeveloperAndIcon(normID string) (developer, icon string) {
	switch {
	case strings.HasPrefix(normID, "gpt-"),
		strings.HasPrefix(normID, "chatgpt-"),
		strings.HasPrefix(normID, "o1"),
		strings.HasPrefix(normID, "o3"),
		strings.HasPrefix(normID, "o4"),
		strings.HasPrefix(normID, "dall-e"),
		strings.HasPrefix(normID, "sora"),
		strings.HasPrefix(normID, "text-embedding"):
		developer = "openai"
	case strings.HasPrefix(normID, "claude-"):
		developer = "anthropic"
	case strings.HasPrefix(normID, "gemini-"),
		strings.HasPrefix(normID, "gemma-"),
		strings.HasPrefix(normID, "imagen-"),
		strings.HasPrefix(normID, "veo-"):
		developer = "google"
	case strings.HasPrefix(normID, "deepseek-"):
		developer = "deepseek"
	case strings.HasPrefix(normID, "qwen"),
		strings.HasPrefix(normID, "qwq"):
		developer = "alibaba"
	case strings.HasPrefix(normID, "grok-"):
		developer = "xai"
	case strings.HasPrefix(normID, "kimi-"),
		strings.HasPrefix(normID, "moonshot-"):
		developer = "moonshot"
	case strings.HasPrefix(normID, "glm-"):
		developer = "zai"
	case strings.HasPrefix(normID, "minimax"),
		strings.HasPrefix(normID, "abab"):
		developer = "minimax"
	case strings.HasPrefix(normID, "mistral"),
		strings.HasPrefix(normID, "codestral"),
		strings.HasPrefix(normID, "pixtral"):
		developer = "mistral"
	case strings.HasPrefix(normID, "llama-"),
		strings.HasPrefix(normID, "llama3"),
		strings.HasPrefix(normID, "llama4"):
		developer = "meta"
	case strings.HasPrefix(normID, "hunyuan"):
		developer = "tencent"
	case strings.HasPrefix(normID, "doubao"):
		developer = "bytedance"
	case strings.HasPrefix(normID, "step-"):
		developer = "stepfun"
	}
	return developer, developerIconByID[developer]
}

func inferModelType(normID string) string {
	switch {
	case strings.Contains(normID, "embed"):
		return string(model.TypeEmbedding)
	case strings.Contains(normID, "rerank"):
		return string(model.TypeRerank)
	case strings.Contains(normID, "image"),
		strings.Contains(normID, "imagen"),
		strings.Contains(normID, "dall-e"),
		strings.Contains(normID, "flux"):
		return string(model.TypeImageGeneration)
	case strings.Contains(normID, "video"),
		strings.Contains(normID, "veo"),
		strings.Contains(normID, "sora"):
		return string(model.TypeVideoGeneration)
	default:
		return string(model.TypeChat)
	}
}
