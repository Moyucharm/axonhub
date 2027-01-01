// 职责: 管理模型配置，并通过共享 Model 索引缓存提供模型路由读取。
// 关联文件:
//
//	internal/server/biz/model_catalog_apply.go
//	internal/server/biz/model_cache.go
//	internal/server/biz/channel.go
//	internal/server/orchestrator/candidates.go
//
// 注意事项:
//
//	缓存读取仍执行 Model 查询权限检查，返回的缓存实体及嵌套配置不可修改。

package biz

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"sync"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/samber/lo"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/pkg/xregexp"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/llm/httpclient"
)

type ModelServiceParams struct {
	fx.In

	Catalog    *CatalogService
	ModelCache *ModelCacheService

	ChannelService *ChannelService
	SystemService  *SystemService
	Ent            *ent.Client
}

func NewModelService(params ModelServiceParams) *ModelService {
	return &ModelService{
		catalog:    params.Catalog,
		modelCache: params.ModelCache,
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		channelService: params.ChannelService,
		systemService:  params.SystemService,
	}
}

const (
	enabledModelListCacheTTL        = 30 * time.Second
	enabledModelListCacheMaxEntries = 32
)

type enabledModelListCacheKey struct {
	channelCacheVersion int64
	channelScopeHash    uint64
	modelCacheGen       uint64
	settingsSig         uint64
}

type enabledModelListCacheEntry struct {
	facades  []ModelFacade
	cachedAt time.Time
}

type ModelService struct {
	*AbstractService

	catalog    *CatalogService
	modelCache *ModelCacheService

	channelService *ChannelService
	systemService  *SystemService

	listCacheMu sync.RWMutex
	listCache   map[enabledModelListCacheKey]enabledModelListCacheEntry
}

// validateModelSettings validates regex patterns in model settings.
func (svc *ModelService) validateModelSettings(settings *objects.ModelSettings) error {
	return validateModelSettings(settings)
}

func validateModelSettings(settings *objects.ModelSettings) error {
	if settings == nil {
		return nil
	}

	settings.NormalizeRoutingPolicy()
	if !objects.IsValidLoadBalancerStrategy(settings.LoadBalancerStrategy) {
		return fmt.Errorf("invalid load balancer strategy %q", settings.LoadBalancerStrategy)
	}
	if !objects.IsValidTraceStickyMode(settings.TraceStickyMode) {
		return fmt.Errorf("invalid trace sticky mode %q", settings.TraceStickyMode)
	}

	if err := validateModelAliases(settings.Aliases); err != nil {
		return err
	}

	if len(settings.Associations) == 0 {
		return nil
	}

	for _, assoc := range settings.Associations {
		if assoc == nil {
			continue
		}

		if err := validateModelAssociationWhen(assoc.When); err != nil {
			return fmt.Errorf("invalid when condition: %w", err)
		}

		// Validate ChannelRegex pattern
		if assoc.ChannelRegex != nil && assoc.ChannelRegex.Pattern != "" {
			if err := xregexp.ValidateRegex(assoc.ChannelRegex.Pattern); err != nil {
				return fmt.Errorf("invalid regex pattern in channel_regex association: %w", err)
			}
		}

		// Validate ChannelTagsRegex pattern
		if assoc.ChannelTagsRegex != nil && assoc.ChannelTagsRegex.Pattern != "" {
			if err := xregexp.ValidateRegex(assoc.ChannelTagsRegex.Pattern); err != nil {
				return fmt.Errorf("invalid regex pattern in channel_tags_regex association: %w", err)
			}
		}

		// Validate Regex pattern
		if assoc.Regex != nil && assoc.Regex.Pattern != "" {
			if err := xregexp.ValidateRegex(assoc.Regex.Pattern); err != nil {
				return fmt.Errorf("invalid regex pattern in regex association: %w", err)
			}
		}

		// Validate Exclude patterns
		if assoc.Regex != nil && len(assoc.Regex.Exclude) > 0 {
			for _, exclude := range assoc.Regex.Exclude {
				if exclude.ChannelNamePattern != "" {
					if err := xregexp.ValidateRegex(exclude.ChannelNamePattern); err != nil {
						return fmt.Errorf("invalid regex pattern in exclude rule: %w", err)
					}
				}
			}
		}

		if assoc.ModelID != nil && len(assoc.ModelID.Exclude) > 0 {
			for _, exclude := range assoc.ModelID.Exclude {
				if exclude.ChannelNamePattern != "" {
					if err := xregexp.ValidateRegex(exclude.ChannelNamePattern); err != nil {
						return fmt.Errorf("invalid regex pattern in exclude rule: %w", err)
					}
				}
			}
		}
	}

	return nil
}

func validateModelAssociationWhen(when *objects.ModelAssociationWhen) error {
	if when == nil {
		return nil
	}

	if !when.Enabled {
		return nil
	}

	if when.Condition == nil {
		return fmt.Errorf("at least one supported when condition is required")
	}

	return validateFilterConditionNode(when.Condition, filterValidationOptions{
		AllowNestedGroups: true,
		MaxNestedLevels:   3,
	})
}

type filterValidationOptions struct {
	AllowNestedGroups bool
	MaxNestedLevels   int
}

func validateFilterConditionNode(condition *objects.Condition, opts filterValidationOptions) error {
	return validateFilterConditionNodeAtDepth(condition, opts, 1, true)
}

func validateFilterConditionNodeAtDepth(condition *objects.Condition, opts filterValidationOptions, depth int, requireGroup bool) error {
	if condition == nil {
		return nil
	}

	nodeType := condition.Type
	if nodeType == "" {
		nodeType = objects.ConditionTypeGroup
	}

	if requireGroup && nodeType != objects.ConditionTypeGroup {
		return fmt.Errorf("root when condition must be a group")
	}

	switch nodeType {
	case objects.ConditionTypeGroup:
		if len(condition.Conditions) == 0 {
			return fmt.Errorf("condition requires at least one condition or group")
		}

		if opts.MaxNestedLevels > 0 && depth > opts.MaxNestedLevels {
			return fmt.Errorf("condition nesting depth must not exceed %d", opts.MaxNestedLevels)
		}

		for _, child := range condition.Conditions {
			if child.Type == objects.ConditionTypeGroup {
				if !opts.AllowNestedGroups {
					return fmt.Errorf("nested condition groups are not allowed")
				}
			}

			if err := validateFilterConditionNodeAtDepth(&child, opts, depth+1, false); err != nil {
				return err
			}
		}

		return nil
	case "", objects.ConditionTypeCondition:
		return validateFilterLeaf(*condition)
	default:
		return fmt.Errorf("unsupported condition type %q", condition.Type)
	}
}

