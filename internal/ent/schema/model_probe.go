// 职责: 定义模型可用性定时聚合探测记录的 Ent 数据库表结构。
// 关联文件:
//   internal/ent/schema/model.go
//   internal/server/biz/model_probe.go
//   internal/server/gc/gc.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/database-indexes.md
// 注意事项:
//   使用 (model_id, timestamp) 唯一索引支持跨窗口重算 upsert，另建 timestamp 索引支撑按时间扫描与 GC 清理。
//   对 GraphQL 全面跳过并通过 AlwaysDenyRule 强制仅由内部宿主/系统上下文访问。
package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/privacy"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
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
		index.Fields("model_id", "timestamp").
			StorageKey("model_probes_by_model_id_timestamp").
			Unique(),
		index.Fields("timestamp").
			StorageKey("model_probes_by_timestamp"),
	}
}

func (ModelProbe) Fields() []ent.Field {
	return []ent.Field{
		field.Int("model_id").Immutable(),
		field.Int("total_request_count"),
		field.Int("success_request_count"),
		field.Float("avg_tokens_per_second").Optional().Nillable(),
		field.Float("avg_time_to_first_token_ms").Optional().Nillable(),
		field.Int64("timestamp").Immutable(),
	}
}

func (ModelProbe) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("model", Model.Type).
			Ref("model_probes").
			Field("model_id").
			Required().
			Immutable().
			Unique(),
	}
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
