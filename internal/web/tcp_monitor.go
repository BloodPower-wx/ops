package web

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"jarops/internal/ops"
)

func registerTCPMonitorRoutes(mux *http.ServeMux, requireSession func(http.Handler) http.Handler, monitor *ops.TCPMonitor) {
	register := func(pattern string, action http.HandlerFunc) {
		mux.Handle(pattern, requireSession(action))
	}
	register("GET /api/tcp-monitors", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"monitors": monitor.List()})
	})
	register("POST /api/tcp-monitors", func(w http.ResponseWriter, r *http.Request) {
		input := ops.TCPMonitorInput{IntervalSeconds: ops.DefaultTCPMonitorInterval}
		if err := decodeJSON(w, r, &input); err != nil {
			writeError(w, http.StatusBadRequest, "请输入监测名称、TCP 地址和整数秒间隔。")
			return
		}
		status, err := monitor.Create(input)
		writeTCPMonitorStatus(w, http.StatusCreated, status, err)
	})
	register("PUT /api/tcp-monitors/{id}", func(w http.ResponseWriter, r *http.Request) {
		var input ops.TCPMonitorInput
		if err := decodeJSON(w, r, &input); err != nil {
			writeError(w, http.StatusBadRequest, "请输入监测名称、TCP 地址和整数秒间隔。")
			return
		}
		status, err := monitor.Update(r.PathValue("id"), input)
		writeTCPMonitorStatus(w, http.StatusOK, status, err)
	})
	register("PATCH /api/tcp-monitors/{id}", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decodeJSON(w, r, &input); err != nil || input.Enabled == nil {
			writeError(w, http.StatusBadRequest, "请选择暂停或恢复监测。")
			return
		}
		status, err := monitor.SetEnabled(r.PathValue("id"), *input.Enabled)
		writeTCPMonitorStatus(w, http.StatusOK, status, err)
	})
	register("DELETE /api/tcp-monitors/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := monitor.Delete(r.PathValue("id")); err != nil {
			writeTCPMonitorError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func writeTCPMonitorStatus(w http.ResponseWriter, code int, status ops.TCPMonitorStatus, err error) {
	if err != nil {
		writeTCPMonitorError(w, err)
		return
	}
	writeJSON(w, code, status)
}

func writeTCPMonitorError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ops.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
	case errors.Is(err, ops.ErrNotFound):
		writeError(w, http.StatusNotFound, "找不到该监测项，请刷新列表。")
	case errors.Is(err, ops.ErrTCPMonitorAddressInUse):
		writeError(w, http.StatusConflict, err.Error())
	default:
		log.Printf("update TCP monitor: %v", err)
		writeError(w, http.StatusInternalServerError, "无法保存监测配置，请稍后重试。")
	}
}
