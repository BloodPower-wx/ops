package web

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"jarops/internal/ops"
)

// validateCustomFrontendDir 校验手动登记的前端目录：必须是规范的绝对路径，
// 上级目录真实存在，目标本身是普通目录或尚未创建，且不与现有应用、前端目录或面板目录冲突。
func (h *handler) validateCustomFrontendDir(raw string) (string, error) {
	return h.validateFrontendDir(raw, "", "")
}

// frontendNonDistDirWarning 检查已存在的非空目录是否缺少 index.html。
// 发布会把整个原目录改名备份再替换，若误选了数据库/服务数据/Socket 所在目录后果严重，需显式确认。
func frontendNonDistDirWarning(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return ""
	}
	if info, statErr := os.Stat(filepath.Join(dir, "index.html")); statErr == nil && !info.IsDir() {
		return ""
	}
	return fmt.Sprintf("目标目录 %s 已存在且不为空（%d 项），但根目录下没有 index.html，不像标准前端构建产物目录。发布会先把整个原目录改名备份再替换；若这里存放的是业务数据或 Unix Socket，相关服务会立即受影响", dir, len(entries))
}

func writeNonDistConfirmError(w http.ResponseWriter, message string) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": message,
		"code":  "non_dist_dir",
	})
}

// validateFrontendDir 校验前端发布目录。ignoreCustomID 用于编辑手动地址时跳过自身；
// ignoreServiceID 用于设置某内置应用的目录覆盖时跳过它自己的默认 front/dist 冲突判断。
func (h *handler) validateFrontendDir(raw, ignoreCustomID, ignoreServiceID string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || !filepath.IsAbs(raw) || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("请填写服务器上的绝对目录，例如 /data/www/admin/dist")
	}
	clean := filepath.Clean(raw)
	if clean == "/" || clean == "." {
		return "", fmt.Errorf("不能使用根目录作为前端目录")
	}
	if !strings.Contains(strings.Trim(clean, "/"), "/") {
		return "", fmt.Errorf("前端目录至少需要两级，例如 /data/www/dist")
	}
	if forbiddenFrontendDir(clean) {
		return "", fmt.Errorf("不能使用系统目录作为前端目录")
	}
	if len(filepath.Base(clean))+14 > 200 {
		return "", fmt.Errorf("目录名过长，无法生成备份目录名")
	}
	parent := filepath.Dir(clean)
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", fmt.Errorf("上级目录不存在或无法访问：%s", parent)
	}
	parentInfo, err := os.Stat(resolvedParent)
	if err != nil || !parentInfo.IsDir() {
		return "", fmt.Errorf("上级目录不存在或不是目录：%s", parent)
	}
	dir := filepath.Join(resolvedParent, filepath.Base(clean))
	if info, statErr := os.Lstat(dir); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("目标路径已存在但不是普通目录，请先在服务器上核对")
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("无法检查目标目录：%v", statErr)
	}

	var settings map[string]ops.FrontendServiceSetting
	if h.repository != nil {
		var setErr error
		settings, setErr = h.repository.ListFrontendServiceSettings()
		if setErr != nil {
			return "", fmt.Errorf("无法读取前端目录配置")
		}
	}
	if h.manager != nil {
		for _, group := range h.manager.Groups() {
			for _, service := range h.manager.ServicesInGroup(group) {
				if service.AppDir != "" {
					if dir == service.AppDir || isPathAncestor(dir, service.AppDir) {
						return "", fmt.Errorf("不能选择应用目录或其上级目录：%s", service.AppDir)
					}
					if service.ID != ignoreServiceID {
						effDir := effectiveServiceFrontendDir(service, settings)
						if pathsOverlap(dir, effDir) {
							return "", fmt.Errorf("与内置应用「%s」的前端目录（%s）冲突", service.Name, effDir)
						}
					}
				}
				if service.Script != "" {
					scriptDir := filepath.Dir(service.Script)
					if dir == scriptDir || isPathAncestor(dir, scriptDir) {
						return "", fmt.Errorf("不能选择项目脚本所在目录或其上级目录：%s", scriptDir)
					}
				}
			}
		}
	}
	if h.repository != nil {
		customs, listErr := h.repository.ListFrontendTargets()
		if listErr != nil {
			return "", fmt.Errorf("无法读取已添加的前端地址")
		}
		for _, custom := range customs {
			if custom.ID == ignoreCustomID {
				continue
			}
			if pathsOverlap(dir, custom.Dir) {
				return "", fmt.Errorf("与已添加的前端地址「%s」目录冲突", custom.Name)
			}
		}
	}
	if h.updater != nil && h.updater.dir != "" && pathsOverlap(dir, h.updater.dir) {
		return "", fmt.Errorf("不能选择面板安装目录或其上级目录")
	}
	if dbDir := filepath.Dir(h.config.Server.DBPath); filepath.IsAbs(dbDir) && pathsOverlap(dir, dbDir) {
		return "", fmt.Errorf("不能选择数据库目录或其上级目录")
	}
	return dir, nil
}

