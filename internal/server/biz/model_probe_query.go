// 职责: 执行公开模型状态页的 24h 热度预聚合、目标时间片分桶汇总、模型卡与自动发现合并以及排序输出。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/biz/system_public_status.go
//   internal/server/biz/model.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   开启自动发现时先在数据库侧按 probe_key 做 24h GROUP BY 热度汇总，仅按 ProbeKeyIn 拉取展示窗口内的目标模型分片，防止长窗口全表加载放大。
//   卡主 ID 对应的历史 auto 分片按 timestamp 去重防止创建边界双计；后挂入口别名与显式 aliasRedirects 的历史分片始终无损合并。
package biz

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"entgo.io/ent/dialect"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/objects"
)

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

type publicCardIndex struct {
	publicModels        []*ent.Model
	publicCardByExactID map[string]*ent.Model
	publicCardByNormID  map[string]*ent.Model
	hiddenCardByExactID map[string]struct{}
	hiddenCardByNormID  map[string]struct{}
}

func buildPublicCardIndex(enabledModels []*ent.Model) *publicCardIndex {
	idx := &publicCardIndex{
		publicModels:        make([]*ent.Model, 0, len(enabledModels)),
		publicCardByNormID:  make(map[string]*ent.Model),
		hiddenCardByExactID: make(map[string]struct{}),
		hiddenCardByNormID:  make(map[string]struct{}),
	}

	for _, m := range enabledModels {
		if m == nil {
			continue
		}
		if m.Settings.IsPublicAvailabilityEnabled() {
			idx.publicModels = append(idx.publicModels, m)
			continue
		}
		for _, entryID := range objects.ModelEntryIDs(m.ModelID, m.Settings) {
			idx.hiddenCardByExactID[entryID] = struct{}{}
			if normID := NormalizeAutoModelID(entryID); normID != "" {
				idx.hiddenCardByNormID[normID] = struct{}{}
			}
		}
	}

	idx.publicCardByExactID = IndexModelsByEntryID(idx.publicModels)
	for _, m := range idx.publicModels {
		if normID := NormalizeAutoModelID(m.ModelID); normID != "" {
			if _, exists := idx.publicCardByNormID[normID]; !exists {
				idx.publicCardByNormID[normID] = m
			}
		}
	}
	for _, m := range idx.publicModels {
		for _, alias := range m.Settings.NormalizedAliases(m.ModelID) {
			if normID := NormalizeAutoModelID(alias); normID != "" {
				if _, exists := idx.publicCardByNormID[normID]; !exists {
					idx.publicCardByNormID[normID] = m
				}
			}
		}
	}

	return idx
}

func (idx *publicCardIndex) resolvePublicCard(exactTarget, normID string) *ent.Model {
	if card := idx.publicCardByExactID[exactTarget]; card != nil {
		return card
	}
	// Never fall back to normalized suffix matching when exactTarget explicitly names a hidden
	// card or carries a provider prefix (e.g. "openai/gpt-4o" must not fall back to "azure/gpt-4o").
	if _, hidden := idx.hiddenCardByExactID[exactTarget]; hidden || strings.Contains(exactTarget, "/") {
		return nil
	}
	return idx.publicCardByNormID[normID]
}

func (idx *publicCardIndex) isHidden(exactTarget, normID string) bool {
	if _, hidden := idx.hiddenCardByExactID[exactTarget]; hidden {
		return true
	}
	_, hidden := idx.hiddenCardByNormID[normID]
	return hidden
}

func (svc *ModelProbeService) queryAutoModelHeat(ctx context.Context, db *ent.Client, startExclusive, endInclusive int64) (map[string]int, error) {
	sqlDB, ok := unwrapSQLQueryDriver(db.Driver())
	if !ok {
		probes, err := db.ModelProbe.Query().
			Where(
				modelprobe.TimestampGT(startExclusive),
				modelprobe.TimestampLTE(endInclusive),
				modelprobe.ProbeKeyHasPrefix(probeKeyAutoPrefix),
			).
			Select(modelprobe.FieldProbeKey, modelprobe.FieldTotalRequestCount).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("query auto model heat: %w", err)
		}
		totals := make(map[string]int)
		for _, p := range probes {
			totals[p.ProbeKey] += p.TotalRequestCount
		}
		return totals, nil
	}

	useDollar := sqlDB.Dialect() == dialect.Postgres
	p1, p2, p3 := "?", "?", "?"
	if useDollar {
		p1, p2, p3 = "$1", "$2", "$3"
	}

	query := fmt.Sprintf(`
SELECT probe_key, SUM(total_request_count)
FROM model_probes
WHERE timestamp > %s AND timestamp <= %s AND probe_key LIKE %s
GROUP BY probe_key`, p1, p2, p3)

	rows, err := sqlDB.DB().QueryContext(ctx, query, startExclusive, endInclusive, probeKeyAutoPrefix+"%")
	if err != nil {
		return nil, fmt.Errorf("query auto model heat: %w", err)
	}
	defer func() { _ = rows.Close() }()

	totals := make(map[string]int)
	for rows.Next() {
		var (
			key   string
			total int
		)
		if err := rows.Scan(&key, &total); err != nil {
			return nil, fmt.Errorf("scan auto model heat: %w", err)
		}
		if _, isAuto := parseAutoModelProbeKey(key); isAuto {
			totals[key] = total
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate auto model heat: %w", err)
	}
	return totals, nil
}

