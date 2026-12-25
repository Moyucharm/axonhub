// 职责: 按固定 5 分钟粒度被动聚合公开模型可用性（统一支持模型卡与自动发现高频模型），并按展示窗口实时合并返回脱敏状态。
// 关联文件:
//   internal/ent/schema/model_probe.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/biz/system.go
//   internal/server/biz/catalog.go
//   internal/server/biz/model_association_matcher.go
//   internal/server/biz/model_settings_inheritance.go
//   internal/server/api/public_status.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   完全独立于渠道探测设置（ChannelSetting.Probe），固定按 5 分钟 UTC 边界落库，查询时按 1h/6h/12h/24h/3d 实时聚合展示。
//   单表统一使用 probe_key（card:<model_db_id> 与 auto:<normalized_model_id>），避免双轨采集与迁移复杂度。
//   仅统计 source='api' 且 status IN ('completed','failed') 的最终请求，忽略 test、playground 与 canceled。
//   显式关闭公开展示的启用模型卡不会被自动模式重新拉回状态页；aliasRedirects 在查询时实时加总历史分片且可无损撤销。
//   每次定时调度同时重算上一窗口并以 (probe_key, timestamp) upsert 更新，补齐跨窗口才进入终态的慢请求与重试请求。
//   展开路由时包含非 archived 的 disabled/冷却渠道，避免刚自动禁用的渠道在窗口内的失败记录丢失。
package biz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"entgo.io/ent/dialect"
	"github.com/samber/lo"
	"go.uber.org/fx"
	"golang.org/x/sync/singleflight"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

const (
	defaultPublicStatusCacheTTL   = 15 * time.Second
	executionQueryBatchSize       = 500
	publicStatusLoadTimeout       = 10 * time.Second
	modelProbeCollectionFrequency = ProbeFrequency5Min
	modelProbeCollectionInterval  = 5 * time.Minute
)

// sqlQueryDriver is the minimal capability interface satisfied by both *entsql.Driver
// and read/write-splitting *db.routerDriver.
type sqlQueryDriver interface {
	Dialect() string
	DB() *sql.DB
}

// ModelProbePoint represents a single aggregated availability point for a model.
type ModelProbePoint struct {
	Timestamp             int64    `json:"timestamp"`
	TotalRequestCount     int      `json:"totalRequestCount"`
	SuccessRequestCount   int      `json:"successRequestCount"`
	AvgTokensPerSecond    *float64 `json:"avgTokensPerSecond,omitempty"`
	AvgTimeToFirstTokenMs *float64 `json:"avgTimeToFirstTokenMs,omitempty"`
}

// PublicModelAvailabilitySource identifies whether a status row comes from a configured model card or auto discovery.
type PublicModelAvailabilitySource string

const (
	PublicModelSourceCard PublicModelAvailabilitySource = "card"
	PublicModelSourceAuto PublicModelAvailabilitySource = "auto"
)

// PublicModelAvailability represents the sanitized availability time-series of one public status model row.
type PublicModelAvailability struct {
	ModelID   string                        `json:"modelId"`
	Name      string                        `json:"name"`
	Developer string                        `json:"developer"`
	Icon      string                        `json:"icon"`
	Type      string                        `json:"type"`
	Source    PublicModelAvailabilitySource `json:"source"`
	Points    []*ModelProbePoint            `json:"points"`
}

// PublicModelStatusResponse is the payload returned by the unauthenticated status endpoint.
type PublicModelStatusResponse struct {
	BrandName       string                     `json:"brandName"`
	Range           PublicStatusRange          `json:"range"`
	DefaultRange    PublicStatusRange          `json:"defaultRange"`
	IntervalMinutes int                        `json:"intervalMinutes"`
	RangeMinutes    int                        `json:"rangeMinutes"`
	UpdatedAt       time.Time                  `json:"updatedAt"`
	Models          []*PublicModelAvailability `json:"models"`
}

type cachedPublicStatusEntry struct {
	resp *PublicModelStatusResponse
	at   time.Time
}

// ModelProbeServiceParams contains dependencies for ModelProbeService.
type ModelProbeServiceParams struct {
	fx.In

	Ent            *ent.Client
	SystemService  *SystemService
	CatalogService *CatalogService `optional:"true"`
}

// ModelProbeService aggregates model-level availability metrics and serves sanitized public status.
type ModelProbeService struct {
	*AbstractService

	SystemService     *SystemService
	CatalogService    *CatalogService
	metaCache         autoModelMetaCache
	mu                sync.Mutex
	running           bool
	lastExecutionTime time.Time

	cacheMu     sync.RWMutex
	cacheGen    uint64
	cachedByKey map[PublicStatusRange]cachedPublicStatusEntry
	cacheTTL    time.Duration
	loadGroup   singleflight.Group
}

// NewModelProbeService creates a new ModelProbeService and registers after-commit invalidation hooks.
func NewModelProbeService(params ModelProbeServiceParams) *ModelProbeService {
	svc := &ModelProbeService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		SystemService:  params.SystemService,
		CatalogService: params.CatalogService,
		cachedByKey:    make(map[PublicStatusRange]cachedPublicStatusEntry),
		cacheTTL:       defaultPublicStatusCacheTTL,
	}

	svc.registerCacheInvalidationHooks(params.Ent)

	return svc
}