func forbiddenFrontendDir(clean string) bool {
	for _, prefix := range []string{"/proc", "/sys", "/dev", "/boot", "/etc", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/run", "/root"} {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	return false
}

func isPathAncestor(ancestor, target string) bool {
	if ancestor == target {
		return false
	}
	return strings.HasPrefix(target, ancestor+string(filepath.Separator))
}

func pathsOverlap(a, b string) bool {
	return a == b || isPathAncestor(a, b) || isPathAncestor(b, a)
}

func (h *handler) customFrontendInfo(w http.ResponseWriter, r *http.Request) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	target, err := h.repository.FrontendTarget(r.PathValue("id"))
	if err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			writeError(w, http.StatusNotFound, "前端地址不存在")
			return
		}
		log.Printf("read frontend target: %v", err)
		writeError(w, http.StatusInternalServerError, "读取前端地址失败")
		return
	}
	writeJSON(w, http.StatusOK, h.buildFrontendInfo(customFrontendSummary(target)))
}

func (h *handler) createCustomFrontend(w http.ResponseWriter, r *http.Request) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	var body struct {
		Name           string `json:"name"`
		Dir            string `json:"dir"`
		AccessURL      string `json:"accessUrl"`
		ConfirmNonDist bool   `json:"confirmNonDist"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		writeError(w, http.StatusBadRequest, "请填写 1 到 64 个字符的名称")
		return
	}
	accessURL, err := ops.CleanAccessURL(body.AccessURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
		return
	}
	h.frontendTargetsMu.Lock()
	defer h.frontendTargetsMu.Unlock()
	dir, err := h.validateCustomFrontendDir(body.Dir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !body.ConfirmNonDist {
		if msg := frontendNonDistDirWarning(dir); msg != "" {
			writeNonDistConfirmError(w, msg)
			return
		}
	}
	target, err := h.repository.CreateFrontendTarget(ops.FrontendTargetInput{Name: name, Dir: dir, AccessURL: accessURL})
	if err != nil {
		switch {
		case errors.Is(err, ops.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
		case errors.Is(err, ops.ErrAlreadyExists):
			writeError(w, http.StatusConflict, "该前端目录已添加")
		default:
			log.Printf("create frontend target: %v", err)
			writeError(w, http.StatusInternalServerError, "保存前端地址失败")
		}
		return
	}
	writeJSON(w, http.StatusCreated, customFrontendSummary(target))
}

func (h *handler) updateCustomFrontend(w http.ResponseWriter, r *http.Request) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	h.frontendTargetsMu.Lock()
	defer h.frontendTargetsMu.Unlock()
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	id := r.PathValue("id")
	existing, err := h.repository.FrontendTarget(id)
	if err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			writeError(w, http.StatusNotFound, "前端地址不存在")
		} else {
			writeError(w, http.StatusInternalServerError, "读取前端地址失败")
		}
		return
	}
	var body struct {
		Name           string  `json:"name"`
		Dir            string  `json:"dir"`
		AccessURL      *string `json:"accessUrl"`
		ConfirmNonDist bool    `json:"confirmNonDist"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		writeError(w, http.StatusBadRequest, "请填写 1 到 64 个字符的名称")
		return
	}
	accessURL := existing.AccessURL
	if body.AccessURL != nil {
		cleaned, err := ops.CleanAccessURL(*body.AccessURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
			return
		}
		accessURL = cleaned
	}
	dir, err := h.validateFrontendDir(body.Dir, id, "")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// 仅在改用了不同的发布目录且未确认时校验，纯改名或改访问地址不打扰。
	if !body.ConfirmNonDist && dir != existing.Dir {
		if msg := frontendNonDistDirWarning(dir); msg != "" {
			writeNonDistConfirmError(w, msg)
			return
		}
	}
	updated, err := h.repository.UpdateFrontendTarget(id, ops.FrontendTargetInput{Name: name, Dir: dir, AccessURL: accessURL})
	if err != nil {
		switch {
		case errors.Is(err, ops.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
		case errors.Is(err, ops.ErrAlreadyExists):
			writeError(w, http.StatusConflict, "该前端目录已添加")
		case errors.Is(err, ops.ErrNotFound):
			writeError(w, http.StatusNotFound, "前端地址不存在")
		default:
			log.Printf("update frontend target: %v", err)
			writeError(w, http.StatusInternalServerError, "保存前端地址修改失败")
		}
		return
	}
	writeJSON(w, http.StatusOK, customFrontendSummary(updated))
}

