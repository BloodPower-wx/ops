package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"jarops/internal/ops"
)

const maxInventoryBytes = 4 << 20

func (h *handler) exportInventory(w http.ResponseWriter, r *http.Request) {
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	document, err := h.repository.ExportInventory()
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	if selected, ok := r.URL.Query()["group"]; ok {
		wanted := make(map[string]bool, len(selected))
		for _, id := range selected {
			wanted[id] = true
		}
		groups := make([]ops.TransferGroup, 0, len(selected))
		for _, group := range document.Groups {
			if wanted[group.ID] {
				groups = append(groups, group)
				delete(wanted, group.ID)
			}
		}
		if len(wanted) > 0 {
			writeError(w, 400, "所选业务组不存在，请刷新后重新选择")
			return
		}
		document.Groups = groups
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	if len(encoded)+1 > maxInventoryBytes {
		writeError(w, 413, "登记数据超过 4 MiB 导出上限")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="jar-ops-inventory.json"`)
	writeJSON(w, http.StatusOK, document)
}

func (h *handler) importInventory(w http.ResponseWriter, r *http.Request) {
	var document ops.InventoryDocument
	if err := decodeJSONWithLimit(w, r, &document, maxInventoryBytes); err != nil {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			writeError(w, 413, "JSON 文件超过 4 MiB 上限")
			return
		}
		writeError(w, 400, "JSON 文件格式不正确: "+err.Error())
		return
	}
	if err := document.Validate(); err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	current, err := h.repository.ExportInventory()
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	existingGroups := make(map[string]ops.GroupInput)
	existingServices := make(map[string]bool)
	ownedDirectories := make(map[string]bool)
	for _, group := range current.Groups {
		existingGroups[group.ID] = group.GroupInput
		for _, service := range group.Services {
			existingServices[service.ID] = true
			if service.AppDir != "" {
				ownedDirectories[service.AppDir] = true
				continue
			}
			directory, err := filepath.EvalSymlinks(filepath.Dir(service.Script))
			if err == nil {
				if info, err := os.Stat(directory); err == nil && info.IsDir() {
					ownedDirectories[directory] = true
				}
			}
		}
	}
	for gi := range document.Groups {
		group := document.Groups[gi]
		existing, found := existingGroups[group.ID]
		if found && (existing.Name != group.Name || existing.StartMode != group.StartMode) {
			continue
		}
		for si := range document.Groups[gi].Services {
			service := &document.Groups[gi].Services[si]
			if existingServices[service.ID] {
				continue
			}
			if service.AppDir != "" {
				directory := service.AppDir
				if resolved, err := filepath.EvalSymlinks(directory); err == nil {
					directory = resolved
				}
				if ownedDirectories[directory] {
					service.AppDir = directory
					continue
				}
				directory, err := h.manager.ValidateBuiltin(r.Context(), service.AppDir)
				if err != nil {
					h.inventoryMutationError(w, fmt.Errorf("应用 %s: %w", service.ID, err))
					return
				}
				service.AppDir = directory
			} else if err := validateReadableScript(service.Script); err != nil {
				writeError(w, 400, fmt.Sprintf("应用 %s 的脚本不可读取，请核对目标服务器路径", service.ID))
				return
			}
		}
	}
	preview := r.URL.Path == "/api/inventory/import/preview"
	policy := r.URL.Query().Get("onConflict")
	if policy != "" && policy != "skip" {
		writeError(w, 400, "不支持的冲突处理方式")
		return
	}
	result, err := h.repository.ImportInventoryWithPolicy(document, preview, policy == "skip")
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	if !preview {
		if err := h.refreshInventory(); err != nil {
			writeError(w, 500, "导入已保存，应用清单刷新失败，请刷新页面")
			return
		}
	}
	writeJSON(w, 200, result)
}
