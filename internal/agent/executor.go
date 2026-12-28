package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/panzhenyu12/pagent/internal/provider"
	"github.com/panzhenyu12/pagent/internal/tool"
)

// DefaultToolTimeout 是单个工具调用的默认超时时间。
const DefaultToolTimeout = 30 * time.Second

// toolErrorPayload 统一封装所有工具侧异常，确保模型能看懂错误类型、是否可重试以及修复建议。
type toolErrorPayload struct {
	Error     string `json:"error"`
	Message   string `json:"message,omitempty"`
	Retryable bool   `json:"retryable"`
	Hint      string `json:"hint,omitempty"`
}

func formatToolError(code, msg string, retryable bool, hint string) string {
	b, err := json.Marshal(toolErrorPayload{
		Error:     code,
		Message:   msg,
		Retryable: retryable,
		Hint:      hint,
	})
	if err != nil {
		return fmt.Sprintf(`{"error":%q,"retryable":%t}`, code, retryable)
	}
	return string(b)
}

// ExecuteParallel 并发执行一组已放行的工具调用。
// 核心工程设计：
//  1. 无锁并发：预先按 len(calls) 分配结果切片，每个 goroutine 只写自己独占的 results[i]，零锁竞争且天然保序；
//  2. 强配对铁律：无论工具不存在、入参非法、超时还是 panic，必定返回与输入等长且 CallID 一一对应的 ToolResult；
//  3. 三重兜底：注册表存在性 + json.Valid 入参校验 + 独立 context.WithTimeout + defer recover() 防崩溃。
func ExecuteParallel(ctx context.Context, reg *tool.Registry, calls []provider.ToolCall, timeout time.Duration) []provider.ToolResult {
	return executeParallel(ctx, reg, calls, timeout, nil, nil)
}

func executeParallel(ctx context.Context, reg *tool.Registry, calls []provider.ToolCall, timeout time.Duration, post func(context.Context, provider.ToolResult) provider.ToolResult, progress func(provider.ToolResult)) []provider.ToolResult {
	if len(calls) == 0 {
		return nil
	}
	if timeout <= 0 {
		timeout = DefaultToolTimeout
	}

	results := make([]provider.ToolResult, len(calls))
	finished := make(chan int, len(calls))

	for i, call := range calls {
		go func(idx int, tc provider.ToolCall) {
			defer func() { finished <- idx }()
			results[idx] = executeOne(ctx, reg, tc, timeout)
			if post != nil {
				results[idx] = post(ctx, results[idx])
			}
		}(i, call)
	}

	// Serialize notifications on the caller while workers keep running.
	for range calls {
		idx := <-finished
		if progress != nil && len(calls) > 1 {
			progress(results[idx])
		}
	}
	return results
}

func executeOne(ctx context.Context, reg *tool.Registry, tc provider.ToolCall, timeout time.Duration) (res provider.ToolResult) {
	res = provider.ToolResult{
		CallID:   tc.ID,
		ToolName: tc.Name,
	}

	// 兜底 1：捕获工具内部的任意 panic，防止整条 Agent 进程崩溃或破坏 CallID 配对。
	defer func() {
		if r := recover(); r != nil {
			res.IsError = true
			res.Content = formatToolError(
				"panic",
				fmt.Sprintf("%v", r),
				false,
				"tool panicked unexpectedly; try a different tool or report the issue",
			)
		}
	}()

	// 兜底 2：校验工具是否存在。
	if reg == nil {
		res.IsError = true
		res.Content = formatToolError("unknown_tool", "tool registry is nil", false, "no tools are registered")
		return res
	}
	def, ok := reg.Get(tc.Name)
	if !ok {
		res.IsError = true
		res.Content = formatToolError(
			"unknown_tool",
			fmt.Sprintf("tool %q is not registered", tc.Name),
			false,
			"use only tools declared in the tool list",
		)
		return res
	}

	// 兜底 3：校验入参是否为合法 JSON（空入参规范化为 "{}" 以兼容无参工具）。
	args := bytes.TrimSpace(tc.Arguments)
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	} else if !json.Valid(args) {
		res.IsError = true
		res.Content = formatToolError(
			"invalid_arguments",
			"arguments must be valid JSON",
			true,
			"fix the JSON syntax according to the tool input_schema and retry",
		)
		return res
	}

	// 独立超时控制：单个慢工具不会拖死其他并行工具。
	toolCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var out string
	var attachments []provider.Attachment
	var err error
	if def.RichHandler != nil {
		out, attachments, err = def.RichHandler(toolCtx, args)
	} else {
		out, err = def.Handler(toolCtx, args)
	}
	if err != nil {
		res.IsError = true
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(toolCtx.Err(), context.DeadlineExceeded) {
			res.Content = formatToolError(
				"timeout",
				fmt.Sprintf("tool %q exceeded %s timeout", tc.Name, timeout),
				true,
				"narrow directory scope, reduce output size, or split the command and retry",
			)
			return res
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			res.Content = formatToolError("canceled", "execution canceled", false, "")
			return res
		}
		res.Content = formatToolError(
			"tool_error",
			err.Error(),
			true,
			"inspect the error message and adjust arguments before retrying",
		)
		return res
	}

	res.Content = out
	res.Attachments = attachments
	return res
}

// MergeResultsInOrder 将「已执行结果」与「LoopGuard 拦截结果」按模型原始 ToolCalls 顺序重新拼齐。
// 保证返回的 []ToolResult 与 original 长度一致且每个 CallID 精确配对。
func MergeResultsInOrder(original []provider.ToolCall, executed, blocked []provider.ToolResult) []provider.ToolResult {
	byID := make(map[string]provider.ToolResult, len(executed)+len(blocked))
	for _, r := range executed {
		byID[r.CallID] = r
	}
	for _, r := range blocked {
		byID[r.CallID] = r
	}

	merged := make([]provider.ToolResult, len(original))
	for i, tc := range original {
		if r, ok := byID[tc.ID]; ok {
			merged[i] = r
		} else {
			// 理论上不会触发，作为最后一道配对保险防止上游 400
			merged[i] = provider.ToolResult{
				CallID:   tc.ID,
				ToolName: tc.Name,
				IsError:  true,
				Content:  formatToolError("missing_result", "no execution result recorded", false, ""),
			}
		}
	}
	return merged
}