func (svc *ModelProbeService) registerCacheInvalidationHooks(client *ent.Client) {
	if client == nil {
		return
	}

	client.Model.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			value, err := next.Mutate(ctx, mutation)
			if err != nil {
				return value, err
			}
			if m, ok := mutation.(*ent.ModelMutation); ok {
				if tx, txErr := m.Tx(); txErr == nil {
					ctx = ent.NewTxContext(ctx, tx)
				}
			}
			runAfterCommit(ctx, func(context.Context) {
				svc.InvalidatePublicCache()
			})
			return value, nil
		})
	})

	client.System.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			value, err := next.Mutate(ctx, mutation)
			if err != nil {
				return value, err
			}
			if m, ok := mutation.(*ent.SystemMutation); ok {
				if key, exists := m.Key(); exists &&
					key != SystemKeyBrandName &&
					key != SystemKeyModelSettings &&
					key != SystemKeyPublicStatusModelOrder &&
					key != SystemKeyPublicStatusDefaultRange &&
					key != SystemKeyPublicStatusAutoConfig {
					return value, nil
				}
				if tx, txErr := m.Tx(); txErr == nil {
					ctx = ent.NewTxContext(ctx, tx)
				}
			}
			runAfterCommit(ctx, func(context.Context) {
				svc.InvalidatePublicCache()
			})
			return value, nil
		})
	})
}

func (svc *ModelProbeService) RegisterScheduledTasks(ctx context.Context, s *scheduler.Scheduler) error {
	return s.Register(ctx, scheduler.TaskSpec{
		Name:        "model-probe",
		Description: "Collect public model availability metrics every minute",
		CronExpr:    "* * * * *",
		Timezone:    "UTC",
	}, svc.runProbePeriodically)
}

// InvalidatePublicCache bumps the cache generation and clears all cached public status responses.
func (svc *ModelProbeService) InvalidatePublicCache() {
	svc.cacheMu.Lock()
	svc.cacheGen++
	clear(svc.cachedByKey)
	svc.cacheMu.Unlock()
}

func (svc *ModelProbeService) currentCacheGen() uint64 {
	svc.cacheMu.RLock()
	gen := svc.cacheGen
	svc.cacheMu.RUnlock()
	return gen
}

type modelProbeAccumulator struct {
	total                  int
	success                int
	totalTokens            int64
	effectiveLatencyMs     int64
	totalFirstTokenLatency int64
	streamingRequestCount  int
}

func (a *modelProbeAccumulator) add(req *modelProbeRequestRow) {
	a.total++
	if req.status != "completed" {
		return
	}

	a.success++
	a.totalTokens += req.completionTokens

	if req.stream && req.firstTokenLatencyMs != nil {
		a.totalFirstTokenLatency += *req.firstTokenLatencyMs
		a.streamingRequestCount++
		if req.latencyMs != nil {
			if *req.latencyMs > *req.firstTokenLatencyMs {
				a.effectiveLatencyMs += *req.latencyMs - *req.firstTokenLatencyMs
			}
		}
		return
	}

	if req.latencyMs != nil && *req.latencyMs > 0 {
		a.effectiveLatencyMs += *req.latencyMs
	}
}

func (a *modelProbeAccumulator) toStats() *channelProbeStats {
	stats := &channelProbeStats{
		total:   a.total,
		success: a.success,
	}
	if a.totalTokens > 0 && a.effectiveLatencyMs > 0 {
		tps := float64(a.totalTokens) / (float64(a.effectiveLatencyMs) / 1000.0)
		stats.avgTokensPerSecond = &tps
	}
	if a.totalFirstTokenLatency > 0 && a.streamingRequestCount > 0 {
		avgTTFT := float64(a.totalFirstTokenLatency) / float64(a.streamingRequestCount)
		stats.avgTimeToFirstTokenMs = &avgTTFT
	}
	return stats
}

type modelProbeRequestRow struct {
	id                  int
	modelID             string
	channelID           int
	status              string
	stream              bool
	latencyMs           *int64
	firstTokenLatencyMs *int64
	completionTokens    int64
}

type modelProbeExecutionRow struct {
	requestID int
	channelID int
	modelID   string
	status    string
}

type publicModelRouteIndex struct {
	enabledModelsByModelID map[string]*ent.Model
	publicModelIDSet       map[int]struct{}
	enabledCardNormIDs     map[string]struct{}
	routeToEnabledModels   map[ChannelModelKey][]int
	fallbackAliasToModels  map[string][]int
	knownChannelAutoIDs    map[string]struct{}
}

