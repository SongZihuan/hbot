// Package notes is the facade for the Markdown notes service and its MCP server.
package notes

import (
	"github.com/SongZihuan/hbot/notes/internal/mcp"
	"github.com/SongZihuan/hbot/notes/internal/service"
)

// Service reads and writes Markdown notes.
type Service = service.Service

// Config configures the notes service.
type Config = service.Config

// Server is the embedded notes MCP server.
type Server = mcp.Server

// ErrInvalidConfig indicates a notes Config failed validation.
var ErrInvalidConfig = service.ErrInvalidConfig

// NewService opens the notes service.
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

func (a providerAdapter) Read(name string, names []string) (string, error) {
	return a.svc.Read(name, names)
}

func (a providerAdapter) Write(name, content string) (string, error) {
	return a.svc.Write(name, content)
}

func (a providerAdapter) Edit(name, oldText, newText string) (string, error) {
	return a.svc.Edit(name, oldText, newText)
}

func (a providerAdapter) Append(name, content string) (string, error) {
	return a.svc.Append(name, content)
}

func (a providerAdapter) Search(query string, limit int) ([]mcp.Hit, error) {
	res, err := a.svc.Search(query, limit)
	if err != nil {
		return nil, err
	}
	if res.EmptyQuery {
		return []mcp.Hit{}, nil
	}
	if res.Hits == nil {
		return nil, nil
	}
	out := make([]mcp.Hit, len(res.Hits))
	for i, hit := range res.Hits {
		out[i] = mcp.Hit{Name: hit.Name, Score: hit.Score, Content: hit.Content}
	}
	return out, nil
}

func (a providerAdapter) List() ([]string, error) { return a.svc.List() }

func (a providerAdapter) Delete(name string) (string, error) { return a.svc.Delete(name) }
