package core

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/SongZihuan/hbot/contract"
)

// CapabilityRegistry maintains a thread-safe mapping of qualified tool names
// ("<endpointID>__<toolName>") to their endpoint bindings.
type CapabilityRegistry struct {
	mu       sync.RWMutex
	byName   map[string]ToolBinding
	byServer map[string][]string
}

// NewCapabilityRegistry creates an empty CapabilityRegistry.
func NewCapabilityRegistry() *CapabilityRegistry {
	return &CapabilityRegistry{
		byName:   make(map[string]ToolBinding),
		byServer: make(map[string][]string),
	}
}

// QualifyToolName builds a deterministic model-safe tool name combining endpointID and toolName.
func QualifyToolName(endpointID, toolName string) string {
	ep := sanitizeIdentifier(endpointID)
	tl := sanitizeIdentifier(toolName)
	return ep + "__" + tl
}

func sanitizeIdentifier(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

// ReplaceEndpointTools atomically replaces all registered tools belonging to endpointID.
func (r *CapabilityRegistry) ReplaceEndpointTools(endpointID string, specs []contract.ToolSpec) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, oldName := range r.byServer[endpointID] {
		delete(r.byName, oldName)
	}
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		qname := QualifyToolName(endpointID, spec.Name)
		qspec := spec
		qspec.Name = qname
		r.byName[qname] = ToolBinding{
			QualifiedName: qname,
			EndpointID:    endpointID,
			OriginalName:  spec.Name,
			Spec:          qspec,
		}
		names = append(names, qname)
	}
	r.byServer[endpointID] = names
}

// RemoveEndpoint removes all tools registered for endpointID.
func (r *CapabilityRegistry) RemoveEndpoint(endpointID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, oldName := range r.byServer[endpointID] {
		delete(r.byName, oldName)
	}
	delete(r.byServer, endpointID)
}

// Resolve looks up a tool binding by its qualified name.
func (r *CapabilityRegistry) Resolve(qualifiedName string) (ToolBinding, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.byName[qualifiedName]
	if !ok {
		return ToolBinding{}, fmt.Errorf("%w: %s", ErrToolNotFound, qualifiedName)
	}
	return b, nil
}

// ToolSpecs returns all registered tool specs sorted deterministically by qualified name.
func (r *CapabilityRegistry) ToolSpecs() []contract.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]contract.ToolSpec, 0, len(r.byName))
	for _, b := range r.byName {
		out = append(out, b.Spec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}