func buildPublicModelRouteIndex(
	enabledModels []*ent.Model,
	publicModels []*ent.Model,
	channels []*Channel,
	systemModelSettings *SystemModelSettings,
) *publicModelRouteIndex {
	idx := &publicModelRouteIndex{
		enabledModelsByModelID: make(map[string]*ent.Model, len(enabledModels)),
		publicModelIDSet:       make(map[int]struct{}, len(publicModels)),
		enabledCardNormIDs:     make(map[string]struct{}, len(enabledModels)),
		routeToEnabledModels:   make(map[ChannelModelKey][]int),
		fallbackAliasToModels:  make(map[string][]int),
		knownChannelAutoIDs:    buildKnownChannelAutoModelIDs(channels),
	}

	for _, m := range publicModels {
		if m != nil {
			idx.publicModelIDSet[m.ID] = struct{}{}
		}
	}

	for _, m := range enabledModels {
		if m == nil {
			continue
		}
		for _, entryID := range objects.ModelEntryIDs(m.ModelID, m.Settings) {
			// Primary modelID always takes precedence over any alias.
			if entryID == m.ModelID || idx.enabledModelsByModelID[entryID] == nil {
				idx.enabledModelsByModelID[entryID] = m
			}
			if norm := NormalizeAutoModelID(entryID); norm != "" {
				idx.enabledCardNormIDs[norm] = struct{}{}
			}
		}

		associations := EffectiveModelAssociations(systemModelSettings, m)
		connections := MatchConnections(associations, channels)

		routeSeen := make(map[ChannelModelKey]struct{})
		aliasSeen := make(map[string]struct{})

		addRoute := func(channelID int, modelName string) {
			if channelID <= 0 || modelName == "" {
				return
			}
			key := ChannelModelKey{ChannelID: channelID, ModelID: modelName}
			if _, exists := routeSeen[key]; exists {
				return
			}
			routeSeen[key] = struct{}{}
			idx.routeToEnabledModels[key] = append(idx.routeToEnabledModels[key], m.ID)
		}

		addFallbackAlias := func(alias string) {
			if alias == "" {
				return
			}
			if _, exists := aliasSeen[alias]; exists {
				return
			}
			aliasSeen[alias] = struct{}{}
			idx.fallbackAliasToModels[alias] = append(idx.fallbackAliasToModels[alias], m.ID)
		}

		for _, conn := range connections {
			if conn == nil || conn.Channel == nil {
				continue
			}
			for _, entry := range conn.Models {
				addRoute(conn.Channel.ID, entry.ActualModel)
				addRoute(conn.Channel.ID, entry.RequestModel)
				addFallbackAlias(entry.ActualModel)
				addFallbackAlias(entry.RequestModel)
			}
		}

		if m.ModelCard != nil {
			for _, alias := range m.ModelCard.CatalogAliases {
				addFallbackAlias(strings.TrimSpace(alias))
			}
		}
	}

	return idx
}

func (idx *publicModelRouteIndex) attributeRequest(req *modelProbeRequestRow, execs []modelProbeExecutionRow, autoEnabled bool) []string {
	if req == nil {
		return nil
	}

	// Tier 1: explicit hit on an enabled model card owns this request exclusively.
	if directModel, ok := idx.enabledModelsByModelID[req.modelID]; ok {
		if _, isPublic := idx.publicModelIDSet[directModel.ID]; isPublic {
			return []string{modelCardProbeKey(directModel.ID)}
		}
		return nil
	}

	// Tier 2: direct alias fallback requests matching any enabled model card's routes or aliases.
	matchedCards := make(map[int]struct{})
	addModels := func(ids []int) {
		for _, id := range ids {
			matchedCards[id] = struct{}{}
		}
	}

	if len(execs) > 0 {
		if req.status == "completed" {
			// For completed alias requests, attribute to the channel execution that actually succeeded.
			matchedCompletedExec := false
			for _, exec := range execs {
				if exec.channelID <= 0 {
					continue
				}
				if exec.status == "completed" || (req.channelID > 0 && exec.channelID == req.channelID) {
					matchedCompletedExec = true
					addModels(idx.routeToEnabledModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: exec.modelID}])
					addModels(idx.routeToEnabledModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: req.modelID}])
				}
			}
			if !matchedCompletedExec && req.channelID > 0 {
				addModels(idx.routeToEnabledModels[ChannelModelKey{ChannelID: req.channelID, ModelID: req.modelID}])
			}
		} else {
			// For failed alias requests, any attempted channel route that belongs to a model card counts once.
			for _, exec := range execs {
				if exec.channelID <= 0 {
					continue
				}
				addModels(idx.routeToEnabledModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: exec.modelID}])
				addModels(idx.routeToEnabledModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: req.modelID}])
			}
		}
	} else if req.channelID > 0 {
		addModels(idx.routeToEnabledModels[ChannelModelKey{ChannelID: req.channelID, ModelID: req.modelID}])
	} else {
		// Failed before any execution attempt (e.g. all candidate channels were cooling down).
		addModels(idx.fallbackAliasToModels[req.modelID])
	}

	if len(matchedCards) > 0 {
		keys := make([]string, 0, len(matchedCards))
		for id := range matchedCards {
			if _, isPublic := idx.publicModelIDSet[id]; isPublic {
				keys = append(keys, modelCardProbeKey(id))
			}
		}
		if len(keys) == 0 {
			// Explicitly owned by non-public model card(s); never resurrect via auto discovery.
			return nil
		}
		slices.Sort(keys)
		return keys
	}

	// Tier 3: auto-discovery for unmatched requests when enabled.
	if !autoEnabled {
		return nil
	}

	normID := resolveAutoModelID(req, idx.knownChannelAutoIDs)
	if normID == "" {
		return nil
	}
	if _, ownedByCard := idx.enabledCardNormIDs[normID]; ownedByCard {
		return nil
	}
	if key, ok := autoModelProbeKey(normID); ok {
		return []string{key}
	}
	return nil
}

func (svc *ModelProbeService) runProbe(ctx context.Context) {
	// Collect passively on a fixed 5-minute UTC cadence, completely decoupled from ChannelSetting.Probe.
	interval := modelProbeCollectionInterval
	now := xtime.UTCNow()
	alignedTime := now.Truncate(interval)
	timestamp := alignedTime.Unix()

	svc.mu.Lock()
	if svc.running {
		svc.mu.Unlock()
		log.Debug(ctx, "Skipping model probe, previous run still in progress",
			log.Int64("timestamp", timestamp),
		)
		return
	}
	if !svc.lastExecutionTime.IsZero() && !shouldRunProbe(modelProbeCollectionFrequency, now, svc.lastExecutionTime) {
		svc.mu.Unlock()
		log.Debug(ctx, "Skipping model probe, already executed for this interval",
			log.Int64("timestamp", timestamp),
		)
		return
	}
	svc.running = true
	svc.mu.Unlock()

	defer func() {
		svc.mu.Lock()
		svc.running = false
		svc.mu.Unlock()
	}()

	// Recompute the previous window first so slow streaming or retried requests that
	// crossed the boundary into terminal state after the previous tick are backfilled.
	// A failure here must not block collecting the current window.
	prevEnd := alignedTime.Add(-interval)
	prevStart := prevEnd.Add(-interval)
	prevErr := svc.collectWindow(ctx, prevStart, prevEnd)
	if prevErr != nil {
		log.Error(ctx, "Failed to recompute previous model probe window",
			log.Int64("timestamp", prevEnd.Unix()),
			log.Cause(prevErr),
		)
	}

	currStart := alignedTime.Add(-interval)
	if err := svc.collectWindow(ctx, currStart, alignedTime); err != nil {
		log.Error(ctx, "Failed to collect current model probe window",
			log.Int64("timestamp", timestamp),
			log.Cause(err),
		)
		return
	}

	if prevErr == nil {
		svc.mu.Lock()
		svc.lastExecutionTime = alignedTime
		svc.mu.Unlock()
	}
}

