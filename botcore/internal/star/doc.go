// Package star 提供基于 Starlark 的确定性编排策略沙箱。
//
// 本包依赖 Go 标准库、go.starlark.net 与 [engine]，不依赖其他外部适配器包或 contract。
// [Runtime] 实现 [engine.Program] 端口，编排脚本必须导出入口函数 on_event(state, event)，
// 接收只读 [engine.StateView] 与 [engine.Event] 转换得到的冻结字典，
// 返回一组结构化 [engine.Directive] 供 [engine.Engine] 执行。
//
// 安全与确定性约束：
//   - 所有脚本加载后都会调用 globals.Freeze()，防止运行期污染全局状态。
//   - 每次编译与 [Runtime.Decide] 都会施加步数上限，超限返回 [ErrExecFailed]。
//   - 语法错误、缺少 on_event 入口或返回值格式非法时返回 [ErrInvalidScript]。
//
// 未指定脚本时默认加载 [DefaultSource]，提供基础 O/T/A 屏障、休眠门禁与动作超时取消。
// 可在运行期先通过 [Validate] 做无副作用校验，再调用 [Runtime.Update] 原子热替换。
//
// 推荐阅读顺序：
//   - doc.go：包职责、安全约束与阅读顺序
//   - star.go：[DefaultSource]、[Runtime] 编译、热替换与 [Runtime.Decide]
//   - convert.go：Starlark 冻结字典构造与 [engine.Directive] 解码
//   - tools.go：[Toolset] 编排程序读写与热替换工具集
package star
