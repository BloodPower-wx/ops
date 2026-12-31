package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"jarops/internal/ops"
)

const (
	frontendTransferKind     = "jar-ops-frontend"
	frontendTransferVersion  = 1
	maxFrontendTransferItems = 2000
	maxFrontendTransferBytes = 4 << 20
)

type frontendTransferCustomItem struct {
	Name      string `json:"name"`
	Dir       string `json:"dir"`
	AccessURL string `json:"accessUrl,omitempty"`
}

type frontendTransferServiceItem struct {
	ServiceID   string `json:"serviceId"`
	ServiceName string `json:"serviceName,omitempty"`
	Dir         string `json:"dir"` // 空字符串表示默认目录（清除覆盖）
	Hidden      bool   `json:"hidden"`
	AccessURL   string `json:"accessUrl,omitempty"`
}

type frontendTransferDocument struct {
	Kind            string                        `json:"kind"`
	Version         int                           `json:"version"`
	ExportedAt      string                        `json:"exportedAt,omitempty"`
	CustomTargets   []frontendTransferCustomItem  `json:"customTargets"`
	ServiceSettings []frontendTransferServiceItem `json:"serviceSettings"`
}

type frontendImportConflict struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Dir    string `json:"dir,omitempty"`
	Reason string `json:"reason"`
}

type frontendCustomPlanOp struct {
	id        string // 空表示新建
	name      string
	dir       string
	accessURL string
}

type frontendServicePlanOp struct {
	serviceID string
	dir       string
	hidden    bool
	accessURL string
}

type frontendImportPlan struct {
	addedCustom   int
	updatedCustom int
	skippedCustom int
	settingsCount int
	conflicts     []frontendImportConflict
	customOps     []frontendCustomPlanOp
	serviceOps    []frontendServicePlanOp
}

