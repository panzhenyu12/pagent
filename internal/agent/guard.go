package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

// LoopGuardConfig 控制单次 RunTurn 的确定性安全边界。
type LoopGuardConfig struct {
	DisableBudgetStop bool                  // keep accounting while disabling the weighted stop
	MaxSteps          int                   // 单次提问最多允许多少轮模型调用（默认 150）
	MaxWeightedBudget float64               // 单次提问的加权 Token 预算上限（默认 5,000,000 预算单位）
	ReserveRatio      float64               // 给无工具收尾（finishWithoutTools）预留的余量比例（默认 0.15）
	MaxRepeatCalls    int                   // 同一 (tool_name, canonical_args) 指纹允许执行的最高次数（默认 2）
	Weights           provider.UsageWeights // 各类 Token 的加权折算系数
}

// DefaultLoopGuardConfig 返回推荐的默认护栏配置。
func DefaultLoopGuardConfig() LoopGuardConfig {
	return LoopGuardConfig{
		MaxSteps:          150,
		MaxWeightedBudget: 5_000_000,
		ReserveRatio:      0.15,
		MaxRepeatCalls:    2,
		Weights:           provider.DefaultUsageWeights(),
	}
}

func (c LoopGuardConfig) withDefaults() LoopGuardConfig {
	d := DefaultLoopGuardConfig()
	if c.MaxSteps <= 0 {
		c.MaxSteps = d.MaxSteps
	}
	if c.MaxWeightedBudget <= 0 {
		c.MaxWeightedBudget = d.MaxWeightedBudget
	}
	if c.ReserveRatio <= 0 || c.ReserveRatio >= 0.5 {
		c.ReserveRatio = d.ReserveRatio
	}
	if c.MaxRepeatCalls <= 0 {
		c.MaxRepeatCalls = d.MaxRepeatCalls
	}
	if c.Weights == (provider.UsageWeights{}) {
		c.Weights = d.Weights
	}
	return c
}

// GuardStats 暴露单次 RunTurn 的实时护栏统计，便于 CLI 展示与日志观测。
type GuardStats struct {
	Steps        int
	Usage        provider.NormalizedUsage
	WeightedUsed float64
	BudgetLimit  float64
	BlockedCalls int
}

// LoopGuard 独占于单次 RunTurn 内层循环，负责三件事：
//  1. 步数上限熔断；
//  2. 加权 Token 预算记账与预留余量熔断；
//  3. SHA-256 指纹去重（同时拦截原地死循环 A->A->A 和乒乓循环 A->B->A->B->A）。
type LoopGuard struct {
	cfg          LoopGuardConfig
	steps        int
	usage        provider.NormalizedUsage
	weightedUsed float64
	seen         map[string]int
	blockedCalls int
}

// NewLoopGuard 为单次 RunTurn 创建一个全新的护栏实例。
func NewLoopGuard(cfg LoopGuardConfig) *LoopGuard {
	return &LoopGuard{
		cfg:  cfg.withDefaults(),
		seen: make(map[string]int),
	}
}

// RecordStep 记录一次模型调用的步数和归一化 Token 账单。
func (g *LoopGuard) RecordStep(u provider.NormalizedUsage) {
	g.steps++
	g.usage = g.usage.Add(u)
	g.weightedUsed += u.WeightedUnits(g.cfg.Weights)
}

func (g *LoopGuard) stepLimited() bool { return g.steps >= g.cfg.MaxSteps }

// ShouldStop 判断是否达到步数上限或触及预算软阈值（预留 ReserveRatio 供无工具收尾使用）。
func (g *LoopGuard) ShouldStop() (bool, string) {
	if g.stepLimited() {
		return true, fmt.Sprintf("max steps reached (%d/%d)", g.steps, g.cfg.MaxSteps)
	}
	softLimit := g.cfg.MaxWeightedBudget * (1.0 - g.cfg.ReserveRatio)
	if !g.cfg.DisableBudgetStop && g.weightedUsed >= softLimit {
		return true, fmt.Sprintf("weighted token budget threshold reached (%.0f/%.0f, reserve %.0f%%)",
			g.weightedUsed, g.cfg.MaxWeightedBudget, g.cfg.ReserveRatio*100)
	}
	return false, ""
}

// Stats 返回当前累计护栏指标。
func (g *LoopGuard) Stats() GuardStats {
	limit := g.cfg.MaxWeightedBudget
	if g.cfg.DisableBudgetStop {
		limit = 0
	}
	return GuardStats{
		Steps:        g.steps,
		Usage:        g.usage,
		WeightedUsed: g.weightedUsed,
		BudgetLimit:  limit,
		BlockedCalls: g.blockedCalls,
	}
}

// PartitionCalls 将本轮模型发起的工具调用分流为「放行执行」与「重复拦截」两组。
// 关键不变量：被拦截的调用必须保留原 CallID 和 ToolName 合成错误回包，
// 否则下一轮请求缺失该 call_id 的结果会被上游 API 直接拒收（HTTP 400）。
func (g *LoopGuard) PartitionCalls(calls []provider.ToolCall) (allowed []provider.ToolCall, blocked []provider.ToolResult) {
	for _, call := range calls {
		fp := toolCallFingerprint(call.Name, call.Arguments)
		g.seen[fp]++
		if g.seen[fp] > g.cfg.MaxRepeatCalls {
			g.blockedCalls++
			blocked = append(blocked, provider.ToolResult{
				CallID:   call.ID,
				ToolName: call.Name,
				IsError:  true,
				Content:  `{"error":"repeated_call_blocked","retryable":false,"hint":"identical tool call was already executed multiple times; change parameters, try another approach, or answer with gathered facts"}`,
			})
			continue
		}
		allowed = append(allowed, call)
	}
	return allowed, blocked
}

// toolCallFingerprint 对 tool_name + 规范化后的 JSON 参数计算 SHA-256 指纹。
func toolCallFingerprint(name string, rawArgs json.RawMessage) string {
	canonical := canonicalizeJSON(rawArgs)
	h := sha256.New()
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write([]byte(canonical))
	return hex.EncodeToString(h.Sum(nil))
}

// canonicalizeJSON 将 JSON 对象的所有层级键按字典序排序并去除空白差异。
// 必须开启 UseNumber()：避免 Go 默认将大整数解码为 float64 导致精度丢失（如 64 位雪花 ID）。
// 若原始参数不是合法 JSON，则退化为去首尾空白的原文，交由后续 ExecuteParallel 返回参数错误。
func canonicalizeJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "{}"
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var val any
	if err := dec.Decode(&val); err != nil {
		return string(trimmed)
	}
	// 确保输入末尾没有夹带额外垃圾 token
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return string(trimmed)
	}

	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, val); err != nil {
		return string(trimmed)
	}
	return buf.String()
}

func writeCanonicalJSON(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := json.Marshal(k)
			if err != nil {
				return err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonicalJSON(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	case []any:
		buf.WriteByte('[')
		for i, elem := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	case json.Number:
		// 保持原始数字字面量精度，同时去掉不必要的空白
		buf.WriteString(strings.TrimSpace(x.String()))
		return nil
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
		return nil
	}
}