func validateFilterLeaf(condition objects.Condition) error {
	if condition.Field == "" {
		return fmt.Errorf("condition field is required")
	}

	if strings.HasPrefix(condition.Field, objects.ModelAssociationConditionFieldRequestHeaderPrefix) {
		return validateRequestHeaderLeaf(condition)
	}

	switch condition.Field {
	case objects.ModelAssociationConditionFieldPromptTokens:
		return validatePromptTokensLeaf(condition)
	case objects.ModelAssociationConditionFieldStream:
		return validateBoolEqualityLeaf(condition, objects.ModelAssociationConditionFieldStream)
	case objects.ModelAssociationConditionFieldRequestFormat,
		objects.ModelAssociationConditionFieldReasoningEffort:
		return validateStringEqualityLeaf(condition, condition.Field)
	case objects.ModelAssociationConditionFieldDailyTime:
		return validateDailyTimeLeaf(condition)
	case objects.ModelAssociationConditionFieldHasImage,
		objects.ModelAssociationConditionFieldHasVideo,
		objects.ModelAssociationConditionFieldHasDocument,
		objects.ModelAssociationConditionFieldHasAudio:
		return validateBoolEqualityLeaf(condition, condition.Field)
	default:
		return fmt.Errorf("unsupported condition field %q", condition.Field)
	}
}

func validatePromptTokensLeaf(condition objects.Condition) error {
	switch condition.Operator {
	case "lt", "lte", "gt", "gte", "<", "<=", ">", ">=":
	default:
		return fmt.Errorf("unsupported condition operator %q for prompt_tokens", condition.Operator)
	}

	value, ok, err := filterConditionValueToInt64(condition)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("condition value for prompt_tokens must be an integer")
	}

	if value < 0 {
		return fmt.Errorf("prompt_tokens must be greater than or equal to 0")
	}

	return nil
}

func validateBoolEqualityLeaf(condition objects.Condition, field string) error {
	switch condition.Operator {
	case "eq", "ne", "=", "==", "!=":
	default:
		return fmt.Errorf("unsupported condition operator %q for %s", condition.Operator, field)
	}

	switch condition.Value.(type) {
	case bool:
		return nil
	default:
		return fmt.Errorf("condition value for %s must be a boolean, got %T", field, condition.Value)
	}
}

func validateStringEqualityLeaf(condition objects.Condition, field string) error {
	switch condition.Operator {
	case "eq", "ne", "=", "==", "!=":
	default:
		return fmt.Errorf("unsupported condition operator %q for %s", condition.Operator, field)
	}

	value, ok := condition.Value.(string)
	if !ok || value == "" {
		return fmt.Errorf("condition value for %s must be a non-empty string", field)
	}

	return nil
}

func validateDailyTimeLeaf(condition objects.Condition) error {
	switch condition.Operator {
	case "within", "not_within":
	default:
		return fmt.Errorf("unsupported condition operator %q for daily_time", condition.Operator)
	}

	value, ok := condition.Value.(string)
	if !ok || value == "" {
		return fmt.Errorf("condition value for daily_time must be a daily time range")
	}

	if _, _, err := xtime.ParseDailyTimeRange(value); err != nil {
		return err
	}

	return nil
}

func validateRequestHeaderLeaf(condition objects.Condition) error {
	switch strings.TrimSpace(strings.ToLower(condition.Operator)) {
	case "eq", "ne", "=", "==", "!=", "<>", "contains", "not_contains", "start_with", "end_with":
	default:
		return fmt.Errorf("unsupported condition operator %q for request_header", condition.Operator)
	}

	headerName := strings.TrimSpace(strings.TrimPrefix(condition.Field, objects.ModelAssociationConditionFieldRequestHeaderPrefix))
	if headerName == "" {
		return fmt.Errorf("request header name is required")
	}
	if len(headerName) > 256 {
		return fmt.Errorf("request header name is too long")
	}
	if httpclient.IsSensitiveHeader(headerName) {
		return fmt.Errorf("request header %q is sensitive and cannot be used in conditions", headerName)
	}

	value, ok := condition.Value.(string)
	if !ok || value == "" {
		return fmt.Errorf("condition value for request_header must be a non-empty string")
	}

	return nil
}

func filterValueToInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case json.Number:
		vv, err := v.Int64()
		return vv, err == nil
	case float64:
		return int64(v), float64(int64(v)) == v
	default:
		return 0, false
	}
}

func filterConditionValueToInt64(condition objects.Condition) (int64, bool, error) {
	value, ok := filterValueToInt64(condition.Value)
	return value, ok, nil
}

// defaultModelIDAssociation is the exact-match rule every newly created model
// starts with, so a fresh model is routable without manual configuration.
func defaultModelIDAssociation(modelID string) *objects.ModelAssociation {
	return &objects.ModelAssociation{
		Type:    "model",
		ModelID: &objects.ModelIDAssociation{ModelID: modelID},
	}
}

// hasModelAssociations reports whether the settings carry at least one rule.
func hasModelAssociations(settings *objects.ModelSettings) bool {
	return settings != nil && len(lo.Compact(settings.Associations)) > 0
}

// withDefaultModelIDAssociation fills in the exact-match rule for models created
// without any association, returning a copy so caller-owned settings are never
// written to. Callers supplying their own rules are left untouched, and only the
// create paths call this, so rules removed later stay removed. The rule always
// carries the caller's model ID verbatim, so it can never drift from the
// persisted model_id.
func withDefaultModelIDAssociation(settings *objects.ModelSettings, modelID string) *objects.ModelSettings {
	if strings.TrimSpace(modelID) == "" || hasModelAssociations(settings) {
		return settings
	}

	withDefault := objects.ModelSettings{}
	if settings != nil {
		withDefault = *settings
	}

	withDefault.Associations = []*objects.ModelAssociation{defaultModelIDAssociation(modelID)}

	return &withDefault
}

