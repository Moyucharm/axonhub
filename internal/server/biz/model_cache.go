// 职责: 使用与 API key 相同的 IndexedCache 按 model ID 缓存完整 Model 实体，并维护独立于 TTL 的入口别名 O(1) 映射与多实例同步。
// 关联文件:
//
//	internal/server/biz/api_key.go
//	internal/server/biz/model.go
//	internal/server/biz/channel_price.go
//	internal/pkg/xcache/live/indexed.go
//
// 注意事项:
//
//	缓存实体只读；事务读取绕过缓存，同一事务内多次模型写操作合并为一次提交后失效与别名刷新。
//	activeEntries 与 aliasToPrimary 独立于 IndexedCache TTL 维护，避免过期清理导致未修改模型的别名丢失。
//	增量读取包含软删除记录；列表不能用可能过期或尚未加载完整的 GetAll 代替数据库查询。

package biz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/watcher"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xcache/live"
)

type ModelCacheServiceParams struct {
	fx.In

	Ent         *ent.Client
	CacheConfig xcache.Config
}

type modelAliasRecord struct {
	primaryID string
	aliases   []string
}

type pendingModelInvalidation struct {
	keys []string
}

// ModelCacheService shares immutable Model entities between routing and pricing.
type ModelCacheService struct {
	db                *ent.Client
	cacheMu           sync.Mutex
	cache             *live.IndexedCache[string, *ent.Model]
	refreshMu         sync.Mutex
	aliasMu           sync.Mutex
	aliasPublishedGen atomic.Uint64
	activeEntries     map[int]modelAliasRecord
	aliasToPrimary    atomic.Pointer[map[string]string]
	txBatchMu         sync.Mutex
	txBatches         map[dialect.Driver]*pendingModelInvalidation
	notifier          watcher.Notifier[live.CacheEvent[string]]
	stopped           atomic.Bool
}

func NewModelCacheService(params ModelCacheServiceParams) *ModelCacheService {
	mode := params.CacheConfig.Mode
	if mode == "" {
		mode = xcache.ModeMemory
	}
	if mode == xcache.ModeTwoLevel {
		mode = watcher.ModeRedis
	}
	notifier, err := watcher.NewWatcherFromConfig[live.CacheEvent[string]](watcher.Config{
		Mode: mode, Redis: params.CacheConfig.Redis,
	}, watcher.WatcherFromConfigOptions{RedisChannel: "axonhub:cache:models:indexed:v1", Buffer: 32})
	if err != nil {
		panic(fmt.Errorf("model watcher init failed: %w", err))
	}
	ttl := params.CacheConfig.Memory.Expiration
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	svc := &ModelCacheService{
		db:            params.Ent,
		activeEntries: make(map[int]modelAliasRecord),
		txBatches:     make(map[dialect.Driver]*pendingModelInvalidation),
		notifier:      notifier,
	}
	emptyAliases := make(map[string]string)
	svc.aliasToPrimary.Store(&emptyAliases)
	svc.initCache(svc.options(ttl))
	if err := svc.cache.Load(context.Background()); err != nil {
		svc.Stop()
		panic(fmt.Errorf("model cache initial load failed: %w", err))
	}
	// Cover bulk writes and backup restoration as well as ModelService mutations.
	params.Ent.Model.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			if svc.stopped.Load() {
				return next.Mutate(ctx, mutation)
			}
			m, ok := mutation.(*ent.ModelMutation)
			if !ok {
				return next.Mutate(ctx, mutation)
			}
			// Client hooks precede schema privacy hooks. For updates/deletes, authorize before
			// host reads used to collect old cache keys; creates perform no pre-mutation host reads.
			if !m.Op().Is(ent.OpCreate) {
				if err := model.Policy.EvalMutation(ctx, m); err != nil {
					return nil, err
				}
			}
			keys, err := svc.mutationKeys(ctx, m)
			if err != nil {
				return nil, err
			}
			value, err := next.Mutate(ctx, mutation)
			if err != nil {
				return value, err
			}
			if key, ok := m.ModelID(); ok {
				keys = append(keys, key)
			}
			if tx, txErr := m.Tx(); txErr == nil {
				svc.queueTxInvalidation(ctx, tx, keys)
			} else if tx := ent.TxFromContext(ctx); tx != nil {
				svc.queueTxInvalidation(ctx, tx, keys)
			} else {
				svc.invalidate(context.WithoutCancel(ctx), keys)
			}
			return value, nil
		})
	})
	return svc
}

