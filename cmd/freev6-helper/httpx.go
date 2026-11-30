package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// requireMethod 统一「单方法守卫」：方法不匹配时写好 405 中文并返回 false。
// 只有全仓库一致的单方法守卫用它；settings 那种 GET/PUT 双方法的 handler
// 仍用 switch。错误形状集中在这里，避免 16 处各自漂移。
func requireMethod(writer http.ResponseWriter, request *http.Request, method string) bool {
	if request.Method == method {
		return true
	}
	writeJSON(writer, http.StatusMethodNotAllowed, map[string]string{"error": "不支持的请求方法"})
	return false
}

// readBodyLimited 读请求体并套 MaxBytesReader：超限回 413，读失败回 400。
// 需要保留原始字节的调用方（settings 的按字段合并）用它，而不是 readJSONBody。
func readBodyLimited(writer http.ResponseWriter, request *http.Request, limit int64) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, limit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(writer, http.StatusRequestEntityTooLarge, map[string]string{"error": "请求体过大"})
		} else {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "请求体读取失败"})
		}
		return nil, false
	}
	return body, true
}

// readJSONBody 读体 + 解码；任何失败都已在响应里写好，调用方直接 return。
func readJSONBody(writer http.ResponseWriter, request *http.Request, limit int64, dst any) bool {
	body, ok := readBodyLimited(writer, request, limit)
	if !ok {
		return false
	}
	if err := json.Unmarshal(body, dst); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
		return false
	}
	return true
}
