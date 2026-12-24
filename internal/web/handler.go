package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"jarops/internal/ops"
)

// statusConcurrency bounds how many status scripts run at once. Each call forks
// bash and scans the process table, so the list endpoint must not serialize them
// but also must not fork once per registered service without a ceiling.
const statusConcurrency = 8

type handler struct {
	config     ops.Config
	manager    *ops.Manager
	repository *ops.Repository
	sessions   *sessionStore
	logins     *loginLimiter
	// trustedProxies 非空时才采纳 X-Forwarded-For / X-Real-IP 判定客户端地址。
	trustedProxies    []netip.Prefix
	inventoryMu       sync.Mutex
	logSearchSlots    chan struct{}
	jarUploads        chan struct{}
	jarCommitMu       sync.Mutex
	frontendMu        sync.Mutex
	frontendTargetsMu sync.Mutex
	updater           *panelUpdater
	nginx             *ops.NginxManager
	statusMu          sync.Mutex
	statusRefresh     *statusRefresh
}

func NewHandler(config ops.Config, manager *ops.Manager, repository *ops.Repository) http.Handler {
	return NewHandlerWithTCPMonitor(config, manager, repository, nil)
}

func NewHandlerWithTCPMonitor(config ops.Config, manager *ops.Manager, repository *ops.Repository, monitor *ops.TCPMonitor) http.Handler {
	_, mux := buildHandler(config, manager, repository, monitor, nil)
	return mux
}