// queueTxInvalidation coalesces all model mutations inside one transaction (e.g. bulk create or backup restore)
// into a single post-commit cache invalidation, alias refresh, and watcher broadcast.
// Keyed by tx.Client().Driver() because Ent's ModelMutation.Tx() allocates a fresh *ent.Tx wrapper per call
// while sharing the same underlying txDriver across the transaction.
func (s *ModelCacheService) queueTxInvalidation(ctx context.Context, tx *ent.Tx, keys []string) {
	callbackCtx := context.WithoutCancel(ctx)
	txKey := tx.Client().Driver()
	s.txBatchMu.Lock()
	if s.txBatches == nil {
		s.txBatches = make(map[dialect.Driver]*pendingModelInvalidation)
	}
	batch, exists := s.txBatches[txKey]
	if !exists {
		batch = &pendingModelInvalidation{}
		s.txBatches[txKey] = batch
		tx.OnCommit(func(next ent.Committer) ent.Committer {
			return ent.CommitFunc(func(commitCtx context.Context, committedTx *ent.Tx) error {
				err := next.Commit(commitCtx, committedTx)
				s.txBatchMu.Lock()
				pending := s.txBatches[txKey]
				delete(s.txBatches, txKey)
				s.txBatchMu.Unlock()
				if err == nil && pending != nil {
					s.invalidate(callbackCtx, pending.keys)
				}
				return err
			})
		})
		tx.OnRollback(func(next ent.Rollbacker) ent.Rollbacker {
			return ent.RollbackFunc(func(rollbackCtx context.Context, rolledBackTx *ent.Tx) error {
				s.txBatchMu.Lock()
				delete(s.txBatches, txKey)
				s.txBatchMu.Unlock()
				return next.Rollback(rollbackCtx, rolledBackTx)
			})
		})
	}
	batch.keys = append(batch.keys, keys...)
	s.txBatchMu.Unlock()
}

func (s *ModelCacheService) initCache(options live.IndexedOptions[string, *ent.Model]) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.cache = live.NewIndexedCache(options)
}

func (s *ModelCacheService) options(ttl time.Duration) live.IndexedOptions[string, *ent.Model] {
	return live.IndexedOptions[string, *ent.Model]{
		Name: "axonhub:models:indexed:v1", TTL: ttl, RefreshInterval: 30 * time.Second,
		DebounceDelay: 500 * time.Millisecond,
		KeyFunc:       func(m *ent.Model) string { return m.ModelID },
		DeletedFunc:   func(m *ent.Model) bool { return m.DeletedAt != 0 },
		Watcher:       s.notifier, LoadOneFunc: s.loadOne, LoadSinceFunc: s.loadSince,
	}
}

func (s *ModelCacheService) Stop() {
	s.stopped.Store(true)
	s.cache.Stop()
}

// PublishedGeneration returns the monotonic generation counter bumped whenever
// local model mutations commit or incremental refreshes update model metadata.
func (s *ModelCacheService) PublishedGeneration() uint64 {
	if s == nil {
		return 0
	}
	return s.aliasPublishedGen.Load()
}