// collectWindow computes and upserts model availability probes for [startTime, endTime) aligned at endTime.
func (svc *ModelProbeService) collectWindow(ctx context.Context, startTime, endTime time.Time) error {
	ctx = ent.NewContext(ctx, svc.db)
	timestamp := endTime.UTC().Unix()

	enabledModels, err := svc.db.Model.Query().
		Where(model.StatusEQ(model.StatusEnabled)).
		All(ctx)
	if err != nil {
		return fmt.Errorf("query enabled models: %w", err)
	}

	autoConfig := svc.SystemService.PublicStatusAutoConfigOrDefault(ctx)

	publicModels := lo.Filter(enabledModels, func(m *ent.Model, _ int) bool {
		return m != nil && m.Settings.IsPublicAvailabilityEnabled()
	})
	if len(publicModels) == 0 && !autoConfig.Enabled {
		log.Debug(ctx, "No public models or auto discovery enabled for availability probing")
		return nil
	}

	// Include non-archived disabled/cooling channels so recently auto-disabled channels still
	// contribute their failures within the just-finished window.
	entChannels, err := svc.db.Channel.Query().
		Where(channel.StatusNEQ(channel.StatusArchived)).
		All(ctx)
	if err != nil {
		return fmt.Errorf("query channels for model probe: %w", err)
	}

	wrappedChannels := make([]*Channel, 0, len(entChannels))
	for _, ch := range entChannels {
		wrappedChannels = append(wrappedChannels, &Channel{Channel: ch})
	}

	systemModelSettings := svc.SystemService.ModelSettingsOrDefault(ctx)
	routeIndex := buildPublicModelRouteIndex(enabledModels, publicModels, wrappedChannels, systemModelSettings)

	requestRows, err := svc.queryWindowRequests(ctx, startTime.UTC(), endTime.UTC())
	if err != nil {
		return err
	}
	if len(requestRows) == 0 {
		log.Debug(ctx, "No completed/failed API requests in model probe window",
			log.Int64("timestamp", timestamp),
		)
		return nil
	}

	var execsByRequestID map[int][]modelProbeExecutionRow
	if len(routeIndex.routeToEnabledModels) > 0 {
		unmatchedIDs := make([]int, 0)
		for i := range requestRows {
			if _, isDirectModel := routeIndex.enabledModelsByModelID[requestRows[i].modelID]; !isDirectModel {
				unmatchedIDs = append(unmatchedIDs, requestRows[i].id)
			}
		}

		execsByRequestID, err = svc.queryRequestExecutions(ctx, unmatchedIDs)
		if err != nil {
			return err
		}
	}

	accumulators := make(map[string]*modelProbeAccumulator, len(publicModels))
	for i := range requestRows {
		req := &requestRows[i]
		targetKeys := routeIndex.attributeRequest(req, execsByRequestID[req.id], autoConfig.Enabled)
		for _, probeKey := range targetKeys {
			acc := accumulators[probeKey]
			if acc == nil {
				acc = &modelProbeAccumulator{}
				accumulators[probeKey] = acc
			}
			acc.add(req)
		}
	}

	if len(accumulators) == 0 {
		log.Debug(ctx, "No requests attributed to public models in window",
			log.Int64("timestamp", timestamp),
		)
		return nil
	}

	selectedKeys := selectProbeKeysForUpsert(accumulators, autoConfig.AliasRedirects)
	probes := make([]*ent.ModelProbeCreate, 0, len(selectedKeys))
	for _, probeKey := range selectedKeys {
		acc := accumulators[probeKey]
		if acc == nil || acc.total == 0 {
			continue
		}
		stats := acc.toStats()
		probes = append(probes, svc.db.ModelProbe.Create().
			SetProbeKey(probeKey).
			SetTotalRequestCount(stats.total).
			SetSuccessRequestCount(stats.success).
			SetNillableAvgTokensPerSecond(stats.avgTokensPerSecond).
			SetNillableAvgTimeToFirstTokenMs(stats.avgTimeToFirstTokenMs).
			SetTimestamp(timestamp),
		)
	}

	if len(probes) == 0 {
		return nil
	}

	err = svc.db.ModelProbe.CreateBulk(probes...).
		OnConflictColumns(modelprobe.FieldProbeKey, modelprobe.FieldTimestamp).
		UpdateNewValues().
		Exec(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("upsert model probes: %w", err)
	}

	svc.InvalidatePublicCache()

	log.Debug(ctx, "Model probe completed",
		log.Int("models_probed", len(probes)),
		log.Int64("timestamp", timestamp),
	)
	return nil
}

