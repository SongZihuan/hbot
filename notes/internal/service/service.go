// Package service stores and edits a bot's Markdown notes on disk.
package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrInvalidConfig indicates a notes Config failed validation.
var ErrInvalidConfig = errors.New("notes: invalid config")

// Config holds pure Go configuration for the notes service.
type Config struct {
	Dir string
}

// Validate checks required fields.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Dir) == "" {
		return fmt.Errorf("%w: notes dir is required", ErrInvalidConfig)
	}
	return nil
}

// Hit is one keyword search match.
type Hit struct {
	Name    string
	Score   int
	Content string
}

// SearchResult is a keyword search. EmptyQuery reports a blank query, which
// yields no hits and is distinct from a query that matched nothing.
type SearchResult struct {
	Hits       []Hit
	EmptyQuery bool
}

// Service reads and writes Markdown notes under a single directory.
type Service struct {
	dir string
}

// New opens the notes service, creating cfg.Dir with mode 0700 when missing.
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("notes: create dir: %w", err)
	}
	return &Service{dir: cfg.Dir}, nil
}

// Read returns the trimmed text of the named notes. A single name is returned
// as-is. Several names are joined as Markdown sections. Missing files are skipped.
func (s *Service) Read(name string, names []string) (string, error) {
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
		norm, path, err := s.resolvePath(raw)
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

// Write replaces a note and reports how many bytes were stored.
func (s *Service) Write(name, content string) (string, error) {
	norm, path, err := s.resolvePath(name)
	if err != nil {
		return "", err
	}
	if err := atomicWriteFile(path, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", norm, err)
	}
	return fmt.Sprintf("wrote %s (%d bytes)", norm, len(content)), nil
}

// Edit replaces the first exact occurrence of oldText.
func (s *Service) Edit(name, oldText, newText string) (string, error) {
	norm, path, err := s.resolvePath(name)
	if err != nil {
		return "", err
	}
	if oldText == "" {
		return "", errors.New("old_text is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", norm, err)
	}
	orig := string(data)
	if !strings.Contains(orig, oldText) {
		return "", fmt.Errorf("old_text not found in %s", norm)
	}
	updated := strings.Replace(orig, oldText, newText, 1)
	if err := atomicWriteFile(path, []byte(updated), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", norm, err)
	}
	return fmt.Sprintf("edited %s", norm), nil
}

// Append adds content to a note, creating the file when it is missing.
func (s *Service) Append(name, content string) (string, error) {
	norm, path, err := s.resolvePath(name)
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

// Search ranks notes by how many query terms appear in the name or body.
func (s *Service) Search(query string, limit int) (SearchResult, error) {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return SearchResult{EmptyQuery: true}, nil
	}
	if limit <= 0 {
		limit = 5
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return SearchResult{}, err
	}
	var hits []Hit
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		content := string(data)
		hay := strings.ToLower(e.Name() + "\n" + content)
		score := 0
		for _, term := range terms {
			if strings.Contains(hay, term) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, Hit{
				Name:    e.Name(),
				Score:   score,
				Content: strings.TrimSpace(content),
			})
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
	return SearchResult{Hits: hits}, nil
}

// List returns Markdown filenames in lexical order. The slice is nil when the directory has none.
func (s *Service) List() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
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

// Delete removes a note. A missing file is success.
func (s *Service) Delete(name string) (string, error) {
	norm, path, err := s.resolvePath(name)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("delete %s: %w", norm, err)
	}
	return fmt.Sprintf("deleted %s", norm), nil
}

func (s *Service) resolvePath(name string) (string, string, error) {
	cleaned := strings.TrimSpace(name)
	if cleaned == "" || strings.ContainsAny(cleaned, `/\`) || strings.Contains(cleaned, "..") {
		return "", "", fmt.Errorf("invalid note name %q", name)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".md") {
		cleaned += ".md"
	}
	full := filepath.Join(s.dir, cleaned)
	base := filepath.Clean(s.dir)
	if !strings.HasPrefix(full, base+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("note path escapes directory: %q", name)
	}
	return cleaned, full, nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
