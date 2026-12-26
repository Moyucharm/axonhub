// 职责: 定义公开模型可用性状态页的展示窗口枚举、自动发现配置、自定义排序及其验证与持久化方法。
// 关联文件:
//   internal/server/biz/system.go
//   internal/server/biz/model_probe.go
//   internal/server/biz/model_probe_query.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/gql/model.resolvers.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   写入配置时严格校验范围、上限、自重定向与环路并返回 ValidationError，避免静默吞掉管理员配置。
//   读取配置时保持宽容规范化，防止历史或手工修改的脏数据导致读取失败。
package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

const (
	// SystemKeyPublicStatusModelOrder stores the custom display order (JSON []string of model_id)
	// for models shown on the public model availability status page.
	SystemKeyPublicStatusModelOrder = "system_public_status_model_order"

	// SystemKeyPublicStatusDefaultRange stores the default display window (1h/6h/12h/24h/3d)
	// for the public model availability status page, independent of channel probe settings.
	SystemKeyPublicStatusDefaultRange = "system_public_status_default_range"

	// SystemKeyPublicStatusAutoConfig stores automatic hot-model discovery configuration (JSON PublicStatusAutoConfig)
	// for the public model availability status page.
	SystemKeyPublicStatusAutoConfig = "system_public_status_auto_config"
)

// PublicStatusRange represents a display time window on the public model availability status page.
type PublicStatusRange string

const (
	PublicStatusRange1Hour   PublicStatusRange = "1h"
	PublicStatusRange6Hours  PublicStatusRange = "6h"
	PublicStatusRange12Hours PublicStatusRange = "12h"
	PublicStatusRange24Hours PublicStatusRange = "24h"
	PublicStatusRange3Days   PublicStatusRange = "3d"
)

// ParsePublicStatusRange parses a query or stored range string.
func ParsePublicStatusRange(raw string) (PublicStatusRange, bool) {
	switch PublicStatusRange(strings.TrimSpace(raw)) {
	case PublicStatusRange1Hour:
		return PublicStatusRange1Hour, true
	case PublicStatusRange6Hours:
		return PublicStatusRange6Hours, true
	case PublicStatusRange12Hours:
		return PublicStatusRange12Hours, true
	case PublicStatusRange24Hours:
		return PublicStatusRange24Hours, true
	case PublicStatusRange3Days:
		return PublicStatusRange3Days, true
	default:
		return "", false
	}
}

// RangeMinutes returns the total duration in minutes covered by the display range.
func (r PublicStatusRange) RangeMinutes() int {
	switch r {
	case PublicStatusRange1Hour:
		return 60
	case PublicStatusRange6Hours:
		return 360
	case PublicStatusRange12Hours:
		return 720
	case PublicStatusRange24Hours:
		return 1440
	case PublicStatusRange3Days:
		return 4320
	default:
		return 360
	}
}

// DisplayIntervalMinutes returns the bucket size in minutes used to render the health bar.
func (r PublicStatusRange) DisplayIntervalMinutes() int {
	switch r {
	case PublicStatusRange1Hour:
		return 5
	case PublicStatusRange6Hours:
		return 15
	case PublicStatusRange12Hours:
		return 30
	case PublicStatusRange24Hours:
		return 60
	case PublicStatusRange3Days:
		return 180
	default:
		return 15
	}
}

// MarshalGQL implements the graphql.Marshaler interface for PublicStatusRange.
func (r PublicStatusRange) MarshalGQL(w io.Writer) {
	var s string

	switch r {
	case PublicStatusRange1Hour:
		s = "ONE_HOUR"
	case PublicStatusRange6Hours:
		s = "SIX_HOURS"
	case PublicStatusRange12Hours:
		s = "TWELVE_HOURS"
	case PublicStatusRange24Hours:
		s = "TWENTY_FOUR_HOURS"
	case PublicStatusRange3Days:
		s = "THREE_DAYS"
	default:
		s = "SIX_HOURS"
	}

	_, _ = io.WriteString(w, `"`+s+`"`)
}