func (s *ModelCacheService) loadOne(ctx context.Context, key string) (*ent.Model, error) {
	return authz.RunAsHost(ctx, s.db, "model-cache-load", func(ctx context.Context) (*ent.Model, error) {
		item, err := s.db.Model.Query().Where(model.ModelID(key)).First(ctx)
		if ent.IsNotFound(err) {
			return nil, live.ErrKeyNotFound
		}
		return item, err
	})
}

func (s *ModelCacheService) loadSince(ctx context.Context, since time.Time) ([]*ent.Model, time.Time, error) {
	startGen := s.aliasPublishedGen.Load()
	items, err := authz.RunAsHost(ctx, s.db, "model-cache-refresh", func(ctx context.Context) ([]*ent.Model, error) {
		query := s.db.Model.Query().Order(ent.Asc(model.FieldID))
		if !since.IsZero() {
			query = query.Where(model.UpdatedAtGTE(since))
		}
		return query.All(schematype.SkipSoftDelete(ctx))
	})
	if err != nil {
		return nil, since, err
	}
	latest := since
	// ModelID is mutable, unlike an entity's primary key. A notification may be
	// lost, so incremental refresh must also remove old names of changed entities.
	renamed := make(map[int]string, len(items))
	for _, item := range items {
		renamed[item.ID] = item.ModelID
		if item.UpdatedAt.After(latest) {
			latest = item.UpdatedAt
		}
	}
	s.cacheMu.Lock()
	cache := s.cache
	s.cacheMu.Unlock()
	if cache != nil {
		for key, item := range cache.GetAll() {
			if newKey, ok := renamed[item.ID]; ok && newKey != key {
				cache.Invalidate(key)
			}
		}
	}

	// Update TTL-independent activeEntries instead of reading from cache.GetAll(),
	// so expired cache entries never erase aliases of unchanged models.
	// If a concurrent local mutation advanced aliasPublishedGen while loadSince was in flight,
	// reconcile with a fresh snapshot so remote updates covered by `latest` are never lost.
	if !s.applyAliasDelta(items, since.IsZero(), startGen) && !since.IsZero() && len(items) > 0 {
		s.refreshAliasIndex(ctx, true, 0)
	}
	return items, latest, nil
}

func (s *ModelCacheService) applyAliasDelta(items []*ent.Model, fullSnapshot bool, startGen uint64) bool {
	if !fullSnapshot && len(items) == 0 {
		return true
	}

	s.aliasMu.Lock()
	defer s.aliasMu.Unlock()

	// Do not let a slower snapshot overwrite a newer refresh published concurrently.
	if s.aliasPublishedGen.Load() != startGen {
		return false
	}

	if fullSnapshot || s.activeEntries == nil {
		s.activeEntries = make(map[int]modelAliasRecord, len(items))
	}
	for _, item := range items {
		if item == nil {
			continue
		}
		if item.DeletedAt != 0 {
			delete(s.activeEntries, item.ID)
			continue
		}
		s.activeEntries[item.ID] = modelAliasRecord{
			primaryID: item.ModelID,
			aliases:   item.Settings.NormalizedAliases(item.ModelID),
		}
	}
	s.publishAliasMapLocked()
	return true
}

func (s *ModelCacheService) publishAliasMapLocked() {
	ids := make([]int, 0, len(s.activeEntries))
	primaries := make(map[string]struct{}, len(s.activeEntries))
	for id, rec := range s.activeEntries {
		ids = append(ids, id)
		if trimmed := strings.TrimSpace(rec.primaryID); trimmed != "" {
			primaries[trimmed] = struct{}{}
		}
	}
	slices.Sort(ids)

	next := make(map[string]string)
	for _, id := range ids {
		rec := s.activeEntries[id]
		for _, alias := range rec.aliases {
			if _, isPrimary := primaries[alias]; isPrimary {
				continue
			}
			if _, exists := next[alias]; !exists {
				next[alias] = rec.primaryID
			}
		}
	}
	s.aliasToPrimary.Store(&next)
	s.aliasPublishedGen.Add(1)
}

