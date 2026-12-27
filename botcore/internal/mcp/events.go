package mcpclient

import (
	"context"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type eventListParams struct {
	mcp.ParamsBase
	contract.EventListParams
}

type eventListResult struct {
	mcp.ResultBase
	contract.EventListResult
}

type eventPollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}

type eventPollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

type eventSubscribeParams struct {
	mcp.ParamsBase
	contract.EventSubscribeParams
}

type eventSubscribeResult struct {
	mcp.ResultBase
	contract.EventSubscribeResult
}

type eventUnsubscribeParams struct {
	mcp.ParamsBase
	contract.EventUnsubscribeParams
}

type eventUnsubscribeResult struct {
	mcp.ResultBase
	contract.EventUnsubscribeResult
}

// RegisterEventsClient registers SEP-3415 custom methods on an MCP client.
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

// CallEventsList calls SEP-3415 events/list on the session.
func CallEventsList(ctx context.Context, cs *mcp.ClientSession, p contract.EventListParams) (contract.EventListResult, error) {
	res, err := mcp.CallCustomMethod[*eventListParams, *eventListResult](ctx, cs, contract.MethodEventsList, &eventListParams{EventListParams: p})
	if err != nil {
		return contract.EventListResult{}, err
	}
	return res.EventListResult, nil
}

// CallEventsPoll calls SEP-3415 events/poll on the session.
func CallEventsPoll(ctx context.Context, cs *mcp.ClientSession, p contract.EventPollParams) (contract.EventPollResult, error) {
	res, err := mcp.CallCustomMethod[*eventPollParams, *eventPollResult](ctx, cs, contract.MethodEventsPoll, &eventPollParams{EventPollParams: p})
	if err != nil {
		return contract.EventPollResult{}, err
	}
	return res.EventPollResult, nil
}

// CallEventsSubscribe calls SEP-3415 events/subscribe on the session.
func CallEventsSubscribe(ctx context.Context, cs *mcp.ClientSession, p contract.EventSubscribeParams) (contract.EventSubscribeResult, error) {
	res, err := mcp.CallCustomMethod[*eventSubscribeParams, *eventSubscribeResult](ctx, cs, contract.MethodEventsSubscribe, &eventSubscribeParams{EventSubscribeParams: p})
	if err != nil {
		return contract.EventSubscribeResult{}, err
	}
	return res.EventSubscribeResult, nil
}

// CallEventsUnsubscribe calls SEP-3415 events/unsubscribe on the session.
func CallEventsUnsubscribe(ctx context.Context, cs *mcp.ClientSession, p contract.EventUnsubscribeParams) (contract.EventUnsubscribeResult, error) {
	res, err := mcp.CallCustomMethod[*eventUnsubscribeParams, *eventUnsubscribeResult](ctx, cs, contract.MethodEventsUnsubscribe, &eventUnsubscribeParams{EventUnsubscribeParams: p})
	if err != nil {
		return contract.EventUnsubscribeResult{}, err
	}
	return res.EventUnsubscribeResult, nil
}