func buildHandler(config ops.Config, manager *ops.Manager, repository *ops.Repository, monitor *ops.TCPMonitor, update *panelUpdater) (*handler, http.Handler) {
	if update == nil {
		update = newPanelUpdater(config)
	}
	h := &handler{
		config: config, manager: manager, repository: repository,
		sessions: newSessionStore(), logins: newLoginLimiter(),
		trustedProxies: config.Server.TrustedProxyPrefixes(),
		updater:        update,
		nginx:          ops.NewNginxManager(config.Nginx, filepath.Join(filepath.Dir(config.Server.DBPath), "nginx-backups")),
		jarUploads:     make(chan struct{}, 2),
		logSearchSlots: make(chan struct{}, 2),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", h.login)
	mux.HandleFunc("GET /api/session", h.session)
	mux.Handle("POST /api/logout", h.requireSession(http.HandlerFunc(h.logout)))
	mux.Handle("GET /api/inventory/export", h.requireSession(http.HandlerFunc(h.exportInventory)))
	mux.Handle("POST /api/inventory/import/preview", h.requireSession(http.HandlerFunc(h.importInventory)))
	mux.Handle("POST /api/inventory/import", h.requireSession(http.HandlerFunc(h.importInventory)))
	mux.Handle("GET /api/groups", h.requireSession(http.HandlerFunc(h.groups)))
	mux.Handle("POST /api/groups", h.requireSession(http.HandlerFunc(h.createGroup)))
	mux.Handle("PUT /api/groups/{id}/settings", h.requireSession(http.HandlerFunc(h.updateGroupSettings)))
	mux.Handle("DELETE /api/groups/{id}", h.requireSession(http.HandlerFunc(h.deleteGroup)))
	mux.Handle("POST /api/services", h.requireSession(http.HandlerFunc(h.createService)))
	mux.Handle("PUT /api/services/{id}", h.requireSession(http.HandlerFunc(h.updateService)))
	mux.Handle("DELETE /api/services/{id}", h.requireSession(http.HandlerFunc(h.deleteService)))
	mux.Handle("POST /api/services/{id}/use-builtin", h.requireSession(http.HandlerFunc(h.useBuiltin)))
	mux.Handle("GET /api/services/{id}/launch-args", h.requireSession(http.HandlerFunc(h.launchSettings)))
	mux.Handle("PUT /api/services/{id}/launch-args", h.requireSession(http.HandlerFunc(h.saveLaunchArgs)))
	mux.Handle("DELETE /api/services/{id}/launch-args", h.requireSession(http.HandlerFunc(h.saveLaunchArgs)))
	mux.Handle("POST /api/services/{id}/actions", h.requireSession(http.HandlerFunc(h.serviceAction)))
	mux.Handle("POST /api/groups/{id}/actions", h.requireSession(http.HandlerFunc(h.groupAction)))
	mux.Handle("GET /api/jobs", h.requireSession(http.HandlerFunc(h.jobs)))
	mux.Handle("GET /api/jobs/{id}", h.requireSession(http.HandlerFunc(h.job)))
	mux.Handle("GET /api/logs/stream", h.requireSession(http.HandlerFunc(h.multiLogs)))
	mux.Handle("PUT /api/services/{id}/files", h.requireSession(http.HandlerFunc(h.saveFile)))
	mux.Handle("POST /api/services/{id}/files/validate", h.requireSession(http.HandlerFunc(h.validateFile)))
	mux.Handle("GET /api/services/{id}/files/previous", h.requireSession(http.HandlerFunc(h.previousFile)))
	mux.Handle("GET /api/services/{id}/files", h.requireSession(http.HandlerFunc(h.browseFiles)))
	mux.Handle("GET /api/services/{id}/jar", h.requireSession(http.HandlerFunc(h.currentJar)))
	mux.Handle("GET /api/services/{id}/jar/backups", h.requireSession(http.HandlerFunc(h.jarBackups)))
	mux.Handle("POST /api/services/{id}/jar", h.requireSession(http.HandlerFunc(h.uploadJar)))
	mux.Handle("POST /api/services/{id}/jar/restore", h.requireSession(http.HandlerFunc(h.restoreJar)))
	mux.Handle("GET /api/services/{id}/log-search", h.requireSession(http.HandlerFunc(h.searchLogs)))
	mux.Handle("GET /api/services/{id}/logs", h.requireSession(http.HandlerFunc(h.logs)))
	mux.Handle("PUT /api/services/{id}/log-settings", h.requireSession(http.HandlerFunc(h.saveLogSettings)))
	mux.Handle("GET /api/services/{id}/log-archives", h.requireSession(http.HandlerFunc(h.listArchives)))
	mux.Handle("GET /api/services/{id}/log-archives/{date}", h.requireSession(http.HandlerFunc(h.archive)))
	mux.Handle("GET /api/panel/update", h.requireSession(http.HandlerFunc(h.panelUpdateInfo)))
	mux.Handle("POST /api/panel/update", h.requireSession(http.HandlerFunc(h.uploadPanelUpdate)))
	mux.Handle("POST /api/panel/update/rollback", h.requireSession(http.HandlerFunc(h.rollbackPanelUpdate)))
	mux.Handle("POST /api/panel/update/restart", h.requireSession(http.HandlerFunc(h.restartPanel)))
	// 前端发布：上传 zip 后替换 <应用目录>/front/dist，旧版本按时间戳备份。
	mux.Handle("GET /api/frontend/targets", h.requireSession(http.HandlerFunc(h.frontendTargets)))
	mux.Handle("GET /api/frontend/transfer/export", h.requireSession(http.HandlerFunc(h.exportFrontendTransfer)))
	mux.Handle("POST /api/frontend/transfer/preview", h.requireSession(http.HandlerFunc(h.previewFrontendTransfer)))
	mux.Handle("POST /api/frontend/transfer/import", h.requireSession(http.HandlerFunc(h.importFrontendTransfer)))
	mux.Handle("POST /api/frontend/custom", h.requireSession(http.HandlerFunc(h.createCustomFrontend)))
	mux.Handle("GET /api/frontend/custom/{id}", h.requireSession(http.HandlerFunc(h.customFrontendInfo)))
	mux.Handle("PUT /api/frontend/custom/{id}", h.requireSession(http.HandlerFunc(h.updateCustomFrontend)))
	mux.Handle("PUT /api/services/{id}/frontend/settings", h.requireSession(http.HandlerFunc(h.saveServiceFrontendSettings)))
	mux.Handle("DELETE /api/frontend/custom/{id}", h.requireSession(http.HandlerFunc(h.deleteCustomFrontend)))
	mux.Handle("POST /api/frontend/custom/{id}/deploy", h.requireSession(http.HandlerFunc(h.deployCustomFrontend)))
	mux.Handle("GET /api/services/{id}/frontend", h.requireSession(http.HandlerFunc(h.frontendInfo)))
	mux.Handle("POST /api/services/{id}/frontend", h.requireSession(http.HandlerFunc(h.deployFrontend)))
	mux.Handle("POST /api/services/{id}/frontend/restore", h.requireSession(http.HandlerFunc(h.restoreFrontend)))
	mux.Handle("POST /api/frontend/custom/{id}/restore", h.requireSession(http.HandlerFunc(h.restoreCustomFrontend)))
	mux.Handle("GET /api/services/{id}/frontend/files", h.requireSession(http.HandlerFunc(h.browseServiceFrontendFiles)))
	mux.Handle("PUT /api/services/{id}/frontend/files", h.requireSession(http.HandlerFunc(h.saveServiceFrontendFiles)))
	mux.Handle("GET /api/frontend/custom/{id}/files", h.requireSession(http.HandlerFunc(h.browseCustomFrontendFiles)))
	mux.Handle("PUT /api/frontend/custom/{id}/files", h.requireSession(http.HandlerFunc(h.saveCustomFrontendFiles)))
	// nginx 配置管理：浏览/编辑配置文件，nginx -t 测试通过后才允许重载或重启。
	mux.Handle("GET /api/nginx/status", h.requireSession(http.HandlerFunc(h.nginxStatus)))
	mux.Handle("GET /api/nginx/files", h.requireSession(http.HandlerFunc(h.nginxFiles)))
	mux.Handle("GET /api/nginx/active-files", h.requireSession(http.HandlerFunc(h.nginxActiveFiles)))
	mux.Handle("GET /api/nginx/search", h.requireSession(http.HandlerFunc(h.nginxSearch)))
	mux.Handle("GET /api/nginx/file", h.requireSession(http.HandlerFunc(h.nginxFile)))
	mux.Handle("PUT /api/nginx/file", h.requireSession(http.HandlerFunc(h.saveNginxFile)))
	mux.Handle("GET /api/nginx/file/history", h.requireSession(http.HandlerFunc(h.nginxHistory)))
	mux.Handle("GET /api/nginx/file/history/content", h.requireSession(http.HandlerFunc(h.nginxHistoryContent)))
	mux.Handle("POST /api/nginx/file/restore", h.requireSession(http.HandlerFunc(h.restoreNginxBackup)))
	mux.Handle("POST /api/nginx/test", h.requireSession(http.HandlerFunc(h.nginxTest)))
	mux.Handle("POST /api/nginx/reload", h.requireSession(http.HandlerFunc(h.nginxReload)))
	mux.Handle("POST /api/nginx/restart", h.requireSession(http.HandlerFunc(h.nginxRestart)))
	if monitor != nil {
		registerTCPMonitorRoutes(mux, h.requireSession, monitor)
	}
	mux.Handle("/", staticHandler())
	return h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			header := w.Header()
			header.Set("Cache-Control", "no-store")
			header.Set("X-Content-Type-Options", "nosniff")
			header.Set("X-Frame-Options", "DENY")
			header.Set("Referrer-Policy", "no-referrer")
		}
		mux.ServeHTTP(w, r)
	})
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	ip := h.clientIP(r)
	var body struct {
		Password string `json:"password"`
	}
	decodeErr := decodeJSON(w, r, &body)
	reservation, wait := h.logins.reserve(ip, time.Now())
	if reservation == nil {
		writeRateLimited(w, wait)
		return
	}
	success := decodeErr == nil && body.Password != "" && ops.VerifyPassword(body.Password, h.config.Server.PasswordHash)
	h.logins.finish(ip, reservation, success, time.Now())
	if !success {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	token, err := h.sessions.create()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureSessionCookie(r),
		SameSite: http.SameSiteStrictMode,
		Expires:  time.Now().Add(sessionLifetime),
		MaxAge:   int(sessionLifetime.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

func (h *handler) session(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": h.hasSession(r)})
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		h.sessions.delete(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Path: "/", HttpOnly: true,
		Secure: h.secureSessionCookie(r), SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) groups(w http.ResponseWriter, r *http.Request) {
	type serviceView struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		ManagementMode string `json:"managementMode"`
		AppDir         string `json:"appDir"`
		ConfiguredPort string `json:"configuredPort,omitempty"`
		AccessURL      string `json:"accessUrl,omitempty"`
		MemoryBytes    int64  `json:"memoryBytes,omitempty"`
		ops.ServiceStatus
		ops.LogSettings
	}
	type groupView struct {
		ID        string        `json:"id"`
		Name      string        `json:"name"`
		StartMode string        `json:"startMode"`
		Services  []serviceView `json:"services"`
	}
	result := struct {
		Groups []groupView       `json:"groups"`
		System ops.SystemMetrics `json:"system"`
	}{Groups: make([]groupView, 0)}
	// "/" covers the panel and its apps; the database directory is added when it
	// lives on a different mount so log-heavy data disks show up as well.
	result.System = ops.ReadSystemMetrics("/", filepath.Dir(h.config.Server.DBPath))
	groups := h.manager.Groups()
	var services []ops.Service
	groupEnd := make([]int, len(groups))
	for index, group := range groups {
		services = append(services, h.manager.ServicesInGroup(group)...)
		groupEnd[index] = len(services)
	}
	statuses := h.serviceStatuses(r.Context(), services)
	if r.Context().Err() != nil {
		return
	}
	groupStart := 0
	for groupIndex, group := range groups {
		groupLimit := groupEnd[groupIndex]
		members := services[groupStart:groupLimit]
		view := groupView{ID: group.ID, Name: group.Name, StartMode: group.StartMode, Services: make([]serviceView, 0, len(members))}
		for index, service := range members {
			mode, directory := "builtin", service.AppDir
			if directory == "" {
				mode, directory = "script", filepath.Dir(service.Script)
			}
			status := statuses[groupStart+index]
			var memoryBytes int64
			if status.Status == "running" && status.PID != nil && *status.PID > 0 {
				if ports := ops.ListeningPorts(*status.PID); len(ports) > 0 {
					status.Port = strings.Join(ports, ", ")
				}
				memoryBytes = ops.ProcessRSSBytes(*status.PID)
			}
			if status.Port == "" {
				status.Port = service.Port
			}
			view.Services = append(view.Services, serviceView{
				ID: service.ID, Name: service.Name, ServiceStatus: status,
				ManagementMode: mode, AppDir: directory, ConfiguredPort: service.Port, AccessURL: service.AccessURL,
				MemoryBytes: memoryBytes,
				LogSettings: ops.LogSettings{Log: service.Log, RotationMarker: service.RotationMarker},
			})
		}
		result.Groups = append(result.Groups, view)
		groupStart = groupLimit
	}
	writeJSON(w, http.StatusOK, result)
}

type statusRefresh struct {
	services   []ops.Service
	generation uint64
	done       chan struct{}
	cancel     context.CancelFunc
	waiters    int
	statuses   []ops.ServiceStatus
}

// serviceStatuses shares in-flight checks across tabs until an operation step
// or inventory change can make those samples stale.
func (h *handler) serviceStatuses(ctx context.Context, services []ops.Service) []ops.ServiceStatus {
	h.statusMu.Lock()
	generation := h.manager.StatusGeneration()
	refresh := h.statusRefresh
	if refresh == nil || refresh.generation != generation || !slices.EqualFunc(refresh.services, services, sameStatusSource) {
		refreshCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		refresh = &statusRefresh{services: services, generation: generation, done: make(chan struct{}), cancel: cancel}
		h.statusRefresh = refresh
		go h.runStatusRefresh(refreshCtx, refresh)
	}
	refresh.waiters++
	h.statusMu.Unlock()

	select {
	case <-refresh.done:
		return refresh.statuses
	case <-ctx.Done():
		h.statusMu.Lock()
		refresh.waiters--
		if refresh.waiters == 0 {
			refresh.cancel()
			if h.statusRefresh == refresh {
				h.statusRefresh = nil
			}
		}
		h.statusMu.Unlock()
		return nil
	}
}

func sameStatusSource(a, b ops.Service) bool {
	return a.ID == b.ID && a.AppDir == b.AppDir && a.Script == b.Script
}

func (h *handler) runStatusRefresh(ctx context.Context, refresh *statusRefresh) {
	refresh.statuses = h.resolveServiceStatuses(ctx, refresh.services)
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	if h.statusRefresh == refresh {
		h.statusRefresh = nil
	}
	refresh.cancel()
	close(refresh.done)
}

// resolveServiceStatuses runs checks concurrently and preserves inventory order.
func (h *handler) resolveServiceStatuses(ctx context.Context, services []ops.Service) []ops.ServiceStatus {
	statuses := make([]ops.ServiceStatus, len(services))
	slots := make(chan struct{}, statusConcurrency)
	var wait sync.WaitGroup
resolve:
	for index, service := range services {
		select {
		case <-ctx.Done():
			for skipped := index; skipped < len(statuses); skipped++ {
				statuses[skipped] = ops.ServiceStatus{Status: "unknown", StatusReason: "状态检查已取消"}
			}
			break resolve
		case slots <- struct{}{}:
		}
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer func() { <-slots }()
			statuses[index] = h.manager.StatusForList(ctx, service.ID)
		}()
	}
	wait.Wait()
	return statuses
}

func (h *handler) createGroup(w http.ResponseWriter, r *http.Request) {
	var body ops.GroupInput
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	if err := h.repository.CreateGroup(body); err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	if err := h.refreshInventory(); err != nil {
		writeError(w, http.StatusInternalServerError, "group was saved but inventory refresh failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": body.ID})
}

func (h *handler) updateGroupSettings(w http.ResponseWriter, r *http.Request) {
	var body ops.GroupSettings
	if err := decodeJSONWithLimit(w, r, &body, 1<<20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	if err := h.manager.UpdateGroupSettings(r.PathValue("id"), body, h.repository.UpdateGroupSettings); err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) deleteGroup(w http.ResponseWriter, r *http.Request) {
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	err := h.manager.DeleteEmptyGroup(r.PathValue("id"), func() error {
		return h.repository.DeleteGroup(r.PathValue("id"))
	})
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) createService(w http.ResponseWriter, r *http.Request) {
	var body ops.ServiceInput
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	if (body.AppDir == "") == (body.Script == "") {
		writeError(w, http.StatusBadRequest, "请在应用目录和脚本路径中只填写一项")
		return
	}
	if body.AppDir != "" {
		appDir, err := h.manager.ValidateBuiltin(r.Context(), body.AppDir)
		if err != nil {
			h.inventoryMutationError(w, err)
			return
		}
		body.AppDir = appDir
		if body.Log == "" {
			body.Log, err = h.manager.DefaultLogPath(r.Context(), appDir)
			if err != nil {
				h.inventoryMutationError(w, err)
				return
			}
		}
	} else if err := validateReadableScript(body.Script); err != nil {
		writeError(w, http.StatusBadRequest, "script must be an existing readable regular app.sh file")
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	if err := h.repository.CreateService(body); err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	if err := h.refreshInventory(); err != nil {
		writeError(w, http.StatusInternalServerError, "service was saved but inventory refresh failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": body.ID})
}

func (h *handler) updateService(w http.ResponseWriter, r *http.Request) {
	var body ops.ServiceUpdate
	if err := decodeJSONWithLimit(w, r, &body, 1<<20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	err := h.manager.UpdateService(r.Context(), r.PathValue("id"), body, func(id string, update ops.ServiceUpdate) (ops.Config, error) {
		if err := h.repository.UpdateService(id, update); err != nil {
			return ops.Config{}, err
		}
		return h.repository.Inventory()
	})
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) useBuiltin(w http.ResponseWriter, r *http.Request) {
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	if err := h.manager.UseBuiltin(r.Context(), r.PathValue("id"), h.repository.SwitchServiceToBuiltin); err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) deleteService(w http.ResponseWriter, r *http.Request) {
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	err := h.manager.DeleteServiceIfStopped(r.Context(), r.PathValue("id"), func() error {
		return h.repository.DeleteService(r.PathValue("id"))
	})
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) launchSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := h.manager.LaunchSettings(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, ops.ErrNotFound) || errors.Is(err, ops.ErrConflict) {
			h.inventoryMutationError(w, err)
		} else {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *handler) saveLaunchArgs(w http.ResponseWriter, r *http.Request) {
	var args *ops.LaunchArgs
	if r.Method == http.MethodPut {
		args = &ops.LaunchArgs{}
		if err := decodeJSONWithLimit(w, r, args, 256<<10); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON request")
			return
		}
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	if err := h.manager.SetLaunchArgs(r.PathValue("id"), args, h.repository.SetLaunchArgs); err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) saveLogSettings(w http.ResponseWriter, r *http.Request) {
	var body ops.LogSettings
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	settings, err := h.manager.SetLogSettings(r.Context(), r.PathValue("id"), body, h.repository.SetLogSettings)
	if err != nil {
		h.inventoryMutationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *handler) refreshInventory() error {
	inventory, err := h.repository.Inventory()
	if err != nil {
		return err
	}
	return h.manager.ReplaceInventory(inventory)
}

func (h *handler) inventoryMutationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ops.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ops.ErrAlreadyExists), errors.Is(err, ops.ErrGroupNotEmpty), errors.Is(err, ops.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ops.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "inventory operation failed")
	}
}

func validateReadableScript(path string) error {
	if !filepath.IsAbs(path) || filepath.Base(path) != "app.sh" {
		return fmt.Errorf("script path must be an absolute app.sh path")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o444 == 0 {
		return fmt.Errorf("script must be a readable regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	openedInfo, statErr := file.Stat()
	closeErr := file.Close()
	if statErr != nil {
		return statErr
	}
	if closeErr != nil {
		return closeErr
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return fmt.Errorf("script changed during validation")
	}
	return nil
}

func (h *handler) serviceAction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		actionRequest
		Jar *ops.JarIdentity `json:"jar"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	if body.Jar != nil {
		if body.Action != "restart" || !validJarPath(body.Jar.Path) || !validJarDigest(body.Jar.SHA256) {
			writeError(w, http.StatusBadRequest, "仅重启可指定启动 JAR 路径和完整 SHA-256")
			return
		}
		job, err := h.manager.StartJarRestart(r.PathValue("id"), *body.Jar)
		h.actionResponse(w, job, err)
		return
	}
	job, err := h.manager.StartService(r.PathValue("id"), body.Action)
	h.actionResponse(w, job, err)
}

func (h *handler) groupAction(w http.ResponseWriter, r *http.Request) {
	var body actionRequest
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	job, err := h.manager.StartGroup(r.PathValue("id"), body.Action)
	h.actionResponse(w, job, err)
}

type actionRequest struct {
	Action string `json:"action"`
}

func (h *handler) actionResponse(w http.ResponseWriter, job ops.Job, err error) {
	if err != nil {
		switch {
		case errors.Is(err, ops.ErrNotFound):
			writeError(w, http.StatusNotFound, "service or group not found")
		case errors.Is(err, ops.ErrConflict):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, ops.ErrEmptyGroup):
			writeError(w, http.StatusConflict, err.Error())
		case strings.Contains(err.Error(), "unsupported action"):
			writeError(w, http.StatusBadRequest, "action must be start, stop, or restart")
		default:
			writeError(w, http.StatusInternalServerError, "could not start operation")
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"jobId": job.ID})
}

func (h *handler) job(w http.ResponseWriter, r *http.Request) {
	job, ok := h.manager.Job(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (h *handler) jobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"jobs": h.manager.Jobs()})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	return decodeJSONWithLimit(w, r, target, 4096)
}

func decodeJSONWithLimit(w http.ResponseWriter, r *http.Request, target any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("request must contain one JSON value")
		}
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
