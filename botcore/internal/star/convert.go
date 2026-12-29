package star

import (
	"encoding/json"
	"fmt"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	"go.starlark.net/starlark"
)

// stateToDict 把 [engine.StateView] 转成只读 Starlark 字典。
func stateToDict(s engine.StateView) *starlark.Dict {
	d := starlark.NewDict(8)
	unread := make([]starlark.Value, 0, len(s.UnreadIDs))
	for _, id := range s.UnreadIDs {
		unread = append(unread, starlark.MakeInt64(id))
	}
	thinks := make([]starlark.Value, 0, len(s.ActiveThinks))
	for _, th := range s.ActiveThinks {
		td := starlark.NewDict(2)
		_ = td.SetKey(starlark.String("id"), starlark.MakeUint64(th.ID))
		_ = td.SetKey(starlark.String("model"), starlark.String(th.Model))
		thinks = append(thinks, td)
	}
	_ = d.SetKey(starlark.String("now"), starlark.String(s.Now))
	_ = d.SetKey(starlark.String("bot_id"), starlark.String(s.BotID))
	_ = d.SetKey(starlark.String("thinking"), starlark.Bool(s.Thinking))
	_ = d.SetKey(starlark.String("active_thinks"), starlark.NewList(thinks))
	_ = d.SetKey(starlark.String("active_actions"), starlark.MakeInt(s.ActiveActions))
	_ = d.SetKey(starlark.String("unread_ids"), starlark.NewList(unread))
	_ = d.SetKey(starlark.String("pending_count"), starlark.MakeInt(s.PendingCount))
	_ = d.SetKey(starlark.String("gate_rejects"), starlark.MakeInt(s.GateRejects))
	d.Freeze()
	return d
}

// eventToDict 把 [engine.Event] 转成只读 Starlark 字典。
func eventToDict(e engine.Event) *starlark.Dict {
	d := starlark.NewDict(15)
	calls := make([]starlark.Value, 0, len(e.ToolCalls))
	for _, tc := range e.ToolCalls {
		cd := starlark.NewDict(3)
		_ = cd.SetKey(starlark.String("id"), starlark.String(tc.ID))
		_ = cd.SetKey(starlark.String("name"), starlark.String(tc.Name))
		_ = cd.SetKey(starlark.String("arguments"), starlark.String(string(tc.Arguments)))
		calls = append(calls, cd)
	}
	name, text := e.Name, e.Text
	if name == "" {
		name = e.Obs.EventName
	}
	if text == "" {
		text = e.Obs.Text
	}
	var raw string
	if len(e.Obs.RawData) > 0 {
		raw = string(e.Obs.RawData)
	}
	_ = d.SetKey(starlark.String("kind"), starlark.String(string(e.Kind)))
	_ = d.SetKey(starlark.String("inbox_id"), starlark.MakeInt64(e.InboxID))
	_ = d.SetKey(starlark.String("endpoint"), starlark.String(e.Obs.EndpointID))
	_ = d.SetKey(starlark.String("name"), starlark.String(name))
	_ = d.SetKey(starlark.String("text"), starlark.String(text))
	_ = d.SetKey(starlark.String("raw"), starlark.String(raw))
	_ = d.SetKey(starlark.String("think_id"), starlark.MakeUint64(e.ThinkID))
	_ = d.SetKey(starlark.String("model"), starlark.String(e.Model))
	_ = d.SetKey(starlark.String("thought"), starlark.String(e.Thought))
	_ = d.SetKey(starlark.String("tool_calls"), starlark.NewList(calls))
	_ = d.SetKey(starlark.String("call_id"), starlark.String(e.CallID))
	_ = d.SetKey(starlark.String("tool_name"), starlark.String(e.ToolName))
	_ = d.SetKey(starlark.String("result"), starlark.String(e.Result.Content))
	_ = d.SetKey(starlark.String("is_error"), starlark.Bool(e.Result.IsError))
	_ = d.SetKey(starlark.String("err"), starlark.String(e.Err))
	d.Freeze()
	return d
}

// decodeDirectives 把脚本返回值解析为 [engine.Directive] 切片。
//
// 返回值：
//   - val 为 None：返回 nil, nil。
//   - val 为字典列表：按序解码并返回指令切片。
//   - 其他类型或字段缺失：返回 [ErrInvalidScript]。
func decodeDirectives(val starlark.Value) ([]engine.Directive, error) {
	if val == starlark.None {
		return nil, nil
	}
	list, ok := val.(*starlark.List)
	if !ok {
		return nil, fmt.Errorf("%w: on_event must return list or None, got %s", ErrInvalidScript, val.Type())
	}
	out := make([]engine.Directive, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		d, err := decodeOneDirective(list.Index(i), i)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// decodeOneDirective 把单个 Starlark 字典解析为 [engine.Directive]。
func decodeOneDirective(val starlark.Value, idx int) (engine.Directive, error) {
	dict, ok := val.(*starlark.Dict)
	if !ok {
		return engine.Directive{}, fmt.Errorf("%w: directive[%d] must be dict, got %s", ErrInvalidScript, idx, val.Type())
	}
	kind := dictString(dict, "kind")
	if kind == "" {
		return engine.Directive{}, fmt.Errorf("%w: directive[%d] missing kind", ErrInvalidScript, idx)
	}
	dir := engine.Directive{
		Kind:      engine.DirectiveKind(kind),
		Model:     dictString(dict, "model"),
		ThinkID:   dictUint64(dict, "think_id"),
		Toolset:   dictString(dict, "toolset"),
		CallID:    dictString(dict, "call_id"),
		Tool:      dictString(dict, "tool"),
		Text:      dictString(dict, "text"),
		EventName: dictString(dict, "event_name"),
		InboxIDs:  dictInt64s(dict, "inbox_ids"),
	}
	if rawArgs := dictString(dict, "args"); rawArgs != "" {
		dir.Args = json.RawMessage(rawArgs)
	}
	return dir, nil
}

// dictString 读取字典中的字符串键，缺失或非字符串时返回空串。
func dictString(d *starlark.Dict, key string) string {
	v, found, err := d.Get(starlark.String(key))
	if err != nil || !found {
		return ""
	}
	if s, ok := v.(starlark.String); ok {
		return string(s)
	}
	return ""
}

// dictUint64 读取字典中的非负整数键，缺失、非法或为负时返回 0。
func dictUint64(d *starlark.Dict, key string) uint64 {
	v, found, err := d.Get(starlark.String(key))
	if err != nil || !found {
		return 0
	}
	if iv, ok := v.(starlark.Int); ok {
		if n, ok := iv.Uint64(); ok {
			return n
		}
	}
	return 0
}

// dictInt64s 读取字典中的整数列表键，供 ack 指令使用。
func dictInt64s(d *starlark.Dict, key string) []int64 {
	v, found, err := d.Get(starlark.String(key))
	if err != nil || !found {
		return nil
	}
	list, ok := v.(*starlark.List)
	if !ok {
		return nil
	}
	out := make([]int64, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		if iv, ok := list.Index(i).(starlark.Int); ok {
			if n, ok := iv.Int64(); ok {
				out = append(out, n)
			}
		}
	}
	return out
}