// withModelCreateDefaults adds the exact-match rule only when the model would
// otherwise have no effective association: none of its own and none inherited
// from the developer-level rules. Models already routing through inherited rules
// keep exactly the channel set their developer configuration defines.
func (svc *ModelService) withModelCreateDefaults(
	ctx context.Context,
	settings *objects.ModelSettings,
	developer string,
	modelID string,
) *objects.ModelSettings {
	if hasModelAssociations(settings) {
		return settings
	}

	// Only channel/channel-tag rules are inheritable, so anything else leaves the
	// model without effective rules and still needs the exact-match rule. Disabled
	// rules are skipped at request time, so they cannot keep a model routable.
	if settings == nil || !settings.DisableDeveloperSettingsInheritance {
		inherited := inheritDeveloperAssociationsForModel(
			developerAssociationsForDeveloper(svc.modelSettingsOrDefault(ctx), developer),
			modelID,
		)
		enabled := lo.Filter(inherited, func(assoc *objects.ModelAssociation, _ int) bool {
			return !assoc.Disabled
		})
		if len(enabled) > 0 {
			return settings
		}
	}

	return withDefaultModelIDAssociation(settings, modelID)
}

// IndexModelsByEntryID builds a deterministic lookup map from model entry ID (primary ModelID
// and configured settings.aliases) to its owning Model entity. Primary ModelIDs always take
// precedence over aliases; callers should pass models ordered by ID ascending for stability.
func IndexModelsByEntryID(models []*ent.Model) map[string]*ent.Model {
	byEntry := make(map[string]*ent.Model, len(models))
	for _, m := range models {
		if m == nil {
			continue
		}
		if primary := strings.TrimSpace(m.ModelID); primary != "" {
			if _, exists := byEntry[primary]; !exists {
				byEntry[primary] = m
			}
		}
	}
	for _, m := range models {
		if m == nil {
			continue
		}
		for _, alias := range m.Settings.NormalizedAliases(m.ModelID) {
			if _, exists := byEntry[alias]; !exists {
				byEntry[alias] = m
			}
		}
	}
	return byEntry
}

func validateModelAliases(aliases []string) error {
	if err := objects.ValidateModelAliases(aliases); err != nil {
		return xerrors.ValidationError(err.Error())
	}
	return nil
}

type modelEntryCheck struct {
	modelID string
	aliases []string
}

func (svc *ModelService) validateModelEntryUniqueness(ctx context.Context, excludeID int, entries []modelEntryCheck) error {
	batchOwners := make(map[string]string, len(entries)*2)
	for _, entry := range entries {
		primary := strings.TrimSpace(entry.modelID)
		if primary == "" {
			return xerrors.ValidationError("model ID must not be empty")
		}
		if owner, exists := batchOwners[primary]; exists {
			return xerrors.ValidationError(fmt.Sprintf("duplicate model entry %q in batch (conflicts with %q)", primary, owner))
		}
		batchOwners[primary] = primary
		for _, alias := range objects.NormalizeModelAliases(primary, entry.aliases) {
			if owner, exists := batchOwners[alias]; exists {
				return xerrors.ValidationError(fmt.Sprintf("duplicate model alias %q in batch (conflicts with %q)", alias, owner))
			}
			batchOwners[alias] = primary
		}
	}

	db := svc.entFromContext(ctx)
	existingModels, err := authz.RunAsHost(ctx, db, "validate-model-entry-uniqueness", func(hostCtx context.Context) ([]*ent.Model, error) {
		query := ent.FromContext(hostCtx).Model.Query().Order(ent.Asc(model.FieldID))
		if excludeID > 0 {
			query = query.Where(model.IDNEQ(excludeID))
		}
		return query.Select(model.FieldID, model.FieldModelID, model.FieldSettings).All(hostCtx)
	})
	if err != nil {
		return fmt.Errorf("failed to check model entry uniqueness: %w", err)
	}

	existingPrimary := make(map[string]*ent.Model, len(existingModels))
	existingAliasOwner := make(map[string]*ent.Model)
	for _, m := range existingModels {
		if m == nil {
			continue
		}
		if primary := strings.TrimSpace(m.ModelID); primary != "" {
			existingPrimary[primary] = m
		}
		for _, alias := range m.Settings.NormalizedAliases(m.ModelID) {
			if _, exists := existingAliasOwner[alias]; !exists {
				existingAliasOwner[alias] = m
			}
		}
	}

	for _, entry := range entries {
		primary := strings.TrimSpace(entry.modelID)
		if existingPrimary[primary] != nil {
			return xerrors.DuplicateNameError("model", primary)
		}
		if owner := existingAliasOwner[primary]; owner != nil {
			return xerrors.ValidationError(fmt.Sprintf("model ID %q is already used as an alias by model %q", primary, owner.ModelID))
		}
		for _, alias := range objects.NormalizeModelAliases(primary, entry.aliases) {
			if owner := existingPrimary[alias]; owner != nil {
				return xerrors.ValidationError(fmt.Sprintf("model alias %q is already used by model %q", alias, owner.ModelID))
			}
			if owner := existingAliasOwner[alias]; owner != nil {
				return xerrors.ValidationError(fmt.Sprintf("model alias %q is already used by model %q", alias, owner.ModelID))
			}
		}
	}

	return nil
}

// CreateModel creates a new model with the provided input.
func (svc *ModelService) CreateModel(ctx context.Context, input ent.CreateModelInput) (*ent.Model, error) {
	return svc.CreateModelWithPriceEdits(ctx, input, nil)
}

