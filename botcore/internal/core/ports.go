package core

import (
	"context"

	"github.com/SongZihuan/hbot/contract"
)

// MCPHub defines the capability and event port consumed by core.Engine.
type MCPHub interface {
	Start(ctx context.Context) error
	ListTools() []contract.ToolSpec
	CallTool(ctx context.Context, qualifiedName string, args []byte) (contract.ToolResult, error)
	Events() <-chan IncomingEvent
	Close() error
}