// UnmarshalGQL implements the graphql.Unmarshaler interface for PublicStatusRange.
func (r *PublicStatusRange) UnmarshalGQL(v any) error {
	str, ok := v.(string)
	if !ok {
		return fmt.Errorf("PublicStatusRange must be a string")
	}

	switch str {
	case "ONE_HOUR":
		*r = PublicStatusRange1Hour
	case "SIX_HOURS":
		*r = PublicStatusRange6Hours
	case "TWELVE_HOURS":
		*r = PublicStatusRange12Hours
	case "TWENTY_FOUR_HOURS":
		*r = PublicStatusRange24Hours
	case "THREE_DAYS":
		*r = PublicStatusRange3Days
	default:
		return fmt.Errorf("invalid PublicStatusRange: %s", str)
	}

	return nil
}

const (
	DefaultPublicStatusAutoMaxModels   = 10
	MaxPublicStatusAutoMaxModels       = 50
	DefaultPublicStatusAutoMinRequests = 10
	MaxPublicStatusAutoMinRequests     = 100000
	MaxPublicStatusExcludedModels      = 200
	MaxPublicStatusAliasRedirects      = 200
	MaxPublicStatusModelOrder          = 500
	MaxPublicStatusModelOrderItemLen   = 256
)

// PublicStatusAliasRedirect merges a normalized auto-discovered model ID into a target model ID.
type PublicStatusAliasRedirect struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// PublicStatusAutoConfig controls automatic discovery of frequently used models on the public status page.
type PublicStatusAutoConfig struct {
	Enabled        bool                        `json:"enabled"`
	MaxModels      int                         `json:"maxModels"`
	MinRequests    int                         `json:"minRequests"`
	ExcludedModels []string                    `json:"excludedModels"`
	AliasRedirects []PublicStatusAliasRedirect `json:"aliasRedirects"`
}

// PublicStatusSettings groups all administrator-configurable public status page settings.
type PublicStatusSettings struct {
	DefaultRange PublicStatusRange      `json:"defaultRange"`
	ModelOrder   []string               `json:"modelOrder"`
	Auto         PublicStatusAutoConfig `json:"auto"`
}

// UpdatePublicStatusSettingsInput holds optional partial updates for public status settings.
type UpdatePublicStatusSettingsInput struct {
	DefaultRange *PublicStatusRange      `json:"defaultRange,omitempty"`
	ModelOrder   []string                `json:"modelOrder,omitempty"`
	Auto         *PublicStatusAutoConfig `json:"auto,omitempty"`
}

func defaultPublicStatusAutoConfig() PublicStatusAutoConfig {
	return PublicStatusAutoConfig{
		Enabled:        false,
		MaxModels:      DefaultPublicStatusAutoMaxModels,
		MinRequests:    DefaultPublicStatusAutoMinRequests,
		ExcludedModels: []string{},
		AliasRedirects: []PublicStatusAliasRedirect{},
	}
}

func isSelfAliasRedirect(fromNorm, toRaw, toNorm string) bool {
	// Allow redirecting a bare normalized auto ID to a prefixed card ID with the same normalized name
	// (e.g. "gpt-4o" -> "azure/gpt-4o") so admins can disambiguate among prefixed cards.
	return fromNorm == toNorm && toRaw == toNorm
}

func createsAliasRedirectCycle(existing map[string]string, from, to string) bool {
	// An explicit provider-prefixed target terminates resolution (matching resolveAliasRedirectTarget).
	if strings.Contains(to, "/") {
		return false
	}

	curr := NormalizeAutoModelID(to)
	visited := map[string]struct{}{from: {}}
	for curr != "" {
		if _, seen := visited[curr]; seen {
			return true
		}
		visited[curr] = struct{}{}
		next, ok := existing[curr]
		if !ok {
			return false
		}
		if strings.Contains(next, "/") {
			return false
		}
		curr = NormalizeAutoModelID(next)
	}
	return false
}