func (h *handler) saveServiceFrontendSettings(w http.ResponseWriter, r *http.Request) {
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "应用不存在")
		return
	}
	if service.AppDir == "" {
		writeError(w, http.StatusConflict, "仅内置管理的应用支持前端发布")
		return
	}
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	h.frontendTargetsMu.Lock()
	defer h.frontendTargetsMu.Unlock()
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	var body struct {
		Dir            *string `json:"dir"`
		Hidden         *bool   `json:"hidden"`
		AccessURL      *string `json:"accessUrl"`
		ConfirmNonDist bool    `json:"confirmNonDist"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求")
		return
	}
	settings, err := h.repository.ListFrontendServiceSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端目录设置失败")
		return
	}
	current := settings[service.ID]
	oldEffective := effectiveServiceFrontendDir(service, settings)
	dir := current.Dir
	hidden := current.Hidden
	accessURL := current.AccessURL
	if body.Dir != nil {
		dir = strings.TrimSpace(*body.Dir)
	}
	if body.Hidden != nil {
		hidden = *body.Hidden
	}
	if body.AccessURL != nil {
		cleaned, err := ops.CleanAccessURL(*body.AccessURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
			return
		}
		accessURL = cleaned
	}
	defaultDir := serviceFrontendDir(service)
	if dir != "" {
		if filepath.Clean(dir) == defaultDir {
			dir = ""
		} else {
			resolved, validErr := h.validateFrontendDir(dir, "", service.ID)
			if validErr != nil {
				writeError(w, http.StatusBadRequest, validErr.Error())
				return
			}
			dir = resolved
			if dir == defaultDir {
				dir = ""
			}
		}
	}
	if !body.ConfirmNonDist {
		newEffective := defaultDir
		if dir != "" {
			newEffective = dir
		}
		if newEffective != oldEffective {
			if msg := frontendNonDistDirWarning(newEffective); msg != "" {
				writeNonDistConfirmError(w, msg)
				return
			}
		}
	}
	saved, err := h.repository.UpsertFrontendServiceSetting(service.ID, dir, hidden, accessURL)
	if err != nil {
		if errors.Is(err, ops.ErrInvalidInput) {
			writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ops.ErrInvalidInput.Error()+": "))
		} else {
			log.Printf("save service frontend setting: %v", err)
			writeError(w, http.StatusInternalServerError, "保存前端目录设置失败")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"serviceId": service.ID, "dir": effectiveServiceFrontendDir(service, map[string]ops.FrontendServiceSetting{service.ID: saved}),
		"hidden": saved.Hidden, "dirCustomized": saved.Dir != "", "accessUrl": saved.AccessURL,
	})
}

func (h *handler) deleteCustomFrontend(w http.ResponseWriter, r *http.Request) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	h.frontendTargetsMu.Lock()
	defer h.frontendTargetsMu.Unlock()
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	if err := h.repository.DeleteFrontendTarget(r.PathValue("id")); err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			writeError(w, http.StatusNotFound, "前端地址不存在")
			return
		}
		log.Printf("delete frontend target: %v", err)
		writeError(w, http.StatusInternalServerError, "删除前端地址失败")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) deployCustomFrontend(w http.ResponseWriter, r *http.Request) {
	if h.repository == nil {
		writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
		return
	}
	target, err := h.repository.FrontendTarget(r.PathValue("id"))
	if err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			writeError(w, http.StatusNotFound, "前端地址不存在")
			return
		}
		log.Printf("read frontend target: %v", err)
		writeError(w, http.StatusInternalServerError, "读取前端地址失败")
		return
	}
	h.runFrontendDeploy(w, r, frontendDeployTarget{
		Kind:        "custom",
		CustomID:    target.ID,
		Name:        target.Name,
		Dir:         target.Dir,
		DisplayPath: target.Dir,
	})
}
