// 职责: 按固定 5 分钟粒度被动聚合开启公开检测的模型卡可用性，并按展示窗口实时合并返回脱敏状态。
// 关联文件:
//   internal/ent/schema/model_probe.go
//   internal/server/biz/system.go
//   internal/server/biz/model_association_matcher.go
//   internal/server/biz/model_settings_inheritance.go
//   internal/server/api/public_status.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   完全独立于渠道探测设置（ChannelSetting.Probe），固定按 5 分钟 UTC 边界落库，查询时按 1h/6h/12h/24h/3d 实时聚合展示。
//   仅统计 source='api' 且 status IN ('completed','failed') 的最终请求，忽略 test、playground 与 canceled。
//   采用两级归因：显式命中启用模型卡时独占归属该模型卡；未命中任何模型卡的别名回退请求再按模型卡展开路由归属。
//   每次定时调度同时重算上一窗口并以 (model_id, timestamp) upsert 更新，补齐跨窗口才进入终态的慢请求与重试请求。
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

// PublicModelAvailability represents the sanitized availability time-series of one public model card.
type PublicModelAvailability struct {
	ModelID   string             `json:"modelId"`
	Name      string             `json:"name"`
	Developer string             `json:"developer"`
	Icon      string             `json:"icon"`
	Type      string             `json:"type"`
	Points    []*ModelProbePoint `json:"points"`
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

	Ent           *ent.Client
	SystemService *SystemService
}

// ModelProbeService aggregates model-level availability metrics and serves sanitized public status.
type ModelProbeService struct {
	*AbstractService

	SystemService     *SystemService
	mu                sync.Mutex
	running           bool
	lastExecutionTime time.Time

	cacheMu      sync.RWMutex
	cacheGen     uint64
	cachedByKey  map[PublicStatusRange]cachedPublicStatusEntry
	cacheTTL     time.Duration
	loadGroup    singleflight.Group
}