// selectProbeKeysForUpsert keeps every model card probe key and caps auto-discovered keys per window
// (preserving any explicitly redirected source keys) to protect table cardinality.
func selectProbeKeysForUpsert(accumulators map[string]*modelProbeAccumulator, redirects []PublicStatusAliasRedirect) []string {
	redirectSources := make(map[string]struct{}, len(redirects))
	for _, r := range redirects {
		if key, ok := autoModelProbeKey(NormalizeAutoModelID(r.From)); ok {
			redirectSources[key] = struct{}{}
		}
	}

	cardKeys := make([]string, 0)
	priorityAutoKeys := make([]string, 0)
	regularAutoKeys := make([]string, 0)

	for key, acc := range accumulators {
		if acc == nil || acc.total == 0 {
			continue
		}
		if _, isCard := parseModelCardProbeKey(key); isCard {
			cardKeys = append(cardKeys, key)
			continue
		}
		if _, isPriority := redirectSources[key]; isPriority {
			priorityAutoKeys = append(priorityAutoKeys, key)
			continue
		}
		regularAutoKeys = append(regularAutoKeys, key)
	}

	slices.Sort(cardKeys)
	slices.Sort(priorityAutoKeys)
	slices.SortFunc(regularAutoKeys, func(a, b string) int {
		if diff := accumulators[b].total - accumulators[a].total; diff != 0 {
			return diff
		}
		return strings.Compare(a, b)
	})

	remainingAutoSlots := max(maxAutoProbeKeysPerWindow-len(priorityAutoKeys), 0)
	if len(regularAutoKeys) > remainingAutoSlots {
		regularAutoKeys = regularAutoKeys[:remainingAutoSlots]
	}

	result := make([]string, 0, len(cardKeys)+len(priorityAutoKeys)+len(regularAutoKeys))
	result = append(result, cardKeys...)
	result = append(result, priorityAutoKeys...)
	result = append(result, regularAutoKeys...)
	return result
}

func (svc *ModelProbeService) queryWindowRequests(ctx context.Context, startUTC, endUTC time.Time) ([]modelProbeRequestRow, error) {
	sqlDB, ok := svc.db.Driver().(sqlQueryDriver)
	if !ok {
		return nil, fmt.Errorf("failed to get underlying SQL driver")
	}

	useDollar := sqlDB.Dialect() == dialect.Postgres
	p1, p2 := "?", "?"
	args := []any{startUTC, startUTC, endUTC}
	if useDollar {
		p1, p2 = "$1", "$2"
		args = []any{startUTC, endUTC}
	}

	query := fmt.Sprintf(`
SELECT
    r.id,
    r.model_id,
    COALESCE(r.channel_id, 0) AS channel_id,
    r.status,
    r.stream,
    r.metrics_latency_ms,
    r.metrics_first_token_latency_ms,
    COALESCE(ul.total_completion_tokens, 0) AS completion_tokens
FROM requests r
LEFT JOIN (
    SELECT
        request_id,
        SUM(COALESCE(completion_tokens, 0)) AS total_completion_tokens
    FROM usage_logs
    WHERE created_at >= %s
    GROUP BY request_id
) ul ON r.status = 'completed' AND r.id = ul.request_id
WHERE r.created_at >= %s
    AND r.created_at < %s
    AND r.source = 'api'
    AND r.status IN ('completed', 'failed')`, p1, p1, p2)

	rows, err := sqlDB.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query model probe requests: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := make([]modelProbeRequestRow, 0)
	for rows.Next() {
		var (
			row       modelProbeRequestRow
			latencyMs sql.NullInt64
			ttftMs    sql.NullInt64
		)
		if err := rows.Scan(
			&row.id,
			&row.modelID,
			&row.channelID,
			&row.status,
			&row.stream,
			&latencyMs,
			&ttftMs,
			&row.completionTokens,
		); err != nil {
			return nil, fmt.Errorf("scan model probe request: %w", err)
		}
		if latencyMs.Valid {
			v := latencyMs.Int64
			row.latencyMs = &v
		}
		if ttftMs.Valid {
			v := ttftMs.Int64
			row.firstTokenLatencyMs = &v
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate model probe requests: %w", err)
	}

	return result, nil
}

func (svc *ModelProbeService) queryRequestExecutions(ctx context.Context, requestIDs []int) (map[int][]modelProbeExecutionRow, error) {
	result := make(map[int][]modelProbeExecutionRow)
	if len(requestIDs) == 0 {
		return result, nil
	}

	sqlDB, ok := svc.db.Driver().(sqlQueryDriver)
	if !ok {
		return nil, fmt.Errorf("failed to get underlying SQL driver")
	}
	useDollar := sqlDB.Dialect() == dialect.Postgres

	for start := 0; start < len(requestIDs); start += executionQueryBatchSize {
		end := min(start+executionQueryBatchSize, len(requestIDs))
		batch := requestIDs[start:end]

		placeholders := make([]string, len(batch))
		args := make([]any, len(batch))
		for i, id := range batch {
			if useDollar {
				placeholders[i] = fmt.Sprintf("$%d", i+1)
			} else {
				placeholders[i] = "?"
			}
			args[i] = id
		}

		query := fmt.Sprintf(`
SELECT
    request_id,
    COALESCE(channel_id, 0) AS channel_id,
    model_id,
    status
FROM request_executions
WHERE request_id IN (%s)`, strings.Join(placeholders, ","))

		rows, err := sqlDB.DB().QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("query request executions for model probe: %w", err)
		}

		for rows.Next() {
			var execRow modelProbeExecutionRow
			if err := rows.Scan(&execRow.requestID, &execRow.channelID, &execRow.modelID, &execRow.status); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan request execution for model probe: %w", err)
			}
			result[execRow.requestID] = append(result[execRow.requestID], execRow)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate request executions for model probe: %w", err)
		}
		_ = rows.Close()
	}

	return result, nil
}

