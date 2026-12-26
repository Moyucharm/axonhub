package objects

import (
	"fmt"
	"strings"
)

const (
	MaxModelAliases     = 50
	MaxModelAliasLength = 256
)

// ValidateModelAliases checks alias length, forbidden control characters, and unique alias count limits.
func ValidateModelAliases(aliases []string) error {
	if len(aliases) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(aliases))
	for _, raw := range aliases {
		alias := strings.TrimSpace(raw)
		if alias == "" {
			continue
		}
		if len(alias) > MaxModelAliasLength {
			return fmt.Errorf("model alias %q exceeds max length %d", alias, MaxModelAliasLength)
		}
		if strings.ContainsAny(alias, "\r\n\x00") {
			return fmt.Errorf("model alias %q contains invalid control characters", alias)
		}
		seen[alias] = struct{}{}
	}
	if len(seen) > MaxModelAliases {
		return fmt.Errorf("model aliases exceed max count %d", MaxModelAliases)
	}
	return nil
}

type ModelCardReasoning struct {
	Supported bool `json:"supported"`
	Default   bool `json:"default"`
}

type ModelCardModalities struct {
	// "text","image","video"
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

type ModelCardCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

// CatalogPrice records how a single reference rate is maintained. Legacy cards
// have no entries and their existing prices remain under administrator control.
type CatalogPrice struct {
	Canonical string `json:"canonical,omitempty"`
	Provider  string `json:"provider,omitempty"`
	ModelID   string `json:"modelID,omitempty"`
	Follow    bool   `json:"follow,omitempty"`
	Missing   bool   `json:"missing,omitempty"`
}

type ModelCardLimit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

type ModelCard struct {
	Reasoning ModelCardReasoning `json:"reasoning"`
	// ReasoningEfforts lists the reasoning effort levels the model accepts, using the
	// unified values from llm/reasoning.go. Nil means the levels are unknown.
	ReasoningEfforts []string                `json:"reasoningEfforts"`
	ToolCall         bool                    `json:"toolCall"`
	Temperature      bool                    `json:"temperature"`
	Modalities       ModelCardModalities     `json:"modalities"`
	Vision           bool                    `json:"vision"`
	CatalogAliases   []string                `json:"catalogAliases,omitempty"`
	CatalogPrices    map[string]CatalogPrice `json:"catalogPrices,omitempty"`
	Cost             ModelCardCost           `json:"cost"`
	Limit            ModelCardLimit          `json:"limit"`
	Knowledge        string                  `json:"knowledge"`
	ReleaseDate      string                  `json:"releaseDate"`
	LastUpdated      string                  `json:"lastUpdated"`
}

type ModelSettings struct {
	DisableDeveloperSettingsInheritance bool                `json:"disableDeveloperSettingsInheritance"`
	Associations                        []*ModelAssociation `json:"associations"`
	LoadBalancerStrategy                string              `json:"loadBalancerStrategy"`
	TraceStickyMode                     string              `json:"traceStickyMode"`
	PublicAvailabilityEnabled           *bool               `json:"publicAvailabilityEnabled,omitempty"`
	Aliases                             []string            `json:"aliases,omitempty"`
}

// IsPublicAvailabilityEnabled reports whether the model card opts into the public status page.
func (s *ModelSettings) IsPublicAvailabilityEnabled() bool {
	return s != nil && s.PublicAvailabilityEnabled != nil && *s.PublicAvailabilityEnabled
}

// NormalizeModelAliases trims, deduplicates, and removes empty entries or entries matching primaryModelID.
func NormalizeModelAliases(primaryModelID string, raw []string) []string {
	primary := strings.TrimSpace(primaryModelID)
	seen := make(map[string]struct{}, len(raw))
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		alias := strings.TrimSpace(item)
		if alias == "" || alias == primary {
			continue
		}
		if _, exists := seen[alias]; exists {
			continue
		}
		seen[alias] = struct{}{}
		result = append(result, alias)
	}
	return result
}

// NormalizedAliases returns the card's non-nil normalized entry aliases.
func (s *ModelSettings) NormalizedAliases(primaryModelID string) []string {
	if s == nil || len(s.Aliases) == 0 {
		return []string{}
	}
	return NormalizeModelAliases(primaryModelID, s.Aliases)
}

