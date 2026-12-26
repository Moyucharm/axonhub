// 职责: 按固定 5 分钟 UTC 窗口被动采集 API 请求可用性并执行模型卡与自动发现的三层归因落库。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/biz/model_association_matcher.go
//   internal/server/biz/model_settings_inheritance.go
//   internal/ent/schema/model_probe.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   完全独立于渠道探测设置（ChannelSetting.Probe），仅统计 source='api' 且 status IN ('completed','failed') 的终态请求。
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
	"time"

	"entgo.io/ent/dialect"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xtime"
)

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
		enabledModelsByModelID: IndexModelsByEntryID(enabledModels),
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
		Order(ent.Asc(model.FieldID)).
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
	sqlDB, ok := unwrapSQLQueryDriver(svc.db.Driver())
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

	sqlDB, ok := unwrapSQLQueryDriver(svc.db.Driver())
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