// GetPublicModelStatus returns the sanitized availability time-series for all enabled public models.
// When requestedRange is empty or unrecognized, the admin-configured default display range is used.
func (svc *ModelProbeService) GetPublicModelStatus(ctx context.Context, requestedRange PublicStatusRange) (*PublicModelStatusResponse, error) {
	var cacheKey PublicStatusRange
	if parsed, ok := ParsePublicStatusRange(string(requestedRange)); ok {
		cacheKey = parsed
	}

	now := xtime.UTCNow()

	if cached := svc.getCachedStatus(cacheKey, now); cached != nil {
		return cached, nil
	}

	sfKey := "public-model-status:" + string(cacheKey)
	val, err, _ := svc.loadGroup.Do(sfKey, func() (any, error) {
		loadNow := xtime.UTCNow()
		if cached := svc.getCachedStatus(cacheKey, loadNow); cached != nil {
			return cached, nil
		}

		startGen := svc.currentCacheGen()

		loadCtx, cancel := xcontext.DetachWithTimeout(ctx, publicStatusLoadTimeout)
		defer cancel()

		resp, err := authz.RunAsHost(loadCtx, svc.db, "public_model_status", func(hostCtx context.Context) (*PublicModelStatusResponse, error) {
			return svc.loadPublicModelStatus(hostCtx, loadNow, cacheKey)
		})
		if err != nil {
			return nil, err
		}

		// Only populate the cache when no invalidation occurred while loading.
		svc.cacheMu.Lock()
		if svc.cacheGen == startGen {
			svc.cachedByKey[cacheKey] = cachedPublicStatusEntry{
				resp: resp,
				at:   loadNow,
			}
		}
		svc.cacheMu.Unlock()

		return resp, nil
	})
	if err != nil {
		return nil, err
	}

	return val.(*PublicModelStatusResponse), nil
}

func (svc *ModelProbeService) getCachedStatus(cacheKey PublicStatusRange, now time.Time) *PublicModelStatusResponse {
	svc.cacheMu.RLock()
	defer svc.cacheMu.RUnlock()
	if entry, ok := svc.cachedByKey[cacheKey]; ok && entry.resp != nil && svc.cacheTTL > 0 && now.Sub(entry.at) < svc.cacheTTL {
		return entry.resp
	}
	return nil
}

func buildPublicStatusBuckets(now time.Time, activeRange PublicStatusRange) (timestamps []int64, startExclusive, endInclusive, intervalSec int64) {
	endAligned := now.UTC().Truncate(modelProbeCollectionInterval)
	intervalSec = int64(activeRange.DisplayIntervalMinutes()) * 60
	rangeSec := int64(activeRange.RangeMinutes()) * 60
	bucketCount := int(rangeSec / intervalSec)

	endInclusive = endAligned.Unix()
	startExclusive = endInclusive - rangeSec

	timestamps = make([]int64, bucketCount)
	for i := range bucketCount {
		timestamps[i] = endInclusive - int64(bucketCount-1-i)*intervalSec
	}
	return timestamps, startExclusive, endInclusive, intervalSec
}

type bucketRollup struct {
	total      int
	success    int
	ttftSum    float64
	ttftWeight float64
	tpsSum     float64
	tpsWeight  float64
}

// aggregateProbesIntoBuckets merges stored 5-minute probes into display buckets.
// Note: TTFT/TPS averages are weighted by each 5-minute bucket's SuccessRequestCount, which is
// an approximation when a coarser bucket mixes streaming and non-streaming sub-buckets (without
// adding separate streaming-count columns to model_probes).
func aggregateProbesIntoBuckets(probes []*ent.ModelProbe, timestamps []int64, endInclusive, intervalSec int64) []*ModelProbePoint {
	rollups := make([]bucketRollup, len(timestamps))
	for _, p := range probes {
		if p == nil {
			continue
		}
		offset := endInclusive - p.Timestamp
		if offset < 0 {
			continue
		}
		idx := len(timestamps) - 1 - int(offset/intervalSec)
		if idx < 0 || idx >= len(timestamps) {
			continue
		}

		r := &rollups[idx]
		r.total += p.TotalRequestCount
		r.success += p.SuccessRequestCount

		weight := float64(max(p.SuccessRequestCount, 1))
		if p.AvgTimeToFirstTokenMs != nil && *p.AvgTimeToFirstTokenMs > 0 {
			r.ttftSum += *p.AvgTimeToFirstTokenMs * weight
			r.ttftWeight += weight
		}
		if p.AvgTokensPerSecond != nil && *p.AvgTokensPerSecond > 0 {
			r.tpsSum += *p.AvgTokensPerSecond * weight
			r.tpsWeight += weight
		}
	}

	points := make([]*ModelProbePoint, len(timestamps))
	for i, ts := range timestamps {
		r := rollups[i]
		pt := &ModelProbePoint{
			Timestamp:           ts,
			TotalRequestCount:   r.total,
			SuccessRequestCount: r.success,
		}
		if r.ttftWeight > 0 {
			v := r.ttftSum / r.ttftWeight
			pt.AvgTimeToFirstTokenMs = &v
		}
		if r.tpsWeight > 0 {
			v := r.tpsSum / r.tpsWeight
			pt.AvgTokensPerSecond = &v
		}
		points[i] = pt
	}
	return points
}