func (svc *ModelService) CreateModelWithPriceEdits(ctx context.Context, input ent.CreateModelInput, edits []ManualPriceEdit) (*ent.Model, error) {
	input.ModelID = strings.TrimSpace(input.ModelID)
	if input.ModelID == "" {
		return nil, xerrors.ValidationError("model ID must not be empty")
	}
	input.Settings = svc.withModelCreateDefaults(ctx, input.Settings, input.Developer, input.ModelID)

	if err := applyManualPriceEdits(input.ModelCard, edits); err != nil {
		return nil, err
	}
	// Validate regex patterns and entry aliases in settings if provided
	if err := svc.validateModelSettings(input.Settings); err != nil {
		return nil, err
	}

	var normalizedAliases []string
	if input.Settings != nil {
		cloned := *input.Settings
		cloned.Aliases = objects.NormalizeModelAliases(input.ModelID, cloned.Aliases)
		input.Settings = &cloned
		normalizedAliases = cloned.Aliases
	}

	var created *ent.Model
	outerTx := ent.TxFromContext(ctx)
	var unwrap bool
	err := svc.RunInTransaction(ctx, func(txCtx context.Context) error {
		unwrap = outerTx == nil && ent.TxFromContext(txCtx) != nil
		db := svc.entFromContext(txCtx)

		createBuilder := db.Model.Create().SetInput(input)
		if input.Remark != nil {
			createBuilder.SetRemark(*input.Remark)
		}
		if err := model.Policy.EvalMutation(txCtx, createBuilder.Mutation()); err != nil {
			return err
		}
		if err := acquireModelEntryWriteLock(txCtx, db); err != nil {
			return err
		}
		if err := svc.validateModelEntryUniqueness(txCtx, 0, []modelEntryCheck{{
			modelID: input.ModelID,
			aliases: normalizedAliases,
		}}); err != nil {
			return err
		}

		saved, err := createBuilder.Save(txCtx)
		if err != nil {
			return fmt.Errorf("failed to create model: %w", err)
		}
		created = saved
		return nil
	})
	if err != nil {
		return nil, err
	}
	if unwrap && created != nil {
		created.Unwrap()
	}
	return created, nil
}

// BulkCreateModels creates multiple models with the provided inputs.
func (svc *ModelService) BulkCreateModels(ctx context.Context, inputs []*ent.CreateModelInput) ([]*ent.Model, error) {
	if len(inputs) == 0 {
		if err := model.Policy.EvalMutation(ctx, svc.entFromContext(ctx).Model.Create().Mutation()); err != nil {
			return nil, err
		}
		return []*ent.Model{}, nil
	}

	// Prepare per-row copies so an injected association never reaches the caller's inputs
	// and a rejected row leaves no half-applied default behind. Validation still normalizes
	// the caller's settings in place (empty routing policies become defaults).
	createInputs := make([]ent.CreateModelInput, len(inputs))
	entryChecks := make([]modelEntryCheck, len(inputs))

	for i, input := range inputs {
		createInput := *input
		createInput.ModelID = strings.TrimSpace(createInput.ModelID)
		if createInput.ModelID == "" {
			return nil, xerrors.ValidationError("model ID must not be empty")
		}
		createInput.Settings = svc.withModelCreateDefaults(ctx, createInput.Settings, createInput.Developer, createInput.ModelID)

		if err := svc.validateModelSettings(createInput.Settings); err != nil {
			return nil, err
		}

		var normalizedAliases []string
		if createInput.Settings != nil {
			cloned := *createInput.Settings
			cloned.Aliases = objects.NormalizeModelAliases(createInput.ModelID, cloned.Aliases)
			createInput.Settings = &cloned
			normalizedAliases = cloned.Aliases
		}

		createInputs[i] = createInput
		entryChecks[i] = modelEntryCheck{
			modelID: createInput.ModelID,
			aliases: normalizedAliases,
		}
	}

	var created []*ent.Model
	outerTx := ent.TxFromContext(ctx)
	var unwrap bool
	err := svc.RunInTransaction(ctx, func(txCtx context.Context) error {
		unwrap = outerTx == nil && ent.TxFromContext(txCtx) != nil
		db := svc.entFromContext(txCtx)

		bulk := make([]*ent.ModelCreate, len(createInputs))
		for i, input := range createInputs {
			createBuilder := db.Model.Create().SetInput(input)
			if input.Remark != nil {
				createBuilder.SetRemark(*input.Remark)
			}
			if err := model.Policy.EvalMutation(txCtx, createBuilder.Mutation()); err != nil {
				return err
			}
			bulk[i] = createBuilder
		}

		if err := acquireModelEntryWriteLock(txCtx, db); err != nil {
			return err
		}
		if err := svc.validateModelEntryUniqueness(txCtx, 0, entryChecks); err != nil {
			return err
		}

		saved, err := db.Model.CreateBulk(bulk...).Save(txCtx)
		if err != nil {
			return fmt.Errorf("failed to bulk create models: %w", err)
		}
		created = saved
		return nil
	})
	if err != nil {
		return nil, err
	}
	if unwrap {
		for _, m := range created {
			if m != nil {
				m.Unwrap()
			}
		}
	}
	return created, nil
}

// UpdateModel updates an existing model with the provided input.
func (svc *ModelService) UpdateModel(ctx context.Context, id int, input *ent.UpdateModelInput) (*ent.Model, error) {
	return svc.UpdateModelWithPriceEdits(ctx, id, input, nil, nil)
}

func (svc *ModelService) UpdateModelWithPriceEdits(ctx context.Context, id int, input *ent.UpdateModelInput, edited []ManualPriceEdit, expected *string) (*ent.Model, error) {
	var updated *ent.Model
	outerTx := ent.TxFromContext(ctx)
	var unwrap bool
	err := svc.RunInTransaction(ctx, func(ctx context.Context) error {
		unwrap = outerTx == nil && ent.TxFromContext(ctx) != nil
		var err error
		updated, err = svc.updateModel(ctx, id, input, edited, expected)
		return err
	})
	if err != nil {
		return nil, err
	}
	if unwrap {
		updated.Unwrap()
	}
	return updated, nil
}

func lockedModel(ctx context.Context, db *ent.Client, query *ent.ModelQuery) (*ent.Model, error) {
	if db.Driver().Dialect() != dialect.SQLite {
		query.Modify(func(s *sql.Selector) { s.ForUpdate() })
	}
	return query.Only(ctx)
}

