package mcpclient

import (
	"context"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// eventListParams 包装 SEP-3415 events/list 请求参数。
type eventListParams struct {
	mcp.ParamsBase
	contract.EventListParams
}

// eventListResult 包装 SEP-3415 events/list 响应。
type eventListResult struct {
	mcp.ResultBase
	contract.EventListResult
}

// eventPollParams 包装 SEP-3415 events/poll 请求参数。
type eventPollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}

// eventPollResult 包装 SEP-3415 events/poll 响应。
type eventPollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

// eventSubscribeParams 包装 SEP-3415 events/subscribe 请求参数。
type eventSubscribeParams struct {
	mcp.ParamsBase
	contract.EventSubscribeParams
}

// eventSubscribeResult 包装 SEP-3415 events/subscribe 响应。
type eventSubscribeResult struct {
	mcp.ResultBase
	contract.EventSubscribeResult
}

// eventUnsubscribeParams 包装 SEP-3415 events/unsubscribe 请求参数。
type eventUnsubscribeParams struct {
	mcp.ParamsBase
	contract.EventUnsubscribeParams
}

// eventUnsubscribeResult 包装 SEP-3415 events/unsubscribe 响应。
type eventUnsubscribeResult struct {
	mcp.ResultBase
	contract.EventUnsubscribeResult
}

// RegisterEventsClient 在 MCP 客户端上注册 SEP-3415 自定义方法。
func RegisterEventsClient(c *mcp.Client) error {
	if err := mcp.AddSendingCustomMethod[*eventListParams, *eventListResult](c, contract.MethodEventsList); err != nil {
		return err
	}
	if err := mcp.AddSendingCustomMethod[*eventPollParams, *eventPollResult](c, contract.MethodEventsPoll); err != nil {
		return err
	}
	if err := mcp.AddSendingCustomMethod[*eventSubscribeParams, *eventSubscribeResult](c, contract.MethodEventsSubscribe); err != nil {
		return err
	}
	return mcp.AddSendingCustomMethod[*eventUnsubscribeParams, *eventUnsubscribeResult](c, contract.MethodEventsUnsubscribe)
}

// CallEventsList 在会话上调用 SEP-3415 events/list。
func CallEventsList(ctx context.Context, cs *mcp.ClientSession, p contract.EventListParams) (contract.EventListResult, error) {
	res, err := mcp.CallCustomMethod[*eventListParams, *eventListResult](ctx, cs, contract.MethodEventsList, &eventListParams{EventListParams: p})
	if err != nil {
		return contract.EventListResult{}, err
	}
	return res.EventListResult, nil
}

// CallEventsPoll 在会话上调用 SEP-3415 events/poll。
func CallEventsPoll(ctx context.Context, cs *mcp.ClientSession, p contract.EventPollParams) (contract.EventPollResult, error) {
	res, err := mcp.CallCustomMethod[*eventPollParams, *eventPollResult](ctx, cs, contract.MethodEventsPoll, &eventPollParams{EventPollParams: p})
	if err != nil {
		return contract.EventPollResult{}, err
	}
	return res.EventPollResult, nil
}

// CallEventsSubscribe 在会话上调用 SEP-3415 events/subscribe。
func CallEventsSubscribe(ctx context.Context, cs *mcp.ClientSession, p contract.EventSubscribeParams) (contract.EventSubscribeResult, error) {
	res, err := mcp.CallCustomMethod[*eventSubscribeParams, *eventSubscribeResult](ctx, cs, contract.MethodEventsSubscribe, &eventSubscribeParams{EventSubscribeParams: p})
	if err != nil {
		return contract.EventSubscribeResult{}, err
	}
	return res.EventSubscribeResult, nil
}

// CallEventsUnsubscribe 在会话上调用 SEP-3415 events/unsubscribe。
func CallEventsUnsubscribe(ctx context.Context, cs *mcp.ClientSession, p contract.EventUnsubscribeParams) (contract.EventUnsubscribeResult, error) {
	res, err := mcp.CallCustomMethod[*eventUnsubscribeParams, *eventUnsubscribeResult](ctx, cs, contract.MethodEventsUnsubscribe, &eventUnsubscribeParams{EventUnsubscribeParams: p})
	if err != nil {
		return contract.EventUnsubscribeResult{}, err
	}
	return res.EventUnsubscribeResult, nil
}
