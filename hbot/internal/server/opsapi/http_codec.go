package opsapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const (
	// maxJSONBodyBytes 限制普通 JSON 与 Bot YAML 请求体大小，防止异常载荷耗尽内存。
	maxJSONBodyBytes = 256 << 10
	// maxBundleBodyBytes 限制上传轻状态包归档的大小上限（256 MiB）。
	maxBundleBodyBytes = 256 << 20
)

// decodeJSON 从请求体按 [maxJSONBodyBytes] 上限读取并解码 JSON 到 out。
func decodeJSON(r *http.Request, out any) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONBodyBytes))
	if err := dec.Decode(out); err != nil {
		return err
	}
	return nil
}

// decodeJSONOptional 在请求体非空时按 JSON 解码到 out；空体时直接返回 nil。
func decodeJSONOptional(r *http.Request, out any) error {
	if r.Body == nil {
		return nil
	}
	defer func() { _ = r.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return err
	}
	return json.Unmarshal(raw, out)
}

// writeJSON 以指定的 HTTP 状态码写出 JSON 响应体。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError 以统一错误 JSON 格式写出 HTTP 错误响应。
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
