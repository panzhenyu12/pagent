package tool

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// ToolFunc 是每个工具后端执行器的统一函数签名。
// 入参 args 为模型输出的原始 JSON；返回值为送回模型的字符串结果。
type ToolFunc func(ctx context.Context, args json.RawMessage) (string, error)

// RichHandler may return binary multimodal data separately from the compact tool text.
type RichHandler func(ctx context.Context, args json.RawMessage) (string, []provider.Attachment, error)

// RiskLevel 标识工具的副作用与危险级别，供 HITL 审批门禁决策（不会序列化给 LLM，不影响 Prefix Cache）。
// 零值 RiskUnset 在 EffectiveRisk() 中默认按 Fail-Closed 策略视为 RiskSideEffect。
type RiskLevel string

const (
	RiskUnset      RiskLevel = ""
	RiskReadOnly   RiskLevel = "read_only"
	RiskSideEffect RiskLevel = "side_effect"
	RiskDangerous  RiskLevel = "dangerous"
)

// RequiresApproval 返回该风险级别是否需要经过人工审批门禁。
func (r RiskLevel) RequiresApproval() bool {
	return r != RiskReadOnly
}

// ToolDef 把「模型可见的声明」与「后端执行器」绑定为一体两面。
type ToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	RiskLevel   RiskLevel
	Handler     ToolFunc
	RichHandler RichHandler
}

// EffectiveRisk 返回生效的风险级别；未显式标注时按 Fail-Closed 原则视为 RiskSideEffect。
func (d ToolDef) EffectiveRisk() RiskLevel {
	switch d.RiskLevel {
	case RiskReadOnly, RiskSideEffect, RiskDangerous:
		return d.RiskLevel
	default:
		return RiskSideEffect
	}
}

// Registry 管理所有已注册工具。
// 关键工程约束：使用 order []string 显式维护注册顺序，绝不遍历 Go map 生成 Specs()，
// 防止每轮请求 tools JSON 键序随机漂移导致 LLM Prefix Cache（前缀缓存）失效。
type Registry struct {
	order []string
	defs  map[string]ToolDef
}

// NewRegistry 创建一个空工具注册表。
func NewRegistry() *Registry {
	return &Registry{
		defs: make(map[string]ToolDef),
	}
}

// Register 注册一个工具；拒绝空名、空 Handler、非法 JSON Schema 或重复注册。
func (r *Registry) Register(def ToolDef) error {
	if def.Name == "" {
		return fmt.Errorf("tool name must not be empty")
	}
	if def.Handler == nil && def.RichHandler == nil {
		return fmt.Errorf("tool %q handler must not be nil", def.Name)
	}
	if len(def.InputSchema) == 0 || !json.Valid(def.InputSchema) {
		return fmt.Errorf("tool %q input_schema must be valid JSON", def.Name)
	}
	if _, exists := r.defs[def.Name]; exists {
		return fmt.Errorf("tool %q already registered", def.Name)
	}

	// 防御拷贝 InputSchema，避免外部修改污染注册表
	schemaCopy := make(json.RawMessage, len(def.InputSchema))
	copy(schemaCopy, def.InputSchema)
	def.InputSchema = schemaCopy

	r.order = append(r.order, def.Name)
	r.defs[def.Name] = def
	return nil
}

// RegisterWithGuard 注册工具并自动套上 OutputGuard 防爆窗中间件。
// 注意：read_artifact 工具自身已做硬上限控制，通常直接调用 Register 即可。
func (r *Registry) RegisterWithGuard(def ToolDef, store *ArtifactStore, cfg OutputGuardConfig) error {
	if store != nil {
		if def.Handler != nil {
			def.Handler = WrapWithOutputGuard(store, cfg, def.Name, def.Handler)
		}
		if def.RichHandler != nil {
			orig := def.RichHandler
			def.RichHandler = func(ctx context.Context, args json.RawMessage) (string, []provider.Attachment, error) {
				var atts []provider.Attachment
				guarded, err := WrapWithOutputGuard(store, cfg, def.Name, func(c context.Context, a json.RawMessage) (string, error) {
					out, media, callErr := orig(c, a)
					atts = media
					return out, callErr
				})(ctx, args)
				return guarded, atts, err
			}
		}
	}
	return r.Register(def)
}

// Get 按名称查找工具定义。
func (r *Registry) Get(name string) (ToolDef, bool) {
	def, ok := r.defs[name]
	return def, ok
}

// Specs 按稳定注册顺序返回发给模型的工具声明切片。
func (r *Registry) Specs() []provider.ToolSpec {
	specs := make([]provider.ToolSpec, 0, len(r.order))
	for _, name := range r.order {
		def := r.defs[name]
		specs = append(specs, provider.ToolSpec{
			Name:        def.Name,
			Description: def.Description,
			InputSchema: def.InputSchema,
		})
	}
	return specs
}

// Names 按注册顺序返回工具名称列表。
func (r *Registry) Names() []string {
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}
