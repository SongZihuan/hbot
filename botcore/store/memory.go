package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// ReadMemory 读取一篇或多篇记忆文档正文；缺失文件会被跳过。
func (s *Store) ReadMemory(_ context.Context, name string, names []string) (string, error) {
	all := make([]string, 0, len(names)+1)
	if strings.TrimSpace(name) != "" {
		all = append(all, name)
	}
	all = append(all, names...)
	if len(all) == 0 {
		return "", errors.New("name or names is required")
	}

	var sections []string
	for _, raw := range all {
		norm, path, err := s.resolveMemoryPath(raw)
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read %s: %w", norm, err)
		}
		body := strings.TrimSpace(string(data))
		if len(all) == 1 {
			sections = append(sections, body)
		} else {
			sections = append(sections, fmt.Sprintf("## %s\n%s", norm, body))
		}
	}
	return strings.Join(sections, "\n\n"), nil
}

// WriteMemory 创建或覆盖指定记忆文档并原子落盘。
func (s *Store) WriteMemory(_ context.Context, name, content string) (string, error) {
	s.memMu.Lock()
	defer s.memMu.Unlock()

	norm, path, err := s.resolveMemoryPath(name)
	if err != nil {
		return "", err
	}
	if err := atomicWriteFile(path, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", norm, err)
	}
	return fmt.Sprintf("wrote %s (%d bytes)", norm, len(content)), nil
}

// EditMemory 精确替换指定记忆文档中的首处匹配文本。
func (s *Store) EditMemory(_ context.Context, in storecontract.MemoryEditInput) (string, error) {
	s.memMu.Lock()
	defer s.memMu.Unlock()

	norm, path, err := s.resolveMemoryPath(in.Name)
	if err != nil {
		return "", err
	}
	if in.OldText == "" {
		return "", errors.New("old_text is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", norm, err)
	}
	orig := string(data)
	if !strings.Contains(orig, in.OldText) {
		return "", fmt.Errorf("old_text not found in %s", norm)
	}
	updated := strings.Replace(orig, in.OldText, in.NewText, 1)
	if err := atomicWriteFile(path, []byte(updated), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", norm, err)
	}
	return fmt.Sprintf("edited %s", norm), nil
}

// AppendMemory 向记忆文档末尾追加文本；文件不存在时会创建。
func (s *Store) AppendMemory(_ context.Context, name, content string) (string, error) {
	s.memMu.Lock()
	defer s.memMu.Unlock()

	norm, path, err := s.resolveMemoryPath(name)
	if err != nil {
		return "", err
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", norm, err)
	}
	var next string
	if len(existing) == 0 {
		next = content
	} else {
		next = strings.TrimRight(string(existing), "\n") + "\n\n" + content
	}
	if !strings.HasSuffix(next, "\n") {
		next += "\n"
	}
	if err := atomicWriteFile(path, []byte(next), 0o600); err != nil {
		return "", fmt.Errorf("append %s: %w", norm, err)
	}
	return fmt.Sprintf("appended to %s", norm), nil
}

// SearchMemory 按空格分词关键词检索记忆文档并按命中词数降序返回。
func (s *Store) SearchMemory(_ context.Context, query string, limit int) ([]storecontract.MemoryHit, error) {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return []storecontract.MemoryHit{}, nil
	}
	if limit <= 0 {
		limit = 5
	}
	entries, err := os.ReadDir(s.memDir)
	if err != nil {
		return nil, err
	}
	var hits []storecontract.MemoryHit
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		hit, ok := matchMemoryEntry(s.memDir, e.Name(), terms)
		if ok {
			hits = append(hits, hit)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Name < hits[j].Name
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// matchMemoryEntry 读取单个 Markdown 记忆文件并计算关键词命中得分。
func matchMemoryEntry(dir, name string, terms []string) (storecontract.MemoryHit, bool) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return storecontract.MemoryHit{}, false
	}
	content := string(data)
	hay := strings.ToLower(name + "\n" + content)
	score := 0
	for _, term := range terms {
		if strings.Contains(hay, term) {
			score++
		}
	}
	if score == 0 {
		return storecontract.MemoryHit{}, false
	}
	return storecontract.MemoryHit{Name: name, Score: score, Content: strings.TrimSpace(content)}, true
}

// ListMemory 按字典序返回记忆目录下全部 Markdown 文件名；无文件时返回 nil。
func (s *Store) ListMemory(_ context.Context) ([]string, error) {
	entries, err := os.ReadDir(s.memDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

// DeleteMemory 删除指定记忆文档；文件不存在时视为成功。
func (s *Store) DeleteMemory(_ context.Context, name string) (string, error) {
	s.memMu.Lock()
	defer s.memMu.Unlock()

	norm, path, err := s.resolveMemoryPath(name)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("delete %s: %w", norm, err)
	}
	return fmt.Sprintf("deleted %s", norm), nil
}

// resolveMemoryPath 规范化记忆文件名并防止路径穿越出 [Store.memDir]。
func (s *Store) resolveMemoryPath(name string) (string, string, error) {
	cleaned := strings.TrimSpace(name)
	if cleaned == "" || strings.ContainsAny(cleaned, `/\`) || strings.Contains(cleaned, "..") {
		return "", "", fmt.Errorf("invalid memory name %q", name)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".md") {
		cleaned += ".md"
	}
	full := filepath.Join(s.memDir, cleaned)
	base := filepath.Clean(s.memDir)
	if !strings.HasPrefix(full, base+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("memory path escapes directory: %q", name)
	}
	return cleaned, full, nil
}