func (s *ModelCacheService) mutationKeys(ctx context.Context, m *ent.ModelMutation) ([]string, error) {
	if m.Op().Is(ent.OpCreate) {
		return nil, nil
	}
	client := m.Client()
	return authz.RunAsHost(ctx, client, "model-cache-mutation-keys", func(ctx context.Context) ([]string, error) {
		ids, err := m.IDs(ctx)
		if err != nil {
			return nil, err
		}
		return client.Model.Query().Where(model.IDIn(ids...)).Select(model.FieldModelID).Strings(ctx)
	})
}

func (s *ModelCacheService) invalidate(ctx context.Context, keys []string) {
	if s.stopped.Load() || len(keys) == 0 {
		return
	}
	unique := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		unique[key] = struct{}{}
	}
	keys = keys[:0]
	for key := range unique {
		s.cache.Invalidate(key)
		keys = append(keys, key)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	s.refreshAliasKeys(ctx, keys)
	if err := s.notifier.Notify(ctx, live.NewInvalidateKeysEvent(keys...)); err != nil {
		log.Warn(ctx, "model cache watcher notify failed", log.Cause(err))
	}
	// Trigger debounced incremental refresh on remote instances so their alias indices converge promptly.
	if err := s.notifier.Notify(ctx, live.NewRefreshEvent[string](time.Time{})); err != nil {
		log.Warn(ctx, "model cache watcher refresh notify failed", log.Cause(err))
	}
}

// refreshAliasKeys updates activeEntries only for the mutated model IDs in O(len(keys))
// instead of full-scanning the models table on every local write.
func (s *ModelCacheService) refreshAliasKeys(ctx context.Context, keys []string) {
	if s.stopped.Load() || s.db == nil || len(keys) == 0 {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	items, err := authz.RunAsHost(ctx, s.db, "model-cache-alias-key-refresh", func(hostCtx context.Context) ([]*ent.Model, error) {
		return s.db.Model.Query().
			Where(model.ModelIDIn(keys...)).
			Select(model.FieldID, model.FieldModelID, model.FieldSettings, model.FieldDeletedAt).
			Order(ent.Asc(model.FieldID)).
			All(schematype.SkipSoftDelete(hostCtx))
	})
	if err != nil {
		log.Warn(ctx, "model cache targeted alias refresh failed", log.Cause(err))
		return
	}

	keySet := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		keySet[k] = struct{}{}
	}
	seenActive := make(map[int]struct{}, len(items))

	s.aliasMu.Lock()
	if s.activeEntries == nil {
		s.activeEntries = make(map[int]modelAliasRecord, len(items))
	}
	for _, m := range items {
		if m == nil {
			continue
		}
		if m.DeletedAt != 0 {
			delete(s.activeEntries, m.ID)
			continue
		}
		seenActive[m.ID] = struct{}{}
		s.activeEntries[m.ID] = modelAliasRecord{
			primaryID: m.ModelID,
			aliases:   m.Settings.NormalizedAliases(m.ModelID),
		}
	}
	// Evict any entry whose primaryID was among the mutated keys (e.g. hard-deleted or renamed away)
	// and was not returned as active.
	for id, rec := range s.activeEntries {
		if _, wasMutatedKey := keySet[rec.primaryID]; wasMutatedKey {
			if _, stillPresent := seenActive[id]; !stillPresent {
				delete(s.activeEntries, id)
			}
		}
	}
	s.publishAliasMapLocked()
	s.aliasMu.Unlock()
}