// validatePublicStatusAutoConfig strictly validates admin writes before persisting so invalid
// limits, self-redirects, or redirect cycles surface explicit errors instead of being silently dropped.
func validatePublicStatusAutoConfig(cfg PublicStatusAutoConfig) (PublicStatusAutoConfig, error) {
	if cfg.MaxModels < 1 || cfg.MaxModels > MaxPublicStatusAutoMaxModels {
		return PublicStatusAutoConfig{}, xerrors.ValidationError(
			fmt.Sprintf("maxModels must be between 1 and %d", MaxPublicStatusAutoMaxModels),
		)
	}
	if cfg.MinRequests < 1 || cfg.MinRequests > MaxPublicStatusAutoMinRequests {
		return PublicStatusAutoConfig{}, xerrors.ValidationError(
			fmt.Sprintf("minRequests must be between 1 and %d", MaxPublicStatusAutoMinRequests),
		)
	}

	excludedSeen := make(map[string]struct{}, len(cfg.ExcludedModels))
	excluded := make([]string, 0, len(cfg.ExcludedModels))
	for _, raw := range cfg.ExcludedModels {
		norm := NormalizeAutoModelID(raw)
		if norm == "" {
			continue
		}
		if _, exists := excludedSeen[norm]; exists {
			continue
		}
		excludedSeen[norm] = struct{}{}
		excluded = append(excluded, norm)
		if len(excluded) > MaxPublicStatusExcludedModels {
			return PublicStatusAutoConfig{}, xerrors.ValidationError(
				fmt.Sprintf("excludedModels exceeds max count %d", MaxPublicStatusExcludedModels),
			)
		}
	}
	slices.Sort(excluded)
	cfg.ExcludedModels = excluded

	redirectByFrom := make(map[string]string, len(cfg.AliasRedirects))
	for _, item := range cfg.AliasRedirects {
		from := NormalizeAutoModelID(item.From)
		to := strings.TrimSpace(item.To)
		toNorm := NormalizeAutoModelID(to)
		if from == "" || to == "" || toNorm == "" {
			return PublicStatusAutoConfig{}, xerrors.ValidationError("alias redirect source and target must not be empty")
		}
		if isSelfAliasRedirect(from, to, toNorm) {
			return PublicStatusAutoConfig{}, xerrors.ValidationError(
				fmt.Sprintf("alias redirect %q -> %q cannot target itself", from, to),
			)
		}
		if prevTo, duplicate := redirectByFrom[from]; duplicate && prevTo != to {
			return PublicStatusAutoConfig{}, xerrors.ValidationError(
				fmt.Sprintf("duplicate alias redirect source %q", from),
			)
		}
		redirectByFrom[from] = to
	}
	if len(redirectByFrom) > MaxPublicStatusAliasRedirects {
		return PublicStatusAutoConfig{}, xerrors.ValidationError(
			fmt.Sprintf("aliasRedirects exceeds max count %d", MaxPublicStatusAliasRedirects),
		)
	}

	sources := make([]string, 0, len(redirectByFrom))
	for from := range redirectByFrom {
		sources = append(sources, from)
	}
	slices.Sort(sources)

	accepted := make(map[string]string, len(sources))
	redirects := make([]PublicStatusAliasRedirect, 0, len(sources))
	for _, from := range sources {
		to := redirectByFrom[from]
		if createsAliasRedirectCycle(accepted, from, to) {
			return PublicStatusAutoConfig{}, xerrors.ValidationError(
				fmt.Sprintf("alias redirect %q -> %q introduces a cycle", from, to),
			)
		}
		accepted[from] = to
		redirects = append(redirects, PublicStatusAliasRedirect{From: from, To: to})
	}
	cfg.AliasRedirects = redirects

	return cfg, nil
}

