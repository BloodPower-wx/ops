package web

import (
	"errors"
	"net/http"

	"jarops/internal/ops"
)

// writeNginxError 把 nginx 管理层的哨兵错误映射为 HTTP 状态码。
func writeNginxError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ops.ErrNginxDisabled):
		writeError(w, http.StatusNotFound, "未启用 nginx 管理")
	case errors.Is(err, ops.ErrNginxPath):
		writeError(w, http.StatusBadRequest, "配置文件路径不受支持")
	case errors.Is(err, ops.ErrNginxChanged):
		writeError(w, http.StatusPreconditionFailed, "配置文件已变化，请重新载入后再保存")
	case errors.Is(err, ops.ErrNginxContent):
		writeError(w, http.StatusUnprocessableEntity, "配置文件内容不受支持：超过 1 MiB 或不是 UTF-8 文本")
	case errors.Is(err, ops.ErrNginxNotTested), errors.Is(err, ops.ErrNginxStale):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ops.ErrNginxNotReady):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (h *handler) nginxStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		writeJSON(w, http.StatusOK, h.nginx.Refresh())
		return
	}
	writeJSON(w, http.StatusOK, h.nginx.Status())
}

func (h *handler) nginxFiles(w http.ResponseWriter, r *http.Request) {
	files, err := h.nginx.Files()
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (h *handler) nginxActiveFiles(w http.ResponseWriter, r *http.Request) {
	res, err := h.nginx.LoadedFiles()
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) nginxSearch(w http.ResponseWriter, r *http.Request) {
	res, err := h.nginx.SearchContent(r.URL.Query().Get("q"), 200)
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) nginxFile(w http.ResponseWriter, r *http.Request) {
	content, err := h.nginx.ReadFile(r.URL.Query().Get("path"))
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, content)
}

func (h *handler) saveNginxFile(w http.ResponseWriter, r *http.Request) {
	version := r.Header.Get("If-Match")
	if version == "" {
		writeError(w, http.StatusPreconditionRequired, "需要文件版本")
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 2<<20); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求")
		return
	}
	content, err := h.nginx.SaveFile(r.URL.Query().Get("path"), body.Content, version)
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, content)
}

func (h *handler) nginxHistory(w http.ResponseWriter, r *http.Request) {
	backups, err := h.nginx.History(r.URL.Query().Get("path"))
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": backups})
}

func (h *handler) nginxHistoryContent(w http.ResponseWriter, r *http.Request) {
	content, err := h.nginx.BackupContent(r.URL.Query().Get("path"), r.URL.Query().Get("id"))
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": content})
}

func (h *handler) restoreNginxBackup(w http.ResponseWriter, r *http.Request) {
	version := r.Header.Get("If-Match")
	if version == "" {
		writeError(w, http.StatusPreconditionRequired, "需要文件版本")
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求")
		return
	}
	content, err := h.nginx.RestoreBackup(r.URL.Query().Get("path"), body.ID, version)
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, content)
}

func (h *handler) nginxTest(w http.ResponseWriter, r *http.Request) {
	result, err := h.nginx.TestConfig()
	if err != nil {
		writeNginxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) nginxReload(w http.ResponseWriter, r *http.Request) {
	result, err := h.nginx.Reload()
	if err != nil {
		if errors.Is(err, ops.ErrNginxDisabled) || errors.Is(err, ops.ErrNginxNotReady) ||
			errors.Is(err, ops.ErrNginxNotTested) || errors.Is(err, ops.ErrNginxStale) {
			writeNginxError(w, err)
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "output": result.Output})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) nginxRestart(w http.ResponseWriter, r *http.Request) {
	result, err := h.nginx.Restart()
	if err != nil {
		if errors.Is(err, ops.ErrNginxDisabled) || errors.Is(err, ops.ErrNginxNotReady) ||
			errors.Is(err, ops.ErrNginxNotTested) || errors.Is(err, ops.ErrNginxStale) {
			writeNginxError(w, err)
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "output": result.Output})
		return
	}
	writeJSON(w, http.StatusOK, result)
}