func (svc *ModelProbeService) selectAutoCandidates(
	ctx context.Context,
	db *ent.Client,
	cards *publicCardIndex,
	autoConfig PublicStatusAutoConfig,
	redirectMap map[string]string,
	excludedSet map[string]struct{},
	endInclusive int64,
) ([]string, error) {
	if !autoConfig.Enabled {
		return nil, nil
	}

	heatStartExclusive := endInclusive - int64(24*time.Hour/time.Second)
	rawHeat, err := svc.queryAutoModelHeat(ctx, db, heatStartExclusive, endInclusive)
	if err != nil {
		return nil, err
	}
	if len(rawHeat) == 0 {
		return nil, nil
	}

	autoHeatTotal := make(map[string]int)

	for probeKey, count := range rawHeat {
		rawNormID, isAuto := parseAutoModelProbeKey(probeKey)
		if !isAuto {
			continue
		}
		finalTarget, finalNormID := resolveAliasRedirectTarget(rawNormID, redirectMap)
		if finalNormID == "" {
			continue
		}
		if cards.resolvePublicCard(finalTarget, finalNormID) != nil {
			continue
		}
		if cards.isHidden(finalTarget, finalNormID) {
			continue
		}
		if _, excluded := excludedSet[finalNormID]; excluded {
			continue
		}

		autoHeatTotal[finalNormID] += count
	}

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

	return candidates, nil
}