// normalizePublicStatusAutoConfig defensively cleans persisted config on reads so legacy
// or out-of-range stored data never breaks reads.
func normalizePublicStatusAutoConfig(cfg PublicStatusAutoConfig) PublicStatusAutoConfig {
	if cfg.MaxModels <= 0 {
		cfg.MaxModels = DefaultPublicStatusAutoMaxModels
	} else if cfg.MaxModels > MaxPublicStatusAutoMaxModels {
		cfg.MaxModels = MaxPublicStatusAutoMaxModels
	}

	if cfg.MinRequests <= 0 {
		cfg.MinRequests = DefaultPublicStatusAutoMinRequests
	} else if cfg.MinRequests > MaxPublicStatusAutoMinRequests {
		cfg.MinRequests = MaxPublicStatusAutoMinRequests
	}

	excludedSeen := make(map[string]struct{}, len(cfg.ExcludedModels))
	excluded := make([]string, 0, len(cfg.ExcludedModels))
	for _, raw := range cfg.ExcludedModels {
		norm := NormalizeAutoModelID(raw)
		if norm == "" {
			continue
		}
		if _, exists := excludedSeen[norm]; exists {
			continue
		}
		excludedSeen[norm] = struct{}{}
		excluded = append(excluded, norm)
		if len(excluded) >= MaxPublicStatusExcludedModels {
			break
		}
	}
	slices.Sort(excluded)
	cfg.ExcludedModels = excluded

	redirectByFrom := make(map[string]string, len(cfg.AliasRedirects))
	for _, item := range cfg.AliasRedirects {
		from := NormalizeAutoModelID(item.From)
		to := strings.TrimSpace(item.To)
		toNorm := NormalizeAutoModelID(to)
		if from == "" || to == "" || toNorm == "" || isSelfAliasRedirect(from, to, toNorm) {
			continue
		}
		redirectByFrom[from] = to
	}

	sources := make([]string, 0, len(redirectByFrom))
	for from := range redirectByFrom {
		sources = append(sources, from)
	}
	slices.Sort(sources)

	accepted := make(map[string]string, len(sources))
	redirects := make([]PublicStatusAliasRedirect, 0, len(sources))
	for _, from := range sources {
		if len(redirects) >= MaxPublicStatusAliasRedirects {
			break
		}
		to := redirectByFrom[from]
		if createsAliasRedirectCycle(accepted, from, to) {
			continue
		}
		accepted[from] = to
		redirects = append(redirects, PublicStatusAliasRedirect{From: from, To: to})
	}
	cfg.AliasRedirects = redirects

	return cfg
}

func validatePublicStatusModelOrder(modelIDs []string) ([]string, error) {
	if len(modelIDs) == 0 {
		return []string{}, nil
	}

	seen := make(map[string]struct{}, len(modelIDs))
	result := make([]string, 0, len(modelIDs))
	for _, raw := range modelIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if len(id) > MaxPublicStatusModelOrderItemLen {
			return nil, xerrors.ValidationError(
				fmt.Sprintf("model order item %q exceeds max length %d", id, MaxPublicStatusModelOrderItemLen),
			)
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
		if len(result) > MaxPublicStatusModelOrder {
			return nil, xerrors.ValidationError(
				fmt.Sprintf("modelOrder exceeds max count %d", MaxPublicStatusModelOrder),
			)
		}
	}
	return result, nil
}