// refreshAliasIndex reloads active model alias mappings serially.
// When force is false, concurrent callers observing the same observedGen share a single DB query.
func (s *ModelCacheService) refreshAliasIndex(ctx context.Context, force bool, observedGen uint64) {
	if s.stopped.Load() || s.db == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	if !force && s.aliasPublishedGen.Load() > observedGen {
		return
	}

	models, err := authz.RunAsHost(ctx, s.db, "model-cache-alias-refresh", func(hostCtx context.Context) ([]*ent.Model, error) {
		return s.db.Model.Query().
			Select(model.FieldID, model.FieldModelID, model.FieldSettings).
			Order(ent.Asc(model.FieldID)).
			All(hostCtx)
	})
	if err != nil {
		log.Warn(ctx, "model cache alias index refresh failed", log.Cause(err))
		return
	}

	s.aliasMu.Lock()
	s.activeEntries = make(map[int]modelAliasRecord, len(models))
	for _, m := range models {
		if m == nil || m.DeletedAt != 0 {
			continue
		}
		s.activeEntries[m.ID] = modelAliasRecord{
			primaryID: m.ModelID,
			aliases:   m.Settings.NormalizedAliases(m.ModelID),
		}
	}
	s.publishAliasMapLocked()
	s.aliasMu.Unlock()
}

// get is an internal host lookup; public entry points must authorize callers.
// It resolves both primary ModelIDs and configured entry aliases in O(1) without extra SQL on the hot path.
func (s *ModelCacheService) get(ctx context.Context, client *ent.Client, id string) (*ent.Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ent.TxFromContext(ctx) != nil || client != s.db {
		return getModelByEntryIDDirect(ctx, client, id)
	}

	observedGen := s.aliasPublishedGen.Load()
	if aliasMap := s.aliasToPrimary.Load(); aliasMap != nil {
		if primaryID, ok := (*aliasMap)[id]; ok {
			item, err := s.cache.Get(ctx, primaryID)
			if err == nil && item.Settings.HasAlias(item.ModelID, id) {
				return item, nil
			}
			if err != nil && !errors.Is(err, live.ErrKeyNotFound) {
				return nil, err
			}

			// Stale alias mapping OR stale cached primary entity (e.g. new alias added remotely while
			// the primary entity was still cached): refresh alias index and reload the target card once.
			s.refreshAliasIndex(ctx, false, observedGen)
			if refreshedMap := s.aliasToPrimary.Load(); refreshedMap != nil {
				if newPrimary, stillAlias := (*refreshedMap)[id]; stillAlias {
					var (
						retryItem *ent.Model
						retryErr  error
					)
					if newPrimary == primaryID {
						retryItem, retryErr = s.cache.Reload(ctx, newPrimary)
					} else {
						retryItem, retryErr = s.cache.Get(ctx, newPrimary)
						if (retryErr == nil && !retryItem.Settings.HasAlias(retryItem.ModelID, id)) || errors.Is(retryErr, live.ErrKeyNotFound) {
							retryItem, retryErr = s.cache.Reload(ctx, newPrimary)
						}
					}
					if retryErr == nil && retryItem.Settings.HasAlias(retryItem.ModelID, id) {
						return retryItem, nil
					}
					if retryErr != nil && !errors.Is(retryErr, live.ErrKeyNotFound) {
						return nil, retryErr
					}
					return nil, &ent.NotFoundError{}
				}
			}
		}
	}

	item, err := s.cache.Get(ctx, id)
	if errors.Is(err, live.ErrKeyNotFound) {
		return nil, &ent.NotFoundError{}
	}
	return item, err
}

func getModelByEntryIDDirect(ctx context.Context, client *ent.Client, id string) (*ent.Model, error) {
	item, err := client.Model.Query().Where(model.ModelID(id)).First(ctx)
	if err == nil {
		return item, nil
	}
	if !ent.IsNotFound(err) {
		return nil, err
	}

	candidates, listErr := client.Model.Query().
		Order(ent.Asc(model.FieldID)).
		All(ctx)
	if listErr != nil {
		return nil, listErr
	}
	for _, m := range candidates {
		if m != nil && m.Settings.HasAlias(m.ModelID, id) {
			return m, nil
		}
	}
	return nil, &ent.NotFoundError{}
}
