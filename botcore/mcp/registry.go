package mcpclient

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
)

// CapabilityRegistry 维护限定工具名到端点绑定的线程安全映射。
//
// 限定名格式为 "<endpointID>__<toolName>"，由 [QualifyToolName] 生成。
type CapabilityRegistry struct {
	mu       sync.RWMutex
	byName   map[string]ToolBinding
	byServer map[string][]string
}

// NewCapabilityRegistry 创建空的 [CapabilityRegistry]。
func NewCapabilityRegistry() *CapabilityRegistry {
	return &CapabilityRegistry{
		byName:   make(map[string]ToolBinding),
		byServer: make(map[string][]string),
	}
}

// QualifyToolName 用 endpointID 与 toolName 生成对模型安全的确定性工具名。
func QualifyToolName(endpointID, toolName string) string {
	ep := sanitizeIdentifier(endpointID)
	tl := sanitizeIdentifier(toolName)
	return ep + "__" + tl
}

// sanitizeIdentifier 把端点或工具名中的非法字符替换为下划线，保证限定名稳定。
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

// ReplaceEndpointTools 原子替换属于 endpointID 的全部已注册工具。
func (r *CapabilityRegistry) ReplaceEndpointTools(endpointID string, specs []mcpcontract.ToolSpec) {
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

// RemoveEndpoint 移除 endpointID 下的全部已注册工具。
func (r *CapabilityRegistry) RemoveEndpoint(endpointID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, oldName := range r.byServer[endpointID] {
		delete(r.byName, oldName)
	}
	delete(r.byServer, endpointID)
}

// Resolve 按限定名查找工具绑定。
func (r *CapabilityRegistry) Resolve(qualifiedName string) (ToolBinding, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.byName[qualifiedName]
	if !ok {
		return ToolBinding{}, fmt.Errorf("%w: %s", mcpcontract.ErrToolNotFound, qualifiedName)
	}
	return b, nil
}

// ToolSpecs 返回全部已注册工具，并按限定名确定性排序。
func (r *CapabilityRegistry) ToolSpecs() []mcpcontract.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]mcpcontract.ToolSpec, 0, len(r.byName))
	for _, b := range r.byName {
		out = append(out, b.Spec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}