// HasAlias reports whether candidate matches one of this model card's entry aliases exactly.
// Candidate is matched verbatim (matching cache-key lookup semantics); only persisted settings entries are trimmed.
func (s *ModelSettings) HasAlias(primaryModelID, candidate string) bool {
	if s == nil || candidate == "" || candidate == strings.TrimSpace(primaryModelID) {
		return false
	}
	for _, item := range s.Aliases {
		if strings.TrimSpace(item) == candidate {
			return true
		}
	}
	return false
}

// ModelEntryIDs returns the card's primary model ID followed by its normalized entry aliases.
func ModelEntryIDs(primaryModelID string, s *ModelSettings) []string {
	primary := strings.TrimSpace(primaryModelID)
	aliases := s.NormalizedAliases(primary)
	if primary == "" {
		return aliases
	}
	entries := make([]string, 0, 1+len(aliases))
	entries = append(entries, primary)
	entries = append(entries, aliases...)
	return entries
}

const (
	ModelAssociationConditionFieldPromptTokens        = "prompt_tokens"
	ModelAssociationConditionFieldStream              = "stream"
	ModelAssociationConditionFieldRequestFormat       = "request_format"
	ModelAssociationConditionFieldReasoningEffort     = "reasoning_effort"
	ModelAssociationConditionFieldDailyTime           = "daily_time"
	ModelAssociationConditionFieldHasImage            = "has_image"
	ModelAssociationConditionFieldHasVideo            = "has_video"
	ModelAssociationConditionFieldHasDocument         = "has_document"
	ModelAssociationConditionFieldHasAudio            = "has_audio"
	ModelAssociationConditionFieldRequestHeader       = "request_header"
	ModelAssociationConditionFieldRequestHeaderPrefix = "request_header."
)

type ModelAssociation struct {
	// channel_model: the specified model id in the specified channel
	// channel_regex: the specified pattern in the specified channel
	// regex: the pattern for all channels
	// model: the specified model id
	// channel_tags_model: the specified model id in channels with specified tags (OR logic)
	// channel_tags_regex: the specified pattern in channels with specified tags (OR logic)
	Type             string                       `json:"type"`
	Priority         int                          `json:"priority"` // Lower value = higher priority, default 0
	Disabled         bool                         `json:"disabled"`
	When             *ModelAssociationWhen        `json:"when,omitempty"`
	ChannelModel     *ChannelModelAssociation     `json:"channelModel"`
	ChannelRegex     *ChannelRegexAssociation     `json:"channelRegex"`
	Regex            *RegexAssociation            `json:"regex"`
	ModelID          *ModelIDAssociation          `json:"modelId"`
	ChannelTagsModel *ChannelTagsModelAssociation `json:"channelTagsModel"`
	ChannelTagsRegex *ChannelTagsRegexAssociation `json:"channelTagsRegex"`
}

type ModelAssociationWhen struct {
	Enabled   bool       `json:"enabled"`
	Condition *Condition `json:"condition,omitempty"`
}

type ExcludeAssociation struct {
	ChannelNamePattern string   `json:"channelNamePattern"`
	ChannelIds         []int    `json:"channelIds"`
	ChannelTags        []string `json:"channelTags"`
}

type ChannelModelAssociation struct {
	ChannelID int    `json:"channelId"`
	ModelID   string `json:"modelId"`
}

type ChannelRegexAssociation struct {
	ChannelID int    `json:"channelId"`
	Pattern   string `json:"pattern"`
}

type RegexAssociation struct {
	Pattern string                `json:"pattern"`
	Exclude []*ExcludeAssociation `json:"exclude"`
}

type ModelIDAssociation struct {
	ModelID string                `json:"modelId"`
	Exclude []*ExcludeAssociation `json:"exclude"`
}

type ChannelTagsModelAssociation struct {
	ChannelTags []string `json:"channelTags"`
	ModelID     string   `json:"modelId"`
}

type ChannelTagsRegexAssociation struct {
	ChannelTags []string `json:"channelTags"`
	Pattern     string   `json:"pattern"`
}

// Field returns the named basic reference rate on the card.
func (c *ModelCardCost) Field(name string) *float64 {
	switch name {
	case "input":
		return &c.Input
	case "output":
		return &c.Output
	case "cacheRead":
		return &c.CacheRead
	case "cacheWrite":
		return &c.CacheWrite
	default:
		return nil
	}
}

// ReferencePrice distinguishes a missing quote from a configured zero rate.
func (c *ModelCard) ReferencePrice(field string) *float64 {
	if c == nil || c.CatalogPrices[field].Missing {
		return nil
	}
	return c.Cost.Field(field)
}