func (h *handler) exportFrontendTransfer(w http.ResponseWriter, r *http.Request) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	h.frontendTargetsMu.Lock()
	defer h.frontendTargetsMu.Unlock()
	customs, err := h.repository.ListFrontendTargets()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端地址失败")
		return
	}
	settings, err := h.repository.ListFrontendServiceSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端目录设置失败")
		return
	}
	doc := frontendTransferDocument{
		Kind:            frontendTransferKind,
		Version:         frontendTransferVersion,
		ExportedAt:      time.Now().UTC().Format(time.RFC3339),
		CustomTargets:   make([]frontendTransferCustomItem, 0, len(customs)),
		ServiceSettings: make([]frontendTransferServiceItem, 0),
	}
	for _, item := range customs {
		doc.CustomTargets = append(doc.CustomTargets, frontendTransferCustomItem{Name: item.Name, Dir: item.Dir, AccessURL: item.AccessURL})
	}
	sort.Slice(doc.CustomTargets, func(i, j int) bool { return doc.CustomTargets[i].Dir < doc.CustomTargets[j].Dir })
	if h.manager != nil {
		for _, group := range h.manager.Groups() {
			for _, service := range h.manager.ServicesInGroup(group) {
				setting, ok := settings[service.ID]
				if service.AppDir == "" || !ok || (setting.Dir == "" && !setting.Hidden && setting.AccessURL == "") {
					continue
				}
				doc.ServiceSettings = append(doc.ServiceSettings, frontendTransferServiceItem{
					ServiceID: service.ID, ServiceName: service.Name, Dir: setting.Dir, Hidden: setting.Hidden, AccessURL: setting.AccessURL,
				})
			}
		}
	}
	sort.Slice(doc.ServiceSettings, func(i, j int) bool { return doc.ServiceSettings[i].ServiceID < doc.ServiceSettings[j].ServiceID })
	encoded, err := json.Marshal(doc)
	if err != nil || len(encoded) > maxFrontendTransferBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "前端项目配置超过 4 MiB 导出上限")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="jar-ops-frontend.json"`)
	writeJSON(w, http.StatusOK, doc)
}

func (h *handler) previewFrontendTransfer(w http.ResponseWriter, r *http.Request) {
	h.handleFrontendTransferImport(w, r, false)
}

func (h *handler) importFrontendTransfer(w http.ResponseWriter, r *http.Request) {
	h.handleFrontendTransferImport(w, r, true)
}

func (h *handler) handleFrontendTransferImport(w http.ResponseWriter, r *http.Request, apply bool) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	var doc frontendTransferDocument
	if err := decodeJSONWithLimit(w, r, &doc, maxFrontendTransferBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "JSON 文件超过 4 MiB 上限")
		} else {
			writeError(w, http.StatusBadRequest, "JSON 文件格式不正确，请选择前端项目导出的 JSON")
		}
		return
	}
	if doc.Kind != frontendTransferKind || doc.Version != frontendTransferVersion {
		writeError(w, http.StatusBadRequest, "这不是前端项目的 JSON 导出文件（缺少正确 kind 或 version）")
		return
	}
	if len(doc.CustomTargets) > maxFrontendTransferItems || len(doc.ServiceSettings) > maxFrontendTransferItems {
		writeError(w, http.StatusRequestEntityTooLarge, "导入条目数量超过上限（2000）")
		return
	}

	if !apply {
		h.frontendTargetsMu.Lock()
		defer h.frontendTargetsMu.Unlock()
		plan, err := h.planFrontendImport(doc)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"added": plan.addedCustom, "updated": plan.updatedCustom, "skipped": plan.skippedCustom,
			"settingsCount": plan.settingsCount, "conflicts": plan.conflicts,
		})
		return
	}

	h.frontendTargetsMu.Lock()
	defer h.frontendTargetsMu.Unlock()
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	plan, err := h.planFrontendImport(doc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(plan.conflicts) > 0 && r.URL.Query().Get("onConflict") != "skip" {
		writeError(w, http.StatusConflict, "存在冲突或不可用项，请勾选「跳过冲突项」后重新导入")
		return
	}
	added, updated, settingsApplied := 0, 0, 0
	skipped := plan.skippedCustom
	failed := make([]string, 0)
	for _, op := range plan.customOps {
		if op.id == "" {
			if _, err := h.repository.CreateFrontendTarget(ops.FrontendTargetInput{Name: op.name, Dir: op.dir, AccessURL: op.accessURL}); err != nil {
				failed = append(failed, op.name+"："+err.Error())
				continue
			}
			added++
			continue
		}
		if _, err := h.repository.UpdateFrontendTarget(op.id, ops.FrontendTargetInput{Name: op.name, Dir: op.dir, AccessURL: op.accessURL}); err != nil {
			failed = append(failed, op.name+"："+err.Error())
			continue
		}
		updated++
	}
	// 无变化的跳过项按预览口径计一次，避免用户疑惑。
	for _, op := range plan.serviceOps {
		if _, err := h.repository.UpsertFrontendServiceSetting(op.serviceID, op.dir, op.hidden, op.accessURL); err != nil {
			failed = append(failed, "内置应用 "+op.serviceID+"："+err.Error())
			continue
		}
		settingsApplied++
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"added": added, "updated": updated, "skipped": skipped,
		"settingsApplied": settingsApplied, "failed": failed, "failedCount": len(failed),
	})
}

// planFrontendImport 只读计算导入计划（不改数据库），预览与正式导入共用同一套规则。
// 调用方负责持有 frontendTargetsMu（正式导入还需持有 frontendMu）。
func (h *handler) planFrontendImport(doc frontendTransferDocument) (*frontendImportPlan, error) {
	plan := &frontendImportPlan{conflicts: make([]frontendImportConflict, 0)}
	customs, err := h.repository.ListFrontendTargets()
	if err != nil {
		return nil, err
	}
	existingByDir := make(map[string]ops.FrontendTarget, len(customs))
	for _, item := range customs {
		existingByDir[filepath.Clean(item.Dir)] = item
	}
	settings, err := h.repository.ListFrontendServiceSettings()
	if err != nil {
		return nil, err
	}
	// simSettings 记录本次导入计划将产生的内置目录覆盖，用于提前发现同一份 JSON 内的交叉冲突。
	simSettings := make(map[string]ops.FrontendServiceSetting, len(settings))
	for k, v := range settings {
		simSettings[k] = v
	}
	plannedCustomDirs := make([]string, 0, len(doc.CustomTargets))

	otherServiceOverlap := func(excludeServiceID, dir string) string {
		if h.manager == nil {
			return ""
		}
		for _, group := range h.manager.Groups() {
			for _, other := range h.manager.ServicesInGroup(group) {
				if other.AppDir == "" || other.ID == excludeServiceID {
					continue
				}
				effDir := effectiveServiceFrontendDir(other, simSettings)
				if pathsOverlap(dir, effDir) {
					return other.Name
				}
			}
		}
		return ""
	}

	for _, item := range doc.CustomTargets {
		name := strings.TrimSpace(item.Name)
		rawDir := strings.TrimSpace(item.Dir)
		label := name
		if label == "" {
			label = rawDir
		}
		if name == "" || utf8.RuneCountInString(name) > 64 {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "custom", Name: label, Dir: rawDir, Reason: "名称需为 1 到 64 个字符"})
			continue
		}
		accessURL, urlErr := ops.CleanAccessURL(item.AccessURL)
		if urlErr != nil {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "custom", Name: label, Dir: rawDir, Reason: strings.TrimPrefix(urlErr.Error(), ops.ErrInvalidInput.Error()+": ")})
			continue
		}
		existing, foundExact := existingByDir[filepath.Clean(rawDir)]
		ignoreID := ""
		if foundExact {
			ignoreID = existing.ID
		}
		dir, validErr := h.validateFrontendDir(rawDir, ignoreID, "")
		if validErr != nil {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "custom", Name: label, Dir: rawDir, Reason: validErr.Error()})
			continue
		}
		overlapPlanned := false
		for _, planned := range plannedCustomDirs {
			if pathsOverlap(dir, planned) {
				overlapPlanned = true
				break
			}
		}
		if overlapPlanned {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "custom", Name: label, Dir: rawDir, Reason: "与 JSON 内其他项目的目录重叠"})
			continue
		}
		plannedCustomDirs = append(plannedCustomDirs, dir)
		if foundExact {
			if existing.Name == name && existing.Dir == dir && existing.AccessURL == accessURL {
				plan.skippedCustom++
			} else {
				plan.updatedCustom++
				plan.customOps = append(plan.customOps, frontendCustomPlanOp{id: existing.ID, name: name, dir: dir, accessURL: accessURL})
			}
		} else {
			plan.addedCustom++
			plan.customOps = append(plan.customOps, frontendCustomPlanOp{id: "", name: name, dir: dir, accessURL: accessURL})
		}
	}

	for _, item := range doc.ServiceSettings {
		serviceID := strings.TrimSpace(item.ServiceID)
		label := serviceID
		if item.ServiceName != "" {
			label = item.ServiceName
		}
		accessURL, urlErr := ops.CleanAccessURL(item.AccessURL)
		if urlErr != nil {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "service", Name: label, Reason: strings.TrimPrefix(urlErr.Error(), ops.ErrInvalidInput.Error()+": ")})
			continue
		}
		svc, ok := ops.Service{}, false
		if h.manager != nil {
			svc, ok = h.manager.Service(serviceID)
		}
		if !ok || svc.AppDir == "" {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "service", Name: label, Reason: "当前服务器不存在该内置应用或它不支持前端发布"})
			continue
		}
		label = svc.Name
		dir := strings.TrimSpace(item.Dir)
		defaultDir := serviceFrontendDir(svc)
		overrideDir := ""
		effectiveDir := defaultDir
		if dir != "" && filepath.Clean(dir) != defaultDir {
			resolved, validErr := h.validateFrontendDir(dir, "", svc.ID)
			if validErr != nil {
				plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "service", Name: label, Dir: dir, Reason: validErr.Error()})
				continue
			}
			if resolved != defaultDir {
				overrideDir = resolved
				effectiveDir = resolved
			}
		}
		if otherName := otherServiceOverlap(svc.ID, effectiveDir); otherName != "" {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "service", Name: label, Dir: dir, Reason: "目录与内置应用「" + otherName + "」的前端目录冲突"})
			continue
		}
		plannedOverlap := false
		for _, planned := range plannedCustomDirs {
			if pathsOverlap(effectiveDir, planned) {
				plannedOverlap = true
				break
			}
		}
		if plannedOverlap {
			plan.conflicts = append(plan.conflicts, frontendImportConflict{Kind: "service", Name: label, Dir: dir, Reason: "目录与 JSON 内导入的前端目录重叠"})
			continue
		}
		simSettings[svc.ID] = ops.FrontendServiceSetting{ServiceID: svc.ID, Dir: overrideDir, Hidden: item.Hidden, AccessURL: accessURL}
		plan.serviceOps = append(plan.serviceOps, frontendServicePlanOp{serviceID: svc.ID, dir: overrideDir, hidden: item.Hidden, accessURL: accessURL})
		plan.settingsCount++
	}
	return plan, nil
}
