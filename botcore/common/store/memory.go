package store

// MemoryHit 描述一次关键词记忆检索命中项。
type MemoryHit struct {
	// Name 是命中的记忆文件名。
	Name string `json:"name"`
	// Score 是命中的关键词计数得分。
	Score int `json:"score"`
	// Content 是去除首尾空白后的记忆正文。
	Content string `json:"content"`
}

// MemoryEditInput 描述一次记忆片段精确替换输入。
type MemoryEditInput struct {
	// Name 是目标记忆文件名。
	Name string `json:"name"`
	// OldText 是待替换的原始精确文本。
	OldText string `json:"old_text"`
	// NewText 是替换后的新文本。
	NewText string `json:"new_text"`
}