func collectRequiredProbeKeys(
	cards *publicCardIndex,
	redirectMap map[string]string,
	autoCandidates []string,
) []string {
	keys := make([]string, 0, len(cards.publicModels)*2+len(autoCandidates))
	seen := make(map[string]struct{}, len(cards.publicModels)*2+len(autoCandidates))
	addKey := func(k string) {
		if k == "" {
			return
		}
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}

	for _, m := range cards.publicModels {
		addKey(modelCardProbeKey(m.ID))
		for _, entryID := range objects.ModelEntryIDs(m.ModelID, m.Settings) {
			if autoKey, ok := autoModelProbeKey(NormalizeAutoModelID(entryID)); ok {
				addKey(autoKey)
			}
		}
	}

	selectedAutoSet := make(map[string]struct{}, len(autoCandidates))
	for _, cand := range autoCandidates {
		selectedAutoSet[cand] = struct{}{}
		if autoKey, ok := autoModelProbeKey(cand); ok {
			addKey(autoKey)
		}
	}

	// Include every redirect source targeting either a public card or a selected auto candidate,
	// even if that source only had traffic earlier in a 3d display window (outside the 24h heat window).
	for fromNorm := range redirectMap {
		finalTarget, finalNormID := resolveAliasRedirectTarget(fromNorm, redirectMap)
		if cards.resolvePublicCard(finalTarget, finalNormID) != nil {
			if autoKey, ok := autoModelProbeKey(fromNorm); ok {
				addKey(autoKey)
			}
			continue
		}
		if _, selected := selectedAutoSet[finalNormID]; selected {
			if autoKey, ok := autoModelProbeKey(fromNorm); ok {
				addKey(autoKey)
			}
		}
	}

	return keys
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
	cards := buildPublicCardIndex(enabledModels)

	resultModels := make([]*PublicModelAvailability, 0, len(cards.publicModels))
	if len(cards.publicModels) == 0 && !autoConfig.Enabled {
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

	redirectMap := buildAliasRedirectMap(autoConfig.AliasRedirects)
	excludedSet := make(map[string]struct{}, len(autoConfig.ExcludedModels))
	for _, id := range autoConfig.ExcludedModels {
		if norm := NormalizeAutoModelID(id); norm != "" {
			excludedSet[norm] = struct{}{}
		}
	}

	autoCandidates, err := svc.selectAutoCandidates(ctx, db, cards, autoConfig, redirectMap, excludedSet, endInclusive)
	if err != nil {
		return nil, err
	}

	selectedAutoSet := make(map[string]struct{}, len(autoCandidates))
	for _, cand := range autoCandidates {
		selectedAutoSet[cand] = struct{}{}
	}

	probeKeys := collectRequiredProbeKeys(cards, redirectMap, autoCandidates)
	var probes []*ent.ModelProbe
	if len(probeKeys) > 0 {
		probes, err = db.ModelProbe.Query().
			Where(
				modelprobe.TimestampGT(startExclusive),
				modelprobe.TimestampLTE(endInclusive),
				modelprobe.ProbeKeyIn(probeKeys...),
			).
			Order(ent.Asc(modelprobe.FieldTimestamp)).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("query model probes: %w", err)
		}
	}

	cardDirectProbes := make(map[int][]*ent.ModelProbe, len(cards.publicModels))
	cardDirectTimestamps := make(map[int]map[int64]struct{}, len(cards.publicModels))
	cardPrimaryBackfillProbes := make(map[int][]*ent.ModelProbe)
	cardAdditiveProbes := make(map[int][]*ent.ModelProbe)
	autoDisplayProbes := make(map[string][]*ent.ModelProbe, len(autoCandidates))

	for _, p := range probes {
		if p == nil {
			continue
		}
		if cardID, isCard := parseModelCardProbeKey(p.ProbeKey); isCard {
			cardDirectProbes[cardID] = append(cardDirectProbes[cardID], p)
			tsSet := cardDirectTimestamps[cardID]
			if tsSet == nil {
				tsSet = make(map[int64]struct{})
				cardDirectTimestamps[cardID] = tsSet
			}
			tsSet[p.Timestamp] = struct{}{}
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
		wasRedirected := finalTarget != rawNormID

		if targetCard := cards.resolvePublicCard(finalTarget, finalNormID); targetCard != nil {
			// Primary-ID historical auto probes are boundary backfills (skip timestamps already covered by card:<id>);
			// explicit redirects and late-attached entry aliases are additive across all timestamps.
			if !wasRedirected && rawNormID == NormalizeAutoModelID(targetCard.ModelID) {
				cardPrimaryBackfillProbes[targetCard.ID] = append(cardPrimaryBackfillProbes[targetCard.ID], p)
			} else {
				cardAdditiveProbes[targetCard.ID] = append(cardAdditiveProbes[targetCard.ID], p)
			}
			continue
		}

		if _, selected := selectedAutoSet[finalNormID]; selected {
			autoDisplayProbes[finalNormID] = append(autoDisplayProbes[finalNormID], p)
		}
	}

	for _, m := range cards.publicModels {
		merged := make([]*ent.ModelProbe, 0, len(cardDirectProbes[m.ID])+len(cardPrimaryBackfillProbes[m.ID])+len(cardAdditiveProbes[m.ID]))
		merged = append(merged, cardDirectProbes[m.ID]...)
		directTS := cardDirectTimestamps[m.ID]
		for _, bp := range cardPrimaryBackfillProbes[m.ID] {
			if _, exists := directTS[bp.Timestamp]; !exists {
				merged = append(merged, bp)
			}
		}
		merged = append(merged, cardAdditiveProbes[m.ID]...)

		resultModels = append(resultModels, &PublicModelAvailability{
			ModelID:   m.ModelID,
			Name:      m.Name,
			Developer: m.Developer,
			Icon:      m.Icon,
			Type:      string(m.Type),
			Source:    PublicModelSourceCard,
			Points:    aggregateProbesIntoBuckets(merged, timestamps, endInclusive, intervalSec),
		})
	}

	if len(autoCandidates) > 0 {
		autoModels := make([]*PublicModelAvailability, 0, len(autoCandidates))
		for _, normID := range autoCandidates {
			meta := svc.metaCache.lookup(svc.CatalogService, normID)
			autoModels = append(autoModels, &PublicModelAvailability{
				ModelID:   normID,
				Name:      meta.Name,
				Developer: meta.Developer,
				Icon:      meta.Icon,
				Type:      meta.Type,
				Source:    PublicModelSourceAuto,
				Points:    aggregateProbesIntoBuckets(autoDisplayProbes[normID], timestamps, endInclusive, intervalSec),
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