func normalizePublicStatusModelOrder(modelIDs []string) []string {
	if len(modelIDs) == 0 {
		return []string{}
	}

	seen := make(map[string]struct{}, len(modelIDs))
	result := make([]string, 0, min(len(modelIDs), MaxPublicStatusModelOrder))
	for _, raw := range modelIDs {
		id := strings.TrimSpace(raw)
		if id == "" || len(id) > MaxPublicStatusModelOrderItemLen {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
		if len(result) >= MaxPublicStatusModelOrder {
			break
		}
	}
	return result
}

// PublicStatusModelOrder retrieves the custom model display order for the public status page.
func (s *SystemService) PublicStatusModelOrder(ctx context.Context) ([]string, error) {
	value, err := s.getSystemValue(ctx, SystemKeyPublicStatusModelOrder)
	if err != nil {
		if ent.IsNotFound(err) {
			return []string{}, nil
		}

		return nil, fmt.Errorf("failed to get public status model order: %w", err)
	}

	var order []string
	if err := json.Unmarshal([]byte(value), &order); err != nil {
		return nil, fmt.Errorf("failed to unmarshal public status model order: %w", err)
	}

	return normalizePublicStatusModelOrder(order), nil
}

// PublicStatusModelOrderOrDefault retrieves the custom model display order or returns an empty slice.
func (s *SystemService) PublicStatusModelOrderOrDefault(ctx context.Context) []string {
	order, err := s.PublicStatusModelOrder(ctx)
	if err != nil {
		log.Warn(ctx, "failed to get public status model order", log.Cause(err))
		return nil
	}

	return order
}

// SetPublicStatusModelOrder validates and saves the custom model display order for the public status page.
func (s *SystemService) SetPublicStatusModelOrder(ctx context.Context, modelIDs []string) error {
	normalized, err := validatePublicStatusModelOrder(modelIDs)
	if err != nil {
		return err
	}
	jsonBytes, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("failed to marshal public status model order: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyPublicStatusModelOrder, string(jsonBytes))
}

// PublicStatusDefaultRange retrieves the admin-configured default display window for the public status page.
func (s *SystemService) PublicStatusDefaultRange(ctx context.Context) (PublicStatusRange, error) {
	value, err := s.getSystemValue(ctx, SystemKeyPublicStatusDefaultRange)
	if err != nil {
		if ent.IsNotFound(err) {
			return PublicStatusRange6Hours, nil
		}

		return "", fmt.Errorf("failed to get public status default range: %w", err)
	}

	parsed, ok := ParsePublicStatusRange(value)
	if !ok {
		return PublicStatusRange6Hours, nil
	}
	return parsed, nil
}

// PublicStatusDefaultRangeOrDefault retrieves the default display window or falls back to 6h.
func (s *SystemService) PublicStatusDefaultRangeOrDefault(ctx context.Context) PublicStatusRange {
	r, err := s.PublicStatusDefaultRange(ctx)
	if err != nil {
		log.Warn(ctx, "failed to get public status default range", log.Cause(err))
		return PublicStatusRange6Hours
	}
	return r
}

// SetPublicStatusDefaultRange persists the admin-configured default display window for the public status page.
func (s *SystemService) SetPublicStatusDefaultRange(ctx context.Context, r PublicStatusRange) error {
	parsed, ok := ParsePublicStatusRange(string(r))
	if !ok {
		return xerrors.ValidationError(fmt.Sprintf("invalid public status default range: %q", r))
	}

	return s.setSystemValue(ctx, SystemKeyPublicStatusDefaultRange, string(parsed))
}

// PublicStatusAutoConfig retrieves the automatic hot-model discovery configuration for the public status page.
func (s *SystemService) PublicStatusAutoConfig(ctx context.Context) (PublicStatusAutoConfig, error) {
	value, err := s.getSystemValue(ctx, SystemKeyPublicStatusAutoConfig)
	if err != nil {
		if ent.IsNotFound(err) {
			return defaultPublicStatusAutoConfig(), nil
		}

		return PublicStatusAutoConfig{}, fmt.Errorf("failed to get public status auto config: %w", err)
	}

	var cfg PublicStatusAutoConfig
	if err := json.Unmarshal([]byte(value), &cfg); err != nil {
		return PublicStatusAutoConfig{}, fmt.Errorf("failed to unmarshal public status auto config: %w", err)
	}

	return normalizePublicStatusAutoConfig(cfg), nil
}

// PublicStatusAutoConfigOrDefault retrieves the automatic discovery configuration or returns defaults on error.
func (s *SystemService) PublicStatusAutoConfigOrDefault(ctx context.Context) PublicStatusAutoConfig {
	cfg, err := s.PublicStatusAutoConfig(ctx)
	if err != nil {
		log.Warn(ctx, "failed to get public status auto config", log.Cause(err))
		return defaultPublicStatusAutoConfig()
	}
	return cfg
}

// SetPublicStatusAutoConfig validates and persists the automatic hot-model discovery configuration.
func (s *SystemService) SetPublicStatusAutoConfig(ctx context.Context, cfg PublicStatusAutoConfig) error {
	validated, err := validatePublicStatusAutoConfig(cfg)
	if err != nil {
		return err
	}
	jsonBytes, err := json.Marshal(validated)
	if err != nil {
		return fmt.Errorf("failed to marshal public status auto config: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyPublicStatusAutoConfig, string(jsonBytes))
}

// PublicStatusSettings retrieves the complete public status configuration for admin management.
func (s *SystemService) PublicStatusSettings(ctx context.Context) (*PublicStatusSettings, error) {
	defaultRange, err := s.PublicStatusDefaultRange(ctx)
	if err != nil {
		return nil, err
	}
	modelOrder, err := s.PublicStatusModelOrder(ctx)
	if err != nil {
		return nil, err
	}
	if modelOrder == nil {
		modelOrder = []string{}
	}
	autoCfg, err := s.PublicStatusAutoConfig(ctx)
	if err != nil {
		return nil, err
	}
	return &PublicStatusSettings{
		DefaultRange: defaultRange,
		ModelOrder:   modelOrder,
		Auto:         autoCfg,
	}, nil
}
