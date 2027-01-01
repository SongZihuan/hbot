package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

// runForegroundOnly 在禁止转后台（bg == 0）时异步启动工具并等待完成、超时或突发思考取消。
//
// 触发突发思考或前台超时后仅发送取消信号而不等待协程退出，保证不响应取消的工具也不会卡住主循环；
// 被取消协程之后迟到的返回写入缓冲通道后被丢弃，不会重复写入结果或影响后续工具。
func (m *jobManager) runForegroundOnly(ctx context.Context, resolved resolvedToolCall, in toolExecInput) execOutcome {
	callCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan llmcontract.ToolResult, 1)
	go func() {
		res, err := in.toolset.Call(callCtx, resolved.call)
		doneCh <- normalizeToolResult(resolved.call, res, err)
	}()

	timer := time.NewTimer(resolved.fg)
	defer timer.Stop()
	select {
	case res := <-doneCh:
		cancel()
		return execOutcome{result: res, urgent: hasUrgentSignal(in.urgentCh)}
	case <-ctx.Done():
		if res, ok := tryReadResult(doneCh); ok {
			cancel()
			return execOutcome{result: res}
		}
		cancel()
		return execOutcome{result: toolErrResult(resolved.call, "工具调用因引擎退出已取消，副作用不确定。")}
	case <-in.urgentCh:
		if res, ok := tryReadResult(doneCh); ok {
			cancel()
			return execOutcome{result: res, urgent: true}
		}
		cancel()
		return execOutcome{
			result: toolErrResult(resolved.call, "因收到新事件触发突发思考，任务不支持转后台已取消，副作用不确定。"),
			urgent: true,
		}
	case <-timer.C:
		if res, ok := tryReadResult(doneCh); ok {
			cancel()
			return execOutcome{result: res, urgent: hasUrgentSignal(in.urgentCh)}
		}
		cancel()
		return execOutcome{
			result: toolErrResult(resolved.call, fmt.Sprintf("工具执行前台超时（%s），已取消，副作用不确定。", resolved.fg)),
			urgent: hasUrgentSignal(in.urgentCh),
		}
	}
}

// tryReadResult 非阻塞读取已完成的工具结果，用于在取消或超时竞态下优先保留真实返回值。
func tryReadResult(doneCh <-chan llmcontract.ToolResult) (llmcontract.ToolResult, bool) {
	select {
	case res := <-doneCh:
		return res, true
	default:
		return llmcontract.ToolResult{}, false
	}
}

// promoteErrResult 构造转后台失败时的配对错误结果，并明确标注「副作用不确定」。
func promoteErrResult(in jobStartInput, err error, maxJobs int) llmcontract.ToolResult {
	if in.reason == promoteUrgent {
		if errors.Is(err, errJobLimitExceeded) {
			return toolErrResult(in.call, fmt.Sprintf("因收到新事件触发突发思考，但并发后台任务已达上限（%d），无法转后台，已取消，副作用不确定。", maxJobs))
		}
		return toolErrResult(in.call, fmt.Sprintf("因收到新事件触发突发思考，转后台失败（%v），已取消，副作用不确定。", err))
	}
	if errors.Is(err, errJobLimitExceeded) {
		return toolErrResult(in.call, fmt.Sprintf("工具执行前台超时（%s），但并发后台任务已达上限（%d），已取消，副作用不确定。", in.fg, maxJobs))
	}
	return toolErrResult(in.call, fmt.Sprintf("工具执行前台超时（%s），转后台失败（%v），已取消，副作用不确定。", in.fg, err))
}

// hasUrgentSignal 非阻塞检测突发思考广播通道是否已触发；通道为 nil 时返回 false。
func hasUrgentSignal(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// skippedToolResult 构造突发思考打断同一步后尚未执行工具的配对结果。
func skippedToolResult(call llmcontract.ToolCall) llmcontract.ToolResult {
	return toolErrResult(call, "因收到新事件触发突发思考，本工具调用尚未执行已跳过；未产生副作用。处理完新事件后如需执行可重新发起。")
}

// toolSpecByName 返回工具集中名为 name 的工具定义；未找到时返回零值定义。
func toolSpecByName(ts Toolset, name string) llmcontract.ToolSpec {
	for _, spec := range ts.ListTools() {
		if spec.Name == name {
			return spec
		}
	}
	return llmcontract.ToolSpec{}
}