func (svc *ModelService) updateModel(ctx context.Context, id int, input *ent.UpdateModelInput, edited []ManualPriceEdit, expected *string) (*ent.Model, error) {
	// Validate regex patterns in settings if provided
	if input.Settings != nil {
		if err := svc.validateModelSettings(input.Settings); err != nil {
			return nil, err
		}
	}

	var trimmedModelID *string
	if input.ModelID != nil {
		v := strings.TrimSpace(*input.ModelID)
		if v == "" {
			return nil, xerrors.ValidationError("model ID must not be empty")
		}
		trimmedModelID = &v
	}

	mut := svc.entFromContext(ctx).Model.UpdateOneID(id).
		SetNillableDeveloper(input.Developer).
		SetNillableModelID(trimmedModelID).
		SetNillableType(input.Type).
		SetNillableName(input.Name).
		SetNillableGroup(input.Group).
		SetNillableStatus(input.Status).
		SetNillableIcon(input.Icon)

	if len(edited) > 0 && input.ModelCard == nil {
		return nil, xerrors.ValidationError("price edits require a model card")
	}
	checkEntries := trimmedModelID != nil || input.Settings != nil
	needOriginal := input.ModelCard != nil || expected != nil || checkEntries
	var (
		effectiveModelID string
		effectiveAliases []string
	)
	if needOriginal {
		if err := model.Policy.EvalMutation(ctx, mut.Mutation()); err != nil {
			return nil, err
		}
		// Acquire the model entry write lock BEFORE locking the models row so every write path
		// (CreateModel, BulkCreateModels, UpdateModel, catalog import) locks systems -> models in the same order.
		if checkEntries {
			if err := acquireModelEntryWriteLock(ctx, svc.entFromContext(ctx)); err != nil {
				return nil, err
			}
		}
		original, err := authz.RunAsHost(ctx, svc.entFromContext(ctx), "preserve-model-reference-prices", func(hostCtx context.Context) (*ent.Model, error) {
			db := ent.FromContext(hostCtx)
			return lockedModel(hostCtx, db, db.Model.Query().Where(model.IDEQ(id)))
		})
		if err != nil {
			return nil, err
		}
		if expected != nil {
			version, err := ModelEditVersion(original)
			if err != nil {
				return nil, err
			}
			if version != *expected {
				return nil, xerrors.ValidationError("model changed since it was opened")
			}
		}
		if input.ModelCard != nil {
			preserveCatalogPrices(original.ModelCard, input.ModelCard)
			if err := applyManualPriceEdits(input.ModelCard, edited); err != nil {
				return nil, err
			}
			mut.SetModelCard(input.ModelCard)
		}

		effectiveModelID = strings.TrimSpace(original.ModelID)
		if trimmedModelID != nil {
			effectiveModelID = *trimmedModelID
		}

		if input.Settings != nil {
			clonedSettings := *input.Settings
			if clonedSettings.PublicAvailabilityEnabled == nil && original.Settings != nil && original.Settings.PublicAvailabilityEnabled != nil {
				preserved := *original.Settings.PublicAvailabilityEnabled
				clonedSettings.PublicAvailabilityEnabled = &preserved
			}
			if clonedSettings.Aliases == nil && original.Settings != nil && original.Settings.Aliases != nil {
				clonedSettings.Aliases = slices.Clone(original.Settings.Aliases)
			}
			clonedSettings.Aliases = objects.NormalizeModelAliases(effectiveModelID, clonedSettings.Aliases)
			input.Settings = &clonedSettings
			effectiveAliases = clonedSettings.Aliases
		} else if trimmedModelID != nil {
			if original.Settings != nil && len(original.Settings.Aliases) > 0 {
				clonedSettings := *original.Settings
				clonedSettings.Aliases = objects.NormalizeModelAliases(effectiveModelID, clonedSettings.Aliases)
				mut.SetSettings(&clonedSettings)
				effectiveAliases = clonedSettings.Aliases
			}
		}
	}

	if checkEntries {
		if err := svc.validateModelEntryUniqueness(ctx, id, []modelEntryCheck{{
			modelID: effectiveModelID,
			aliases: effectiveAliases,
		}}); err != nil {
			return nil, err
		}
	}

	if input.Settings != nil {
		mut.SetSettings(input.Settings)
	}

	if input.Remark != nil {
		mut.SetRemark(*input.Remark)
	}

	if input.ClearRemark {
		mut.ClearRemark()
	}

	model, err := mut.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update model: %w", err)
	}

	return model, nil
}

// UpdateModelStatus updates the status of a model.
func (svc *ModelService) UpdateModelStatus(ctx context.Context, id int, status model.Status) (*ent.Model, error) {
	model, err := svc.entFromContext(ctx).Model.UpdateOneID(id).
		SetStatus(status).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update model status: %w", err)
	}

	return model, nil
}

// DeleteModel deletes a model by ID.
func (svc *ModelService) DeleteModel(ctx context.Context, id int) error {
	if err := svc.entFromContext(ctx).Model.DeleteOneID(id).Exec(ctx); err != nil {
		return fmt.Errorf("failed to delete model: %w", err)
	}

	return nil
}

// BulkArchiveModels archives multiple models by their IDs.
func (svc *ModelService) BulkArchiveModels(ctx context.Context, ids []int) error {
	_, err := svc.entFromContext(ctx).Model.Update().
		Where(model.IDIn(ids...)).
		SetStatus(model.StatusArchived).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to bulk archive models: %w", err)
	}

	return nil
}

// BulkDisableModels disables multiple models by their IDs.
func (svc *ModelService) BulkDisableModels(ctx context.Context, ids []int) error {
	_, err := svc.entFromContext(ctx).Model.Update().
		Where(model.IDIn(ids...)).
		SetStatus(model.StatusDisabled).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to bulk disable models: %w", err)
	}

	return nil
}

// BulkEnableModels enables multiple models by their IDs.
func (svc *ModelService) BulkEnableModels(ctx context.Context, ids []int) error {
	_, err := svc.entFromContext(ctx).Model.Update().
		Where(model.IDIn(ids...)).
		SetStatus(model.StatusEnabled).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to bulk enable models: %w", err)
	}

	return nil
}

