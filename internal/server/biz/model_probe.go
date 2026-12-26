// 职责: 管理公开模型可用性服务实例、Ent 缓存失效钩子、调度注册以及带单飞与防放大缓存的公开查询入口。
// 关联文件:
//   internal/server/biz/model_probe_collector.go
//   internal/server/biz/model_probe_query.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/biz/system_public_status.go
//   internal/server/api/public_status.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   空 range 查询在缓存前即归一化到当前 defaultRange，避免默认窗口占用重复缓存槽位与重复查库。
//   unwrapSQLQueryDriver 支持递归解包 *dialect.DebugDriver，保证开启 db.debug=true 时原生聚合 SQL 仍正常工作。
package biz

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"entgo.io/ent/dialect"
	"go.uber.org/fx"
	"golang.org/x/sync/singleflight"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

const (
	defaultPublicStatusCacheTTL   = 60 * time.Second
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

func unwrapSQLQueryDriver(drv dialect.Driver) (sqlQueryDriver, bool) {
	for drv != nil {
		if sqlDrv, ok := drv.(sqlQueryDriver); ok {
			return sqlDrv, true
		}
		if dbg, ok := drv.(*dialect.DebugDriver); ok {
			drv = dbg.Driver
			continue
		}
		if unwrapper, ok := drv.(interface{ Unwrap() dialect.Driver }); ok {
			drv = unwrapper.Unwrap()
			continue
		}
		break
	}
	return nil, false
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

// GetPublicModelStatus returns the sanitized availability time-series for all enabled public models.
// When requestedRange is empty or unrecognized, the admin-configured default display range is used.
func (svc *ModelProbeService) GetPublicModelStatus(ctx context.Context, requestedRange PublicStatusRange) (*PublicModelStatusResponse, error) {
	cacheKey, ok := ParsePublicStatusRange(string(requestedRange))
	if !ok {
		cacheKey = svc.SystemService.PublicStatusDefaultRangeOrDefault(ctx)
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