func (svc *ModelProbeService) loadPublicModelStatus(ctx context.Context, now time.Time, requestedRange PublicStatusRange) (*PublicModelStatusResponse, error) {
	db := ent.FromContext(ctx)
	if db == nil {
		db = svc.db
	}

	brandName, err := svc.SystemService.BrandName(ctx)
	if err != nil || strings.TrimSpace(brandName) == "" {
		brandName = "AxonHub"
	}

	defaultRange := svc.SystemService.PublicStatusDefaultRangeOrDefault(ctx)
	activeRange := defaultRange
	if parsed, ok := ParsePublicStatusRange(string(requestedRange)); ok {
		activeRange = parsed
	}

	intervalMinutes := activeRange.DisplayIntervalMinutes()
	rangeMinutes := activeRange.RangeMinutes()
	timestamps, startExclusive, endInclusive, intervalSec := buildPublicStatusBuckets(now, activeRange)

	enabledModels, err := db.Model.Query().
		Where(model.StatusEQ(model.StatusEnabled)).
		Order(
			ent.Asc(model.FieldDeveloper),
			ent.Asc(model.FieldName),
			ent.Asc(model.FieldModelID),
			ent.Asc(model.FieldID),
		).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("query enabled models: %w", err)
	}

	autoConfig := svc.SystemService.PublicStatusAutoConfigOrDefault(ctx)
	customOrder := svc.SystemService.PublicStatusModelOrderOrDefault(ctx)

	publicModels := make([]*ent.Model, 0, len(enabledModels))
	publicCardByExactID := make(map[string]*ent.Model)
	publicCardByNormID := make(map[string]*ent.Model)
	hiddenCardByExactID := make(map[string]struct{})
	hiddenCardByNormID := make(map[string]struct{})

	for _, m := range enabledModels {
		if m == nil {
			continue
		}
		entryIDs := objects.ModelEntryIDs(m.ModelID, m.Settings)
		if m.Settings.IsPublicAvailabilityEnabled() {
			publicModels = append(publicModels, m)
			for _, entryID := range entryIDs {
				if entryID == m.ModelID || publicCardByExactID[entryID] == nil {
					publicCardByExactID[entryID] = m
				}
				if normID := NormalizeAutoModelID(entryID); normID != "" {
					if _, exists := publicCardByNormID[normID]; !exists || entryID == m.ModelID {
						publicCardByNormID[normID] = m
					}
				}
			}
		} else {
			for _, entryID := range entryIDs {
				hiddenCardByExactID[entryID] = struct{}{}
				if normID := NormalizeAutoModelID(entryID); normID != "" {
					hiddenCardByNormID[normID] = struct{}{}
				}
			}
		}
	}

	resultModels := make([]*PublicModelAvailability, 0, len(publicModels))
	if len(publicModels) == 0 && !autoConfig.Enabled {
		return &PublicModelStatusResponse{
			BrandName:       brandName,
			Range:           activeRange,
			DefaultRange:    defaultRange,
			IntervalMinutes: intervalMinutes,
			RangeMinutes:    rangeMinutes,
			UpdatedAt:       now,
			Models:          resultModels,
		}, nil
	}

	heatStartExclusive := endInclusive - int64(24*time.Hour/time.Second)
	queryStartExclusive := startExclusive
	if autoConfig.Enabled && heatStartExclusive < queryStartExclusive {
		queryStartExclusive = heatStartExclusive
	}

	redirectMap := buildAliasRedirectMap(autoConfig.AliasRedirects)
	excludedSet := make(map[string]struct{}, len(autoConfig.ExcludedModels))
	for _, id := range autoConfig.ExcludedModels {
		if norm := NormalizeAutoModelID(id); norm != "" {
			excludedSet[norm] = struct{}{}
		}
	}

	probeQuery := db.ModelProbe.Query().
		Where(
			modelprobe.TimestampGT(queryStartExclusive),
			modelprobe.TimestampLTE(endInclusive),
		).
		Order(ent.Asc(modelprobe.FieldTimestamp))

	if !autoConfig.Enabled {
		cardKeys := make([]string, 0, len(publicModels)*2)
		keySeen := make(map[string]struct{}, len(publicModels)*2)
		addKey := func(k string) {
			if k == "" {
				return
			}
			if _, exists := keySeen[k]; exists {
				return
			}
			keySeen[k] = struct{}{}
			cardKeys = append(cardKeys, k)
		}
		for _, m := range publicModels {
			addKey(modelCardProbeKey(m.ID))
			for _, entryID := range objects.ModelEntryIDs(m.ModelID, m.Settings) {
				if autoKey, ok := autoModelProbeKey(NormalizeAutoModelID(entryID)); ok {
					addKey(autoKey)
				}
			}
		}
		for fromNorm := range redirectMap {
			finalTarget, finalNormID := resolveAliasRedirectTarget(fromNorm, redirectMap)
			if publicCardByExactID[finalTarget] != nil || publicCardByNormID[finalNormID] != nil {
				if autoKey, ok := autoModelProbeKey(fromNorm); ok {
					addKey(autoKey)
				}
			}
		}
		probeQuery = probeQuery.Where(modelprobe.ProbeKeyIn(cardKeys...))
	}

	probes, err := probeQuery.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("query model probes: %w", err)
	}

	cardDirectProbes := make(map[int][]*ent.ModelProbe, len(publicModels))
	cardDirectTimestamps := make(map[int]map[int64]struct{}, len(publicModels))
	cardBackfillProbes := make(map[int][]*ent.ModelProbe)
	cardRedirectProbes := make(map[int][]*ent.ModelProbe)
	autoHeatTotal := make(map[string]int)
	autoDisplayProbes := make(map[string][]*ent.ModelProbe)

	for _, p := range probes {
		if p == nil {
			continue
		}
		if cardID, isCard := parseModelCardProbeKey(p.ProbeKey); isCard {
			if p.Timestamp > startExclusive {
				cardDirectProbes[cardID] = append(cardDirectProbes[cardID], p)
				tsSet := cardDirectTimestamps[cardID]
				if tsSet == nil {
					tsSet = make(map[int64]struct{})
					cardDirectTimestamps[cardID] = tsSet
				}
				tsSet[p.Timestamp] = struct{}{}
			}
			continue
		}

		rawNormID, isAuto := parseAutoModelProbeKey(p.ProbeKey)
		if !isAuto {
			continue
		}

		finalTarget, finalNormID := resolveAliasRedirectTarget(rawNormID, redirectMap)
		if finalNormID == "" {
			continue
		}
		wasRedirected := finalNormID != rawNormID

		// Check if the resolved target belongs to an enabled model card.
		targetCard := publicCardByExactID[finalTarget]
		if targetCard == nil {
			targetCard = publicCardByNormID[finalNormID]
		}
		if targetCard != nil {
			if p.Timestamp > startExclusive {
				if wasRedirected {
					cardRedirectProbes[targetCard.ID] = append(cardRedirectProbes[targetCard.ID], p)
				} else {
					cardBackfillProbes[targetCard.ID] = append(cardBackfillProbes[targetCard.ID], p)
				}
			}
			continue
		}

		if !autoConfig.Enabled {
			continue
		}
		if _, hidden := hiddenCardByExactID[finalTarget]; hidden {
			continue
		}
		if _, hidden := hiddenCardByNormID[finalNormID]; hidden {
			continue
		}
		if _, excluded := excludedSet[finalNormID]; excluded {
			continue
		}

		if p.Timestamp > heatStartExclusive {
			autoHeatTotal[finalNormID] += p.TotalRequestCount
		}
		if p.Timestamp > startExclusive {
			autoDisplayProbes[finalNormID] = append(autoDisplayProbes[finalNormID], p)
		}
	}

	for _, m := range publicModels {
		merged := make([]*ent.ModelProbe, 0, len(cardDirectProbes[m.ID])+len(cardBackfillProbes[m.ID])+len(cardRedirectProbes[m.ID]))
		merged = append(merged, cardDirectProbes[m.ID]...)
		directTS := cardDirectTimestamps[m.ID]
		for _, bp := range cardBackfillProbes[m.ID] {
			if _, exists := directTS[bp.Timestamp]; !exists {
				merged = append(merged, bp)
			}
		}
		merged = append(merged, cardRedirectProbes[m.ID]...)

		points := aggregateProbesIntoBuckets(merged, timestamps, endInclusive, intervalSec)
		resultModels = append(resultModels, &PublicModelAvailability{
			ModelID:   m.ModelID,
			Name:      m.Name,
			Developer: m.Developer,
			Icon:      m.Icon,
			Type:      string(m.Type),
			Source:    PublicModelSourceCard,
			Points:    points,
		})
	}

	if autoConfig.Enabled && len(autoHeatTotal) > 0 {
		candidates := make([]string, 0, len(autoHeatTotal))
		for normID, heat := range autoHeatTotal {
			if heat >= autoConfig.MinRequests {
				candidates = append(candidates, normID)
			}
		}
		slices.SortFunc(candidates, func(a, b string) int {
			if diff := autoHeatTotal[b] - autoHeatTotal[a]; diff != 0 {
				return diff
			}
			return strings.Compare(a, b)
		})
		if len(candidates) > autoConfig.MaxModels {
			candidates = candidates[:autoConfig.MaxModels]
		}

		autoModels := make([]*PublicModelAvailability, 0, len(candidates))
		for _, normID := range candidates {
			meta := svc.metaCache.lookup(svc.CatalogService, normID)
			points := aggregateProbesIntoBuckets(autoDisplayProbes[normID], timestamps, endInclusive, intervalSec)
			autoModels = append(autoModels, &PublicModelAvailability{
				ModelID:   normID,
				Name:      meta.Name,
				Developer: meta.Developer,
				Icon:      meta.Icon,
				Type:      meta.Type,
				Source:    PublicModelSourceAuto,
				Points:    points,
			})
		}
		// Keep default display order deterministic (developer -> name -> modelId), matching cards and frontend reset-default.
		slices.SortFunc(autoModels, compareDefaultPublicAvailability)
		resultModels = append(resultModels, autoModels...)
	}

	sortPublicAvailability(resultModels, customOrder)

	return &PublicModelStatusResponse{
		BrandName:       brandName,
		Range:           activeRange,
		DefaultRange:    defaultRange,
		IntervalMinutes: intervalMinutes,
		RangeMinutes:    rangeMinutes,
		UpdatedAt:       now,
		Models:          resultModels,
	}, nil
}

func compareDefaultPublicAvailability(a, b *PublicModelAvailability) int {
	if c := strings.Compare(a.Developer, b.Developer); c != 0 {
		return c
	}
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	return strings.Compare(a.ModelID, b.ModelID)
}

func sortPublicAvailability(models []*PublicModelAvailability, customOrder []string) {
	if len(models) <= 1 || len(customOrder) == 0 {
		return
	}

	rank := make(map[string]int, len(customOrder))
	for i, modelID := range customOrder {
		if _, exists := rank[modelID]; !exists {
			rank[modelID] = i
		}
	}

	slices.SortStableFunc(models, func(a, b *PublicModelAvailability) int {
		ra, oka := rank[a.ModelID]
		rb, okb := rank[b.ModelID]
		switch {
		case oka && okb:
			return ra - rb
		case oka:
			return -1
		case okb:
			return 1
		default:
			return 0
		}
	})
}