// BulkDeleteModels deletes multiple models by their IDs.
func (svc *ModelService) BulkDeleteModels(ctx context.Context, ids []int) error {
	_, err := svc.entFromContext(ctx).Model.Delete().
		Where(model.IDIn(ids...)).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("failed to bulk delete models: %w", err)
	}

	return nil
}

// QueryModelChannelConnections queries channels and their models based on model associations.
// Results are ordered by the matching order of associations.
func (svc *ModelService) QueryModelChannelConnections(ctx context.Context, associations []*objects.ModelAssociation) ([]*ModelChannelConnection, error) {
	if len(associations) == 0 {
		return []*ModelChannelConnection{}, nil
	}

	// Query all enabled/disabled channels
	channels, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.StatusIn(channel.StatusEnabled, channel.StatusDisabled)).
		Order(channel.ByOrderingWeight(sql.OrderDesc())).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query channels: %w", err)
	}

	if len(channels) == 0 {
		return []*ModelChannelConnection{}, nil
	}

	// Use the shared MatchAssociations function
	return MatchConnections(associations, lo.Map(channels, func(ch *ent.Channel, _ int) *Channel {
		return &Channel{Channel: ch}
	})), nil
}

// GetModelByModelID retrieves a read-only model by its modelId and status.
// Callers must not mutate the entity or its nested settings/model card.
func (svc *ModelService) GetModelByModelID(ctx context.Context, modelID string, status model.Status) (*ent.Model, error) {
	client := svc.entFromContext(ctx)
	if err := model.Policy.EvalQuery(ctx, client.Model.Query()); err != nil {
		return nil, err
	}
	var (
		item *ent.Model
		err  error
	)
	if svc.modelCache != nil {
		item, err = svc.modelCache.get(ctx, client, modelID)
	} else {
		item, err = getModelByEntryIDDirect(ctx, client, modelID)
	}
	if err != nil {
		return nil, err
	}
	if item.Status != status {
		return nil, &ent.NotFoundError{}
	}
	return item, nil
}