// NewModelProbeService creates a new ModelProbeService and registers after-commit invalidation hooks.
func NewModelProbeService(params ModelProbeServiceParams) *ModelProbeService {
	svc := &ModelProbeService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		SystemService: params.SystemService,
		cachedByKey:   make(map[PublicStatusRange]cachedPublicStatusEntry),
		cacheTTL:      defaultPublicStatusCacheTTL,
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
					key != SystemKeyPublicStatusDefaultRange {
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
	routeToPublicModels    map[ChannelModelKey][]int
	fallbackAliasToModels  map[string][]int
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
		routeToPublicModels:    make(map[ChannelModelKey][]int),
		fallbackAliasToModels:  make(map[string][]int),
	}

	for _, m := range enabledModels {
		if m != nil && m.ModelID != "" {
			idx.enabledModelsByModelID[m.ModelID] = m
		}
	}

	for _, m := range publicModels {
		if m == nil {
			continue
		}
		idx.publicModelIDSet[m.ID] = struct{}{}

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
			idx.routeToPublicModels[key] = append(idx.routeToPublicModels[key], m.ID)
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

func (idx *publicModelRouteIndex) attributeRequest(req *modelProbeRequestRow, execs []modelProbeExecutionRow) []int {
	if req == nil {
		return nil
	}

	// Tier 1: explicit hit on an enabled model card owns this request exclusively.
	if directModel, ok := idx.enabledModelsByModelID[req.modelID]; ok {
		if _, isPublic := idx.publicModelIDSet[directModel.ID]; isPublic {
			return []int{directModel.ID}
		}
		return nil
	}

	// Tier 2: direct alias fallback requests not matching any enabled model card.
	matched := make(map[int]struct{})
	addModels := func(ids []int) {
		for _, id := range ids {
			matched[id] = struct{}{}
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
					addModels(idx.routeToPublicModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: exec.modelID}])
					addModels(idx.routeToPublicModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: req.modelID}])
				}
			}
			if !matchedCompletedExec && req.channelID > 0 {
				addModels(idx.routeToPublicModels[ChannelModelKey{ChannelID: req.channelID, ModelID: req.modelID}])
			}
		} else {
			// For failed alias requests, any attempted channel route that belongs to a model card counts once.
			for _, exec := range execs {
				if exec.channelID <= 0 {
					continue
				}
				addModels(idx.routeToPublicModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: exec.modelID}])
				addModels(idx.routeToPublicModels[ChannelModelKey{ChannelID: exec.channelID, ModelID: req.modelID}])
			}
		}
	} else if req.channelID > 0 {
		addModels(idx.routeToPublicModels[ChannelModelKey{ChannelID: req.channelID, ModelID: req.modelID}])
	} else {
		// Failed before any execution attempt (e.g. all candidate channels were cooling down).
		addModels(idx.fallbackAliasToModels[req.modelID])
	}

	if len(matched) == 0 {
		return nil
	}

	ids := make([]int, 0, len(matched))
	for id := range matched {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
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

	publicModels := lo.Filter(enabledModels, func(m *ent.Model, _ int) bool {
		return m != nil && m.Settings.IsPublicAvailabilityEnabled()
	})
	if len(publicModels) == 0 {
		log.Debug(ctx, "No public models enabled for availability probing")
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

	unmatchedIDs := make([]int, 0)
	for i := range requestRows {
		if _, isDirectModel := routeIndex.enabledModelsByModelID[requestRows[i].modelID]; !isDirectModel {
			unmatchedIDs = append(unmatchedIDs, requestRows[i].id)
		}
	}

	execsByRequestID, err := svc.queryRequestExecutions(ctx, unmatchedIDs)
	if err != nil {
		return err
	}

	accumulators := make(map[int]*modelProbeAccumulator, len(publicModels))
	for i := range requestRows {
		req := &requestRows[i]
		targetModelIDs := routeIndex.attributeRequest(req, execsByRequestID[req.id])
		for _, modelDBID := range targetModelIDs {
			acc := accumulators[modelDBID]
			if acc == nil {
				acc = &modelProbeAccumulator{}
				accumulators[modelDBID] = acc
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

	probes := make([]*ent.ModelProbeCreate, 0, len(accumulators))
	for _, m := range publicModels {
		acc := accumulators[m.ID]
		if acc == nil || acc.total == 0 {
			continue
		}
		stats := acc.toStats()
		probes = append(probes, svc.db.ModelProbe.Create().
			SetModelID(m.ID).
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
		OnConflictColumns(modelprobe.FieldModelID, modelprobe.FieldTimestamp).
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

	publicModels := lo.Filter(enabledModels, func(m *ent.Model, _ int) bool {
		return m != nil && m.Settings.IsPublicAvailabilityEnabled()
	})

	sortPublicModels(publicModels, svc.SystemService.PublicStatusModelOrderOrDefault(ctx))

	resultModels := make([]*PublicModelAvailability, 0, len(publicModels))
	if len(publicModels) == 0 {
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

	modelDBIDs := make([]int, len(publicModels))
	for i, m := range publicModels {
		modelDBIDs[i] = m.ID
	}

	probes, err := db.ModelProbe.Query().
		Where(
			modelprobe.ModelIDIn(modelDBIDs...),
			modelprobe.TimestampGT(startExclusive),
			modelprobe.TimestampLTE(endInclusive),
		).
		Order(ent.Asc(modelprobe.FieldTimestamp)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("query model probes: %w", err)
	}

	probesByModel := make(map[int][]*ent.ModelProbe, len(publicModels))
	for _, p := range probes {
		probesByModel[p.ModelID] = append(probesByModel[p.ModelID], p)
	}

	for _, m := range publicModels {
		points := aggregateProbesIntoBuckets(probesByModel[m.ID], timestamps, endInclusive, intervalSec)

		resultModels = append(resultModels, &PublicModelAvailability{
			ModelID:   m.ModelID,
			Name:      m.Name,
			Developer: m.Developer,
			Icon:      m.Icon,
			Type:      string(m.Type),
			Points:    points,
		})
	}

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

func sortPublicModels(models []*ent.Model, customOrder []string) {
	if len(models) <= 1 || len(customOrder) == 0 {
		return
	}

	rank := make(map[string]int, len(customOrder))
	for i, modelID := range customOrder {
		if _, exists := rank[modelID]; !exists {
			rank[modelID] = i
		}
	}

	slices.SortStableFunc(models, func(a, b *ent.Model) int {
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
