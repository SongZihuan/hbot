// Package workboard is the facade for the task-card service and its MCP server.
package workboard

import (
	"github.com/SongZihuan/hbot/workboard/internal/mcp"
	"github.com/SongZihuan/hbot/workboard/internal/service"
)

// Service persists workboard task cards.
type Service = service.Service

// Config configures the workboard service.
type Config = service.Config

// WorkItem is one tracked task.
type WorkItem = service.WorkItem

// Server is the embedded workboard MCP server.
type Server = mcp.Server

// ErrInvalidConfig indicates a workboard Config failed validation.
var ErrInvalidConfig = service.ErrInvalidConfig

// NewService opens the workboard service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewServer adapts svc as an embedded MCP server.
func NewServer(svc *Service) (*Server, error) {
	if svc == nil {
		return mcp.New(nil)
	}
	return mcp.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

func (a providerAdapter) Create(in mcp.CreateInput) (mcp.Item, error) {
	item, err := a.svc.Create(service.CreateInput{
		ID:           in.ID,
		Title:        in.Title,
		Status:       in.Status,
		WaitingFor:   in.WaitingFor,
		NotifyTarget: in.NotifyTarget,
		Notes:        in.Notes,
	})
	return toItem(item), err
}

func (a providerAdapter) Update(in mcp.UpdateInput) (mcp.Item, error) {
	item, err := a.svc.Update(service.UpdateInput{
		ID:           in.ID,
		Title:        in.Title,
		Status:       in.Status,
		WaitingFor:   in.WaitingFor,
		NotifyTarget: in.NotifyTarget,
		Notes:        in.Notes,
	})
	return toItem(item), err
}

func (a providerAdapter) Complete(id, notes string) (mcp.Item, error) {
	item, err := a.svc.Complete(id, notes)
	return toItem(item), err
}

func (a providerAdapter) List(status string) ([]mcp.Item, error) {
	items, err := a.svc.List(status)
	if err != nil || items == nil {
		return nil, err
	}
	out := make([]mcp.Item, len(items))
	for i, item := range items {
		out[i] = toItem(item)
	}
	return out, nil
}

func toItem(item service.WorkItem) mcp.Item {
	return mcp.Item{
		ID:           item.ID,
		Title:        item.Title,
		Status:       item.Status,
		WaitingFor:   item.WaitingFor,
		NotifyTarget: item.NotifyTarget,
		Notes:        item.Notes,
		CreatedAt:    item.CreatedAt,
		UpdatedAt:    item.UpdatedAt,
	}
}