// ListModels retrieves all models that have explicit Model entity configuration.
// Returns models with their status.
func (svc *ModelService) ListModels(ctx context.Context, statusIn []model.Status) ([]*ModelIdentityWithStatus, error) {
	query := svc.entFromContext(ctx).Model.Query()

	// Apply status filter if provided
	if len(statusIn) > 0 {
		query = query.Where(model.StatusIn(statusIn...))
	} else {
		// Default to enabled models only
		query = query.Where(model.StatusEQ(model.StatusEnabled))
	}

	models, err := query.Order(ent.Asc(model.FieldID)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query configured models: %w", err)
	}

	// Convert to ModelIdentityWithStatus with deterministic primary-first, alias-second precedence.
	result := make([]*ModelIdentityWithStatus, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, m := range models {
		primary := strings.TrimSpace(m.ModelID)
		if primary == "" {
			continue
		}
		if _, exists := seen[primary]; exists {
			continue
		}
		seen[primary] = struct{}{}
		result = append(result, &ModelIdentityWithStatus{
			ID:     primary,
			Status: channel.Status(m.Status.String()),
		})
	}
	for _, m := range models {
		status := channel.Status(m.Status.String())
		for _, alias := range m.Settings.NormalizedAliases(m.ModelID) {
			if _, exists := seen[alias]; exists {
				continue
			}
			seen[alias] = struct{}{}
			result = append(result, &ModelIdentityWithStatus{
				ID:     alias,
				Status: status,
			})
		}
	}

	return result, nil
}

// ListEnabledModels returns all unique models across all enabled channels,
// considering model mappings, prefixes, and auto-trimmed models.
// It uses GetModelEntries to reduce code duplication.
// When QueryAllChannelModels in system settings is false, it returns configured models instead.
// If an API key is present in context and has an active profile with modelIDs configured,
// only those models will be returned.
// When HideUnroutableModelsInList is true, configured models with no capable
// endpoint on the key-scoped channels are omitted from this public list.
func (svc *ModelService) ListEnabledModels(ctx context.Context) ([]ModelFacade, error) {
	var (
		channels = svc.channelService.GetEnabledChannels()
		profile  *objects.APIKeyProfile
	)

	ctx = authz.WithScopeDecision(ctx, scopes.ScopeReadChannels)

	if apiKey, ok := contexts.GetAPIKey(ctx); ok && apiKey != nil {
		// Project-level profile filtering (upper boundary)
		if projectProfile := apiKey.Edges.Project.GetActiveProfile(); projectProfile != nil {
			if len(projectProfile.ChannelIDs) > 0 {
				channels = lo.Filter(channels, func(ch *Channel, _ int) bool {
					return lo.Contains(projectProfile.ChannelIDs, ch.ID)
				})
			}

			if len(projectProfile.ChannelTags) > 0 {
				channels = lo.Filter(channels, func(ch *Channel, _ int) bool {
					return projectProfile.MatchChannelTags(ch.Tags)
				})
			}
		}

		// Key-level profile filtering (narrows further within project scope)
		profile = apiKey.GetActiveProfile()

		if profile != nil && len(profile.ChannelIDs) > 0 {
			channels = lo.Filter(channels, func(ch *Channel, _ int) bool {
				return lo.Contains(profile.ChannelIDs, ch.ID)
			})
		}

		if profile != nil && len(profile.ChannelTags) > 0 {
			channels = lo.Filter(channels, func(ch *Channel, _ int) bool {
				return profile.MatchChannelTags(ch.Tags)
			})
		}
	}

	var allowedModelIDs []string
	if profile != nil && len(profile.ModelIDs) > 0 {
		allowedModelIDs = profile.ModelIDs
	}

	client := svc.entFromContext(ctx)
	if err := model.Policy.EvalQuery(ctx, client.Model.Query()); err != nil {
		return nil, err
	}

	settings := svc.modelSettingsOrDefault(ctx)
	canUseCache := svc.modelCache != nil && ent.TxFromContext(ctx) == nil && client == svc.db
	var cacheKey enabledModelListCacheKey
	if canUseCache {
		cacheKey = enabledModelListCacheKey{
			channelCacheVersion: svc.channelService.GetCacheVersion(),
			channelScopeHash:    hashChannelScopeForModelList(channels),
			modelCacheGen:       svc.modelCache.PublishedGeneration(),
			settingsSig:         hashSystemModelSettingsForList(settings),
		}
		if cached, ok := svc.getCachedEnabledModelList(cacheKey, time.Now()); ok {
			return filterAndCloneModelFacades(cached, allowedModelIDs), nil
		}
	}

	// Query configured Model entities (used in both modes)
	configuredModels, suppressedIDs, err := svc.queryConfiguredModelFacadesWithSettings(ctx, channels, settings)
	if err != nil {
		return nil, err
	}

	var allModels []ModelFacade
	if !settings.QueryAllChannelModels {
		allModels = configuredModels
	} else {
		// QueryAllChannelModels=true: merge configured models (higher priority) with channel models
		var (
			models    = configuredModels
			modelSet  = make(map[string]bool, len(configuredModels)+len(suppressedIDs))
			blacklist = settings.ModelBlacklistRegex
		)

		for _, m := range configuredModels {
			modelSet[m.ID] = true
		}
		// Hidden configured IDs must not reappear as channel-derived facades.
		// Routing still binds those IDs to the configured associations.
		for id := range suppressedIDs {
			modelSet[id] = true
		}

		for _, ch := range channels {
			entries := ch.GetModelEntries()

			for requestModel := range entries {
				if modelSet[requestModel] {
					continue
				}

				// Channel-derived models matching the blacklist regex are excluded.
				// Configured Model entities above are not affected. Cache the decision
				// in modelSet so the same model ID coming from another channel skips
				// the regex match.
				if blacklist != "" && xregexp.MatchString(blacklist, requestModel) {
					modelSet[requestModel] = true
					continue
				}

				modelSet[requestModel] = true

				models = append(models, ModelFacade{
					ID:          requestModel,
					DisplayName: requestModel,
					CreatedAt:   ch.CreatedAt,
					Created:     ch.CreatedAt.Unix(),
					OwnedBy:     ch.Channel.Type.String(),
				})
			}
		}
		allModels = models
	}

	if canUseCache {
		svc.storeCachedEnabledModelList(cacheKey, allModels, time.Now())
	}

	return filterAndCloneModelFacades(allModels, allowedModelIDs), nil
}

func (svc *ModelService) getCachedEnabledModelList(key enabledModelListCacheKey, now time.Time) ([]ModelFacade, bool) {
	svc.listCacheMu.RLock()
	defer svc.listCacheMu.RUnlock()
	if svc.listCache == nil {
		return nil, false
	}
	entry, ok := svc.listCache[key]
	if !ok || now.Sub(entry.cachedAt) >= enabledModelListCacheTTL {
		return nil, false
	}
	return entry.facades, true
}

func (svc *ModelService) storeCachedEnabledModelList(key enabledModelListCacheKey, facades []ModelFacade, now time.Time) {
	snapshot := slices.Clone(facades)
	svc.listCacheMu.Lock()
	defer svc.listCacheMu.Unlock()
	if svc.listCache == nil {
		svc.listCache = make(map[enabledModelListCacheKey]enabledModelListCacheEntry, 4)
	} else if len(svc.listCache) >= enabledModelListCacheMaxEntries {
		for k, v := range svc.listCache {
			if now.Sub(v.cachedAt) >= enabledModelListCacheTTL {
				delete(svc.listCache, k)
			}
		}
		if len(svc.listCache) >= enabledModelListCacheMaxEntries {
			clear(svc.listCache)
		}
	}
	svc.listCache[key] = enabledModelListCacheEntry{
		facades:  snapshot,
		cachedAt: now,
	}
}

func filterAndCloneModelFacades(facades []ModelFacade, allowedModelIDs []string) []ModelFacade {
	if len(allowedModelIDs) == 0 {
		return slices.Clone(facades)
	}
	allowedSet := make(map[string]struct{}, len(allowedModelIDs))
	for _, id := range allowedModelIDs {
		allowedSet[id] = struct{}{}
	}
	filtered := make([]ModelFacade, 0, min(len(facades), len(allowedSet)))
	for _, m := range facades {
		if _, ok := allowedSet[m.ID]; ok {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func hashChannelScopeForModelList(channels []*Channel) uint64 {
	h := fnv.New64a()
	var buf [16]byte
	binary.LittleEndian.PutUint64(buf[:8], uint64(len(channels)))
	_, _ = h.Write(buf[:8])
	for _, ch := range channels {
		if ch == nil || ch.Channel == nil {
			continue
		}
		binary.LittleEndian.PutUint64(buf[:8], uint64(ch.ID))
		binary.LittleEndian.PutUint64(buf[8:], uint64(ch.UpdatedAt.UnixNano()))
		_, _ = h.Write(buf[:])
	}
	return h.Sum64()
}

func hashSystemModelSettingsForList(settings *SystemModelSettings) uint64 {
	h := fnv.New64a()
	if settings == nil {
		return h.Sum64()
	}
	raw, err := json.Marshal(settings)
	if err == nil {
		_, _ = h.Write(raw)
	}
	return h.Sum64()
}

// queryConfiguredModelFacadesWithSettings queries enabled Model entities and returns them
// as ModelFacades resolved against the given channel set and system model settings.
// suppressedIDs are configured model IDs omitted as structurally unroutable; callers that
// merge channel-derived models must treat them as already seen so they are not resurrected.
func (svc *ModelService) queryConfiguredModelFacadesWithSettings(
	ctx context.Context,
	channels []*Channel,
	systemSettings *SystemModelSettings,
) ([]ModelFacade, map[string]struct{}, error) {
	enabledModels, err := svc.entFromContext(ctx).
		Model.
		Query().
		Where(model.StatusEQ(model.StatusEnabled)).
		Order(ent.Asc(model.FieldID)).
		All(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list configured models: %w", err)
	}

	primaryOwners := make(map[string]int, len(enabledModels))
	for _, m := range enabledModels {
		if primary := strings.TrimSpace(m.ModelID); primary != "" {
			if _, exists := primaryOwners[primary]; !exists {
				primaryOwners[primary] = m.ID
			}
		}
	}

	var models []ModelFacade
	seen := make(map[string]struct{}, len(enabledModels))
	suppressedIDs := make(map[string]struct{})
	if systemSettings == nil {
		systemSettings = svc.modelSettingsOrDefault(ctx)
	}

	for _, m := range enabledModels {
		entryIDs := objects.ModelEntryIDs(m.ModelID, m.Settings)

		effectiveAssociations := EffectiveModelAssociations(systemSettings, m)
		connections := MatchConnections(effectiveAssociations, channels)
		if len(connections) == 0 {
			continue
		}

		if systemSettings.HideUnroutableModelsInList && !hasCapableEndpointForModel(m, connections) {
			for _, entryID := range entryIDs {
				if ownerID, isPrimary := primaryOwners[entryID]; isPrimary && ownerID != m.ID {
					continue
				}
				suppressedIDs[entryID] = struct{}{}
			}
			continue
		}

		for _, entryID := range entryIDs {
			if ownerID, isPrimary := primaryOwners[entryID]; isPrimary && ownerID != m.ID {
				continue
			}
			if _, exists := seen[entryID]; exists {
				continue
			}
			seen[entryID] = struct{}{}
			models = append(models, ModelFacade{
				ID:          entryID,
				DisplayName: entryID,
				CreatedAt:   m.CreatedAt,
				Created:     m.CreatedAt.Unix(),
				OwnedBy:     "configured",
			})
		}
	}

	return models, suppressedIDs, nil
}

// CountAssociatedChannels counts the number of unique channels associated with the given model associations.
func (svc *ModelService) CountAssociatedChannels(ctx context.Context, associations []*objects.ModelAssociation) (int, error) {
	return svc.countAssociatedChannels(ctx, associations)
}

// CountModelAssociatedChannels counts associated channels after applying developer-level inherited associations.
func (svc *ModelService) CountModelAssociatedChannels(ctx context.Context, m *ent.Model) (int, error) {
	return svc.countAssociatedChannels(ctx, EffectiveModelAssociations(svc.modelSettingsOrDefault(ctx), m))
}

func (svc *ModelService) QueryUnassociatedChannels(ctx context.Context) ([]*UnassociatedChannel, error) {
	channels, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.StatusIn(channel.StatusEnabled, channel.StatusDisabled)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query channels: %w", err)
	}

	if len(channels) == 0 {
		return []*UnassociatedChannel{}, nil
	}

	models, err := svc.entFromContext(ctx).Model.Query().
		Where(model.StatusIn(model.StatusEnabled, model.StatusDisabled)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query models: %w", err)
	}

	allAssociations := make([]*objects.ModelAssociation, 0)
	systemSettings := svc.modelSettingsOrDefault(ctx)

	for _, m := range models {
		allAssociations = append(allAssociations, EffectiveModelAssociations(systemSettings, m)...)
	}

	return findUnassociatedChannels(channels, allAssociations), nil
}

func (svc *ModelService) countAssociatedChannels(ctx context.Context, associations []*objects.ModelAssociation) (int, error) {
	if len(associations) == 0 {
		return 0, nil
	}

	// Query all enabled/disabled channels
	channels, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.StatusIn(channel.StatusEnabled, channel.StatusDisabled)).
		All(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to query channels: %w", err)
	}

	if len(channels) == 0 {
		return 0, nil
	}

	connections := MatchConnections(associations, lo.Map(channels, func(ch *ent.Channel, _ int) *Channel {
		return &Channel{Channel: ch}
	}))

	connections = lo.UniqBy(connections, func(conn *ModelChannelConnection) int {
		return conn.Channel.ID
	})

	return len(connections), nil
}

func (svc *ModelService) modelSettingsOrDefault(ctx context.Context) *SystemModelSettings {
	if svc.systemService == nil {
		return lo.ToPtr(defaultModelSettings)
	}

	return svc.systemService.ModelSettingsOrDefault(ctx)
}

func findUnassociatedChannels(channels []*ent.Channel, associations []*objects.ModelAssociation) []*UnassociatedChannel {
	if len(channels) == 0 {
		return []*UnassociatedChannel{}
	}

	// Wrap channels
	channelWrappers := make([]*Channel, 0, len(channels))
	for _, ch := range channels {
		channelWrappers = append(channelWrappers, &Channel{Channel: ch})
	}

	// Use MatchAssociations to get all associated models
	connections := MatchConnections(associations, channelWrappers)

	// Build a map of associated (channelID, modelID) combinations
	associatedMap := make(map[ChannelModelKey]bool)

	for _, conn := range connections {
		for _, entry := range conn.Models {
			key := ChannelModelKey{
				ChannelID: conn.Channel.ID,
				ModelID:   entry.RequestModel,
			}
			associatedMap[key] = true
		}
	}

	// Check each channel for unassociated models
	result := make([]*UnassociatedChannel, 0)

	for _, ch := range channels {
		channelWrapper := &Channel{Channel: ch}
		entries := channelWrapper.GetModelEntries()

		unassociatedModels := make([]string, 0)

		for modelID := range entries {
			key := ChannelModelKey{
				ChannelID: ch.ID,
				ModelID:   modelID,
			}
			if !associatedMap[key] {
				unassociatedModels = append(unassociatedModels, modelID)
			}
		}

		if len(unassociatedModels) > 0 {
			result = append(result, &UnassociatedChannel{
				Channel: ch,
				Models:  unassociatedModels,
			})
		}
	}

	return result
}

type ModelIdentify struct {
	ID      string              `json:"id"`
	Pricing *objects.ModelPrice `json:"pricing,omitempty"`
}

type UnassociatedChannel struct {
	Channel *ent.Channel `json:"channel"`
	Models  []string     `json:"models"`
}

type ModelFacade struct {
	ID string `json:"id"`
	// Display name, for user-friendly display from anthropic API.
	DisplayName string `json:"display_name"`
	// Created time in seconds.
	Created int64 `json:"created"`
	// Created time in time.Time.
	CreatedAt time.Time `json:"created_at"`
	// Owned by
	OwnedBy string `json:"owned_by"`
}
