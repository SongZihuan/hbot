package botcore

import (
	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// llmMessageToStore 把 [llmcontract.Message] 逐字段转换为 [storecontract.TimelineMessage]。
func llmMessageToStore(msg llmcontract.Message) storecontract.TimelineMessage {
	out := storecontract.TimelineMessage{
		ID:        msg.ID,
		Role:      string(msg.Role),
		Content:   msg.Content,
		CreatedAt: msg.CreatedAt,
	}
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]storecontract.TimelineToolCall, len(msg.ToolCalls))
		for i, tc := range msg.ToolCalls {
			out.ToolCalls[i] = storecontract.TimelineToolCall{
				ID:        tc.ID,
				Name:      tc.Name,
				Arguments: tc.Arguments,
			}
		}
	}
	if msg.ToolResult != nil {
		out.ToolResult = &storecontract.TimelineToolResult{
			ToolCallID: msg.ToolResult.ToolCallID,
			Name:       msg.ToolResult.Name,
			Content:    msg.ToolResult.Content,
			IsError:    msg.ToolResult.IsError,
		}
	}
	return out
}

// storeMessageToLLM 把 [storecontract.TimelineMessage] 逐字段转换为 [llmcontract.Message]。
func storeMessageToLLM(msg storecontract.TimelineMessage) llmcontract.Message {
	out := llmcontract.Message{
		ID:        msg.ID,
		Role:      llmcontract.Role(msg.Role),
		Content:   msg.Content,
		CreatedAt: msg.CreatedAt,
	}
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]llmcontract.ToolCall, len(msg.ToolCalls))
		for i, tc := range msg.ToolCalls {
			out.ToolCalls[i] = llmcontract.ToolCall{
				ID:        tc.ID,
				Name:      tc.Name,
				Arguments: tc.Arguments,
			}
		}
	}
	if msg.ToolResult != nil {
		out.ToolResult = &llmcontract.ToolResult{
			ToolCallID: msg.ToolResult.ToolCallID,
			Name:       msg.ToolResult.Name,
			Content:    msg.ToolResult.Content,
			IsError:    msg.ToolResult.IsError,
		}
	}
	return out
}

// storeMessagesToLLM 把一批 [storecontract.TimelineMessage] 逐字段转换为 [llmcontract.Message] 切片。
func storeMessagesToLLM(msgs []storecontract.TimelineMessage) []llmcontract.Message {
	if msgs == nil {
		return nil
	}
	out := make([]llmcontract.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = storeMessageToLLM(msg)
	}
	return out
}
