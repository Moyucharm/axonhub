// 职责: 定义公开模型可用性定时聚合探测记录的 Ent 单表结构（统一支持模型卡与自动发现模型）。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/gc/gc.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/database-indexes.md
// 注意事项:
//   使用 (probe_key, timestamp) 唯一索引支持跨窗口重算 upsert，probe_key 限制 MaxLen(191) 兼容 MySQL utf8mb4 索引长度。
//   probe_key 采用 "card:<model_db_id>" 与 "auto:<normalized_model_id>" 两种前缀，无外键约束，依赖 GC 4 天窗口自动清理。
//   对 GraphQL 全面跳过并通过 AlwaysDenyRule 强制仅由内部宿主/系统上下文访问。
package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/privacy"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type ModelProbe struct {
	ent.Schema
}

func (ModelProbe) Mixin() []ent.Mixin {
	return []ent.Mixin{}
}

func (ModelProbe) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("probe_key", "timestamp").
			StorageKey("model_probes_by_key_timestamp").
			Unique(),
		index.Fields("timestamp").
			StorageKey("model_probes_by_timestamp"),
	}
}

func (ModelProbe) Fields() []ent.Field {
	return []ent.Field{
		field.String("probe_key").MaxLen(191).Immutable(),
		field.Int("total_request_count"),
		field.Int("success_request_count"),
		field.Float("avg_tokens_per_second").Optional().Nillable(),
		field.Float("avg_time_to_first_token_ms").Optional().Nillable(),
		field.Int64("timestamp").Immutable(),
	}
}

func (ModelProbe) Edges() []ent.Edge {
	return nil
}

func (ModelProbe) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip(entgql.SkipAll)}
}

func (ModelProbe) Policy() ent.Policy {
	return privacy.Policy{
		Query:    privacy.QueryPolicy{privacy.AlwaysDenyRule()},
		Mutation: privacy.MutationPolicy{privacy.AlwaysDenyRule()},
	}
}
