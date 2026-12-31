package web

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"jarops/internal/ops"

	"golang.org/x/sys/unix"
)

const (
	frontendBusyMessage        = "已有前端发布、还原或文件保存任务正在进行，请稍后重试"
	frontendRelativeDist       = "front/dist"
	frontendDirName            = "front"
	frontendDistName           = "dist"
	maxFrontendZipEntries      = 20000
	maxFrontendExpandedBytes   = 1 << 30
	maxFrontendSingleFileBytes = 512 << 20
	maxFrontendBackups         = 20
)

type frontendError struct {
	status  int
	message string
}

func (e frontendError) Error() string { return e.message }

type frontendBackupInfo struct {
	Name     string    `json:"name"`
	Modified time.Time `json:"modified"`
}

type frontendTargetSummary struct {
	Kind          string     `json:"kind"`
	TargetID      string     `json:"targetId"`
	ServiceID     string     `json:"serviceId,omitempty"`
	CustomID      string     `json:"customId,omitempty"`
	ServiceName   string     `json:"serviceName,omitempty"`
	Name          string     `json:"name"`
	GroupID       string     `json:"groupId,omitempty"`
	GroupName     string     `json:"groupName,omitempty"`
	AppDir        string     `json:"appDir,omitempty"`
	Dir           string     `json:"dir"`
	DirCustomized bool       `json:"dirCustomized,omitempty"`
	AccessURL     string     `json:"accessUrl,omitempty"`
	RelativePath  string     `json:"relativePath,omitempty"`
	DistExists    bool       `json:"distExists"`
	DistModified  *time.Time `json:"distModified,omitempty"`
}

type frontendTargetInfo struct {
	frontendTargetSummary
	FileCount      int                  `json:"fileCount"`
	Size           int64                `json:"size"`
	Backups        []frontendBackupInfo `json:"backups"`
	MaxUploadBytes int64                `json:"maxUploadBytes"`
}

type frontendDeployResult struct {
	Kind         string    `json:"kind"`
	ServiceID    string    `json:"serviceId,omitempty"`
	CustomID     string    `json:"customId,omitempty"`
	Path         string    `json:"path"`
	Dir          string    `json:"dir"`
	Backup       string    `json:"backup,omitempty"`
	RestoredFrom string    `json:"restoredFrom,omitempty"`
	Files        int       `json:"files"`
	Size         int64     `json:"size"`
	ZipSize      int64     `json:"zipSize"`
	SHA256       string    `json:"sha256"`
	DeployedAt   time.Time `json:"deployedAt"`
	Pruned       int       `json:"pruned"`
	Warning      string    `json:"warning,omitempty"`
}

// frontendDeployTarget 描述一次发布的落盘目标：内置应用固定为 <应用目录>/front/dist，
// 手动地址为登记时校验过的绝对目录。
type frontendDeployTarget struct {
	Kind        string
	ServiceID   string
	CustomID    string
	Name        string
	Dir         string
	DisplayPath string
	AppDir      string
}

func (t frontendDeployTarget) key() string {
	if t.Kind == "custom" {
		return "custom:" + t.CustomID
	}
	return "service:" + t.ServiceID
}

func serviceFrontendDir(service ops.Service) string {
	return filepath.Join(service.AppDir, frontendDirName, frontendDistName)
}

func applyFrontendDistState(summary *frontendTargetSummary) {
	if info, err := os.Lstat(summary.Dir); err == nil && info.IsDir() {
		summary.DistExists = true
		modified := info.ModTime().UTC()
		summary.DistModified = &modified
	}
}

func frontendSummary(service ops.Service, groupID, groupName, dir string) frontendTargetSummary {
	if dir == "" {
		dir = serviceFrontendDir(service)
	}
	summary := frontendTargetSummary{
		Kind:          "service",
		TargetID:      service.ID,
		ServiceID:     service.ID,
		ServiceName:   service.Name,
		Name:          service.Name,
		GroupID:       groupID,
		GroupName:     groupName,
		AppDir:        service.AppDir,
		Dir:           dir,
		DirCustomized: dir != serviceFrontendDir(service),
		RelativePath:  frontendRelativeDist,
	}
	applyFrontendDistState(&summary)
	return summary
}

func effectiveServiceFrontendDir(service ops.Service, settings map[string]ops.FrontendServiceSetting) string {
	if setting, ok := settings[service.ID]; ok && setting.Dir != "" {
		return setting.Dir
	}
	return serviceFrontendDir(service)
}

func (h *handler) serviceFrontendSettings() (map[string]ops.FrontendServiceSetting, error) {
	if h.repository == nil {
		return map[string]ops.FrontendServiceSetting{}, nil
	}
	return h.repository.ListFrontendServiceSettings()
}

func (h *handler) effectiveServiceDirAndDisplay(service ops.Service) (string, string, error) {
	settings, err := h.serviceFrontendSettings()
	if err != nil {
		return "", "", err
	}
	dir := effectiveServiceFrontendDir(service, settings)
	if dir == serviceFrontendDir(service) {
		return dir, frontendRelativeDist, nil
	}
	return dir, dir, nil
}

func customFrontendSummary(target ops.FrontendTarget) frontendTargetSummary {
	summary := frontendTargetSummary{
		Kind:      "custom",
		TargetID:  target.ID,
		CustomID:  target.ID,
		Name:      target.Name,
		Dir:       target.Dir,
		AccessURL: target.AccessURL,
	}
	applyFrontendDistState(&summary)
	return summary
}

func (h *handler) frontendTargets(w http.ResponseWriter, r *http.Request) {
	targets := make([]frontendTargetSummary, 0)
	excluded := make([]frontendTargetSummary, 0)
	settings, err := h.serviceFrontendSettings()
	if err != nil {
		log.Printf("list frontend service settings: %v", err)
		writeError(w, http.StatusInternalServerError, "无法读取前端目录设置")
		return
	}
	for _, group := range h.manager.Groups() {
		for _, service := range h.manager.ServicesInGroup(group) {
			if service.AppDir == "" {
				continue
			}
			summary := frontendSummary(service, group.ID, group.Name, effectiveServiceFrontendDir(service, settings))
			if setting, ok := settings[service.ID]; ok {
				summary.AccessURL = setting.AccessURL
				if setting.Hidden {
					excluded = append(excluded, summary)
					continue
				}
			}
			targets = append(targets, summary)
		}
	}
	if h.repository != nil {
		customs, err := h.repository.ListFrontendTargets()
		if err != nil {
			log.Printf("list frontend targets: %v", err)
			writeError(w, http.StatusInternalServerError, "无法读取手动添加的前端地址")
			return
		}
		for _, custom := range customs {
			targets = append(targets, customFrontendSummary(custom))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": targets, "excluded": excluded, "maxUploadBytes": h.maxFrontendUploadBytes()})
}

func (h *handler) frontendInfo(w http.ResponseWriter, r *http.Request) {
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "应用不存在")
		return
	}
	if service.AppDir == "" {
		writeError(w, http.StatusConflict, "仅内置管理的应用支持前端发布")
		return
	}
	groupName := ""
	for _, group := range h.manager.Groups() {
		if group.ID == service.GroupID {
			groupName = group.Name
			break
		}
	}
	settings, err := h.serviceFrontendSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端目录设置失败")
		return
	}
	summary := frontendSummary(service, service.GroupID, groupName, effectiveServiceFrontendDir(service, settings))
	summary.AccessURL = settings[service.ID].AccessURL
	writeJSON(w, http.StatusOK, h.buildFrontendInfo(summary))
}

func (h *handler) buildFrontendInfo(summary frontendTargetSummary) frontendTargetInfo {
	info := frontendTargetInfo{
		frontendTargetSummary: summary,
		Backups:               listFrontendBackups(filepath.Dir(summary.Dir), filepath.Base(summary.Dir)),
		MaxUploadBytes:        h.maxFrontendUploadBytes(),
	}
	if info.DistExists {
		_ = filepath.WalkDir(summary.Dir, func(_ string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if entry.Type().IsRegular() {
				if fileInfo, infoErr := entry.Info(); infoErr == nil {
					info.FileCount++
					info.Size += fileInfo.Size()
				}
			}
			return nil
		})
	}
	return info
}

func (h *handler) maxFrontendUploadBytes() int64 {
	limit := h.config.Server.MaxUploadBytes
	if limit <= 0 {
		limit = ops.DefaultMaxUploadBytes
	}
	return limit
}

func listFrontendBackups(parentDir, base string) []frontendBackupInfo {
	backups := make([]frontendBackupInfo, 0)
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return backups
	}
	for _, entry := range entries {
		if !entry.IsDir() || !isFrontendBackupName(base, entry.Name()) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		backups = append(backups, frontendBackupInfo{Name: entry.Name(), Modified: info.ModTime().UTC()})
	}
	sort.Slice(backups, func(i, j int) bool { return backups[i].Name > backups[j].Name })
	return backups
}

// isFrontendBackupName 匹配 <目录名>YYYYMMDDHHMMSS 以及同秒冲突时的 -2 后缀。
func isFrontendBackupName(base, name string) bool {
	if base == "" || !strings.HasPrefix(name, base) {
		return false
	}
	rest := strings.TrimPrefix(name, base)
	if len(rest) < 14 {
		return false
	}
	for _, r := range rest[:14] {
		if r < '0' || r > '9' {
			return false
		}
	}
	if len(rest) == 14 {
		return true
	}
	if !strings.HasPrefix(rest[14:], "-") {
		return false
	}
	for _, r := range rest[15:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(rest) > 15
}

func (h *handler) deployFrontend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	service, ok := h.manager.Service(id)
	if !ok {
		writeError(w, http.StatusNotFound, "应用不存在")
		return
	}
	if service.AppDir == "" {
		writeError(w, http.StatusConflict, "仅内置管理的应用支持前端发布")
		return
	}
	dir, displayPath, err := h.effectiveServiceDirAndDisplay(service)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端目录设置失败")
		return
	}
	h.runFrontendDeploy(w, r, frontendDeployTarget{
		Kind:        "service",
		ServiceID:   service.ID,
		Name:        service.Name,
		Dir:         dir,
		DisplayPath: displayPath,
		AppDir:      service.AppDir,
	})
}

func (h *handler) runFrontendDeploy(w http.ResponseWriter, r *http.Request, target frontendDeployTarget) {
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	limit := h.maxFrontendUploadBytes()
	if r.ContentLength > limit+jarMultipartOverhead {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("前端 ZIP 超过上传上限（%d MiB），请调整 server.max_upload_bytes 或选择较小的文件", limit>>20))
		return
	}
	result, err := h.installFrontend(w, r, target, limit)
	if err != nil {
		failure := frontendFailure(err)
		log.Printf("frontend deploy target=%q bytes=%d status=%d error=%v", target.key(), result.ZipSize, failure.status, err)
		writeError(w, failure.status, failure.message)
		return
	}
	log.Printf("frontend deploy target=%q path=%q backup=%q files=%d bytes=%d zip=%d sha256=%s", target.key(), result.Path, result.Backup, result.Files, result.Size, result.ZipSize, result.SHA256)
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) installFrontend(w http.ResponseWriter, r *http.Request, target frontendDeployTarget, limit int64) (frontendDeployResult, error) {
	var result frontendDeployResult
	parentPath := filepath.Dir(target.Dir)
	base := filepath.Base(target.Dir)
	var parent *os.File
	var err error
	// 默认位置才允许自动创建 <appDir>/front；改过的自定义目录必须走自身上级目录句柄。
	if target.Kind == "service" && parentPath == filepath.Join(target.AppDir, frontendDirName) {
		parent, err = openOrCreateFrontendDir(target.AppDir)
	} else {
		parent, err = openFrontendParentDir(parentPath)
	}
	if err != nil {
		return result, err
	}
	defer parent.Close()
	parentFD := int(parent.Fd())
	available, err := jarDiskBudget(parentFD)
	if err != nil {
		return result, err
	}
	if min(r.ContentLength, limit) > available {
		return result, errJarDiskSpace
	}

	upload, err := openJarTemp(parentFD)
	if err != nil {
		return result, fmt.Errorf("无法在前端目录创建上传临时文件: %w", err)
	}
	uploadName := filepath.Base(upload.Name())
	defer func() {
		upload.Close()
		_ = unix.Unlinkat(parentFD, uploadName, 0)
	}()
	size, digest, err := receiveFrontendZip(w, r, upload, limit, available)
	if err != nil {
		return result, err
	}
	result.ZipSize, result.SHA256 = size, digest
	if err := upload.Sync(); err != nil {
		return result, fmt.Errorf("无法写入上传的 ZIP: %w", err)
	}

	stagingName, stagingDir, err := mkdirFrontendTempDir(parentFD, "frontend")
	if err != nil {
		return result, fmt.Errorf("无法在前端目录创建临时目录: %w", err)
	}
	stagingPath := filepath.Join(parentPath, stagingName)
	defer func() {
		stagingDir.Close()
		_ = os.RemoveAll(stagingPath)
	}()
	files, expanded, err := extractFrontendZip(r.Context(), upload, size, stagingPath)
	if err != nil {
		return result, err
	}
	if err := normalizeFrontendTree(stagingPath); err != nil {
		return result, err
	}
	if err := unix.Fchmod(int(stagingDir.Fd()), 0o755); err != nil {
		return result, fmt.Errorf("无法设置新前端目录权限: %w", err)
	}

	backupName, targetExists, err := commitFrontendDirSwap(parentFD, parentPath, base, stagingName)
	if err != nil {
		return result, err
	}
	result.Kind = target.Kind
	result.ServiceID = target.ServiceID
	result.CustomID = target.CustomID
	result.Path = target.DisplayPath
	result.Dir = target.Dir
	if targetExists {
		result.Backup = backupName
	}
	result.Files, result.Size = files, expanded
	result.DeployedAt = time.Now().UTC()
	if err := unix.Fsync(parentFD); err != nil {
		return result, frontendError{http.StatusInternalServerError, "前端文件已更新，但无法确认磁盘同步完成，请检查目录状态"}
	}
	if targetExists {
		pruned, pruneErr := pruneFrontendBackups(parentPath, base, maxFrontendBackups, backupName)
		result.Pruned = pruned
		if pruneErr != nil {
			log.Printf("frontend backup prune target=%q dir=%q error=%v", target.key(), parentPath, pruneErr)
			result.Warning = "前端已更新，但清理超出保留数量的历史版本失败，请到服务器核对目标目录。"
		}
	}
	return result, nil
}

func frontendDirExists(parentFD int, base string) (bool, error) {
	var stat unix.Stat_t
	err := unix.Fstatat(parentFD, base, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("无法读取目标前端目录: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false, frontendError{http.StatusConflict, "目标前端路径不是普通目录，无法自动备份，请先在服务器上核对"}
	}
	return true, nil
}

// pruneFrontendBackups 保留最新的 keep 个 <目录名><时间戳> 备份，并无条件保护所有 protect 项。
// 先放保护项再按名称顺序补足剩余名额，即使发生 NTP 回拨或未来时间戳目录，受保护备份也不会被误删。
func pruneFrontendBackups(parentDir, base string, keep int, protect ...string) (int, error) {
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return 0, err
	}
	names := make([]string, 0, len(entries))
	existing := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && isFrontendBackupName(base, entry.Name()) {
			names = append(names, entry.Name())
			existing[entry.Name()] = true
		}
	}
	sort.Slice(names, func(i, j int) bool { return names[i] > names[j] })
	keepSet := make(map[string]bool, keep+len(protect))
	for _, name := range protect {
		if name != "" && existing[name] {
			keepSet[name] = true
		}
	}
	for _, name := range names {
		if len(keepSet) >= keep {
			break
		}
		keepSet[name] = true
	}
	removed := 0
	var firstErr error
	for _, name := range names {
		if keepSet[name] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(parentDir, name)); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", name, err)
			}
			continue
		}
		removed++
	}
	if removed > 0 {
		if dir, err := os.Open(parentDir); err == nil {
			_ = dir.Sync()
			dir.Close()
		}
	}
	return removed, firstErr
}

func openOrCreateFrontendDir(appDir string) (*os.File, error) {
	front, _, err := openAppDir(appDir, frontendDirName)
	if err == nil {
		return front, nil
	}
	if !errors.Is(err, unix.ENOENT) {
		return nil, frontendError{http.StatusConflict, "应用目录下的 front 不是可访问的普通目录，请先在服务器上核对"}
	}
	root, _, rootErr := openAppDir(appDir, ".")
	if rootErr != nil {
		return nil, frontendError{http.StatusConflict, "应用目录不存在或不可访问"}
	}
	defer root.Close()
	if mkErr := unix.Mkdirat(int(root.Fd()), frontendDirName, 0o755); mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
		return nil, fmt.Errorf("无法创建 front 目录: %w", mkErr)
	}
	if syncErr := unix.Fsync(int(root.Fd())); syncErr != nil {
		return nil, syncErr
	}
	front, _, err = openAppDir(appDir, frontendDirName)
	if err != nil {
		return nil, frontendError{http.StatusConflict, "无法打开应用目录下的 front 目录"}
	}
	if chmodErr := unix.Fchmod(int(front.Fd()), 0o755); chmodErr != nil {
		front.Close()
		return nil, fmt.Errorf("无法设置 front 目录权限: %w", chmodErr)
	}
	return front, nil
}

func openFrontendParentDir(parentPath string) (*os.File, error) {
	clean := filepath.Clean(parentPath)
	if !filepath.IsAbs(clean) || clean == "/" {
		return nil, frontendError{http.StatusBadRequest, "前端目录不能是根目录"}
	}
	rel := strings.TrimPrefix(clean, "/")
	parent, _, err := openAppDir("/", rel)
	if err != nil {
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			return nil, err
		}
		return nil, frontendError{http.StatusConflict, "目标前端目录的上级目录不存在或不可访问"}
	}
	return parent, nil
}

func chooseFrontendBackupName(parentFD int, base string) (string, error) {
	stamp := time.Now().Format("20060102150405")
	for attempt := 1; attempt <= 1000; attempt++ {
		name := base + stamp
		if attempt > 1 {
			name = fmt.Sprintf("%s%s-%d", base, stamp, attempt)
		}
		var stat unix.Stat_t
		err := unix.Fstatat(parentFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("无法检查备份目录名: %w", err)
		}
	}
	return "", frontendError{http.StatusConflict, "同一秒内的备份目录过多，请稍后重试"}
}

func receiveFrontendZip(w http.ResponseWriter, r *http.Request, temp *os.File, limit, available int64) (int64, string, error) {
	tooLarge := frontendError{http.StatusRequestEntityTooLarge, fmt.Sprintf("前端 ZIP 超过上传上限（%d MiB），请调整 server.max_upload_bytes 或选择较小的文件", limit>>20)}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return 0, "", frontendError{http.StatusBadRequest, "请使用 multipart/form-data 上传前端 ZIP"}
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(jarUploadIdleTimeout)); err == nil {
		defer controller.SetReadDeadline(time.Time{})
		r.Body = jarIdleBody{ReadCloser: r.Body, controller: controller}
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit+jarMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return 0, "", frontendError{http.StatusBadRequest, "请使用 multipart/form-data 上传前端 ZIP"}
	}
	part, err := reader.NextRawPart()
	if err != nil {
		return 0, "", frontendMultipartError(err, limit)
	}
	if part.FormName() != "file" || !strings.EqualFold(filepath.Ext(part.FileName()), ".zip") ||
		part.Header.Get("Content-Transfer-Encoding") != "" {
		return 0, "", frontendError{http.StatusBadRequest, "请选择一个 .zip 文件并使用 file 字段上传"}
	}
	hash := sha256.New()
	limited := &io.LimitedReader{R: jarContextReader{r.Context(), part}, N: min(limit, available) + 1}
	size, err := io.Copy(io.MultiWriter(temp, hash), limited)
	if err != nil {
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			return 0, "", fmt.Errorf("无法写入前端 ZIP: %w", err)
		}
		return 0, "", frontendMultipartError(err, limit)
	}
	if size > limit {
		return 0, "", tooLarge
	}
	if size > available {
		return 0, "", errJarDiskSpace
	}
	if _, err := reader.NextRawPart(); err != io.EOF {
		if err != nil {
			return 0, "", frontendMultipartError(err, limit)
		}
		return 0, "", frontendError{http.StatusBadRequest, "每次只能上传一个 ZIP 文件"}
	}
	if _, err := io.Copy(io.Discard, jarContextReader{r.Context(), r.Body}); err != nil {
		return 0, "", frontendMultipartError(err, limit)
	}
	return size, hex.EncodeToString(hash.Sum(nil)), nil
}

func frontendMultipartError(err error, limit int64) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return frontendError{http.StatusRequestEntityTooLarge, fmt.Sprintf("前端 ZIP 超过上传上限（%d MiB），请调整 server.max_upload_bytes 或选择较小的文件", limit>>20)}
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return frontendError{http.StatusRequestTimeout, "上传已超时，请检查连接后重试"}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return frontendError{http.StatusBadRequest, "上传已取消，请重试"}
	}
	return frontendError{http.StatusBadRequest, "未收到完整的 ZIP 文件，请检查连接和上传表单后重试"}
}

type frontendZipEntry struct {
	file *zip.File
	name string
}

func extractFrontendZip(ctx context.Context, zipFile *os.File, size int64, staging string) (int, int64, error) {
	invalid := frontendError{http.StatusBadRequest, "上传的文件不是有效的 ZIP 压缩包"}
	archive, err := zip.NewReader(zipFile, size)
	if err != nil {
		return 0, 0, invalid
	}
	if len(archive.File) > maxFrontendZipEntries {
		return 0, 0, frontendError{http.StatusBadRequest, fmt.Sprintf("ZIP 内文件数量超过上限（%d 个）", maxFrontendZipEntries)}
	}
	entries := make([]frontendZipEntry, 0, len(archive.File))
	var total uint64
	for _, file := range archive.File {
		name := strings.ReplaceAll(file.Name, "\\", "/")
		for strings.HasPrefix(name, "./") {
			name = name[2:]
		}
		if name == "" || name == "." {
			continue
		}
		if strings.HasPrefix(name, "__MACOSX/") {
			continue
		}
		mode := file.Mode()
		if file.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue
		}
		if mode&os.ModeSymlink != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			return 0, 0, frontendError{http.StatusBadRequest, "ZIP 中包含链接或特殊文件，无法发布：" + name}
		}
		clean, ok := cleanFrontendZipName(name)
		if !ok {
			return 0, 0, frontendError{http.StatusBadRequest, "ZIP 中包含不安全的路径：" + name}
		}
		if file.UncompressedSize64 > maxFrontendSingleFileBytes {
			return 0, 0, frontendError{http.StatusRequestEntityTooLarge, "ZIP 中单个文件过大：" + clean}
		}
		total += file.UncompressedSize64
		if total > maxFrontendExpandedBytes {
			return 0, 0, frontendError{http.StatusRequestEntityTooLarge, fmt.Sprintf("ZIP 解压后内容超过上限（%d MiB）", maxFrontendExpandedBytes>>20)}
		}
		entries = append(entries, frontendZipEntry{file: file, name: clean})
	}
	prefix, ok := detectFrontendRoot(entries)
	if !ok {
		return 0, 0, frontendError{http.StatusBadRequest, "ZIP 中未找到 index.html，请上传 dist 目录的打包文件（根目录或 dist/ 目录下需包含 index.html）"}
	}
	type outputEntry struct {
		file *zip.File
		rel  string
	}
	outputs := make([]outputEntry, 0, len(entries))
	fileSet := make(map[string]bool, len(entries))
	dirSet := map[string]bool{"": true}
	for _, entry := range entries {
		if prefix != "" && !strings.HasPrefix(entry.name, prefix) {
			continue
		}
		rel := strings.TrimPrefix(entry.name, prefix)
		if rel == "" {
			continue
		}
		if fileSet[rel] || dirSet[rel] {
			return 0, 0, frontendError{http.StatusBadRequest, "ZIP 中包含重复或冲突的文件路径：" + rel}
		}
		for parent := path.Dir(rel); parent != "." && parent != ""; parent = path.Dir(parent) {
			if fileSet[parent] {
				return 0, 0, frontendError{http.StatusBadRequest, "ZIP 中包含冲突的文件与目录路径：" + parent}
			}
			dirSet[parent] = true
		}
		fileSet[rel] = true
		outputs = append(outputs, outputEntry{file: entry.file, rel: rel})
	}
	var written int64
	for _, output := range outputs {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		source, err := output.file.Open()
		if err != nil {
			return 0, 0, frontendError{http.StatusBadRequest, "无法读取 ZIP 内的文件：" + output.rel}
		}
		target := filepath.Join(staging, filepath.FromSlash(output.rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			source.Close()
			return 0, 0, fmt.Errorf("无法创建前端子目录: %w", err)
		}
		dest, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			source.Close()
			return 0, 0, fmt.Errorf("无法写入前端文件: %w", err)
		}
		count, copyErr := io.Copy(dest, io.LimitReader(jarContextReader{ctx, source}, int64(output.file.UncompressedSize64)+1))
		sourceErr := source.Close()
		closeErr := dest.Close()
		if copyErr != nil {
			if ctx.Err() != nil {
				return 0, 0, ctx.Err()
			}
			var pathErr *os.PathError
			if errors.As(copyErr, &pathErr) || errors.Is(copyErr, unix.ENOSPC) || errors.Is(copyErr, unix.EDQUOT) {
				return 0, 0, copyErr
			}
			return 0, 0, frontendError{http.StatusBadRequest, "ZIP 内容损坏或无法解压：" + output.rel}
		}
		if sourceErr != nil || closeErr != nil {
			return 0, 0, fmt.Errorf("无法保存前端文件: %w", errors.Join(sourceErr, closeErr))
		}
		if count != int64(output.file.UncompressedSize64) {
			return 0, 0, frontendError{http.StatusBadRequest, "ZIP 内容与声明大小不一致：" + output.rel}
		}
		written += count
		if written > maxFrontendExpandedBytes {
			return 0, 0, frontendError{http.StatusRequestEntityTooLarge, fmt.Sprintf("ZIP 解压后内容超过上限（%d MiB）", maxFrontendExpandedBytes>>20)}
		}
	}
	return len(outputs), written, nil
}

func cleanFrontendZipName(name string) (string, bool) {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) {
		return "", false
	}
	for _, segment := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
		if segment == "" || segment == "." || segment == ".." || strings.Contains(segment, ":") {
			return "", false
		}
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false
	}
	return clean, true
}

// detectFrontendRoot 兼容常见压缩方式：dist 目录内容直接打包、外层带 dist/、外层带 front/dist/ 或单个顶层目录。
func detectFrontendRoot(entries []frontendZipEntry) (string, bool) {
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		names[entry.name] = true
	}
	if names["index.html"] {
		return "", true
	}
	for _, prefix := range []string{"dist/", "front/dist/"} {
		if names[prefix+"index.html"] {
			return prefix, true
		}
	}
	top := ""
	for _, entry := range entries {
		index := strings.IndexByte(entry.name, '/')
		if index <= 0 {
			return "", false
		}
		first := entry.name[:index]
		if top == "" {
			top = first
		} else if top != first {
			return "", false
		}
	}
	if top != "" && names[top+"/index.html"] {
		return top + "/", true
	}
	return "", false
}

func normalizeFrontendTree(root string) error {
	return filepath.WalkDir(root, func(target string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Chmod(target, 0o755)
		}
		if entry.Type().IsRegular() {
			return os.Chmod(target, 0o644)
		}
		return nil
	})
}

// commitFrontendDirSwap 把当前 base 目录改名为新备份，再把 staging 原子改名为 base；
// 第二步失败时把旧目录改回原名，尽量保持现场不变。调用方负责 staging 权限与后续 Fsync/清理。
func commitFrontendDirSwap(parentFD int, parentPath, base, staging string) (string, bool, error) {
	targetExists, err := frontendDirExists(parentFD, base)
	if err != nil {
		return "", false, err
	}
	backupName, err := chooseFrontendBackupName(parentFD, base)
	if err != nil {
		return "", false, err
	}
	if targetExists {
		if err := unix.Renameat(parentFD, base, parentFD, backupName); err != nil {
			return "", false, fmt.Errorf("无法备份当前前端目录: %w", err)
		}
	}
	if err := unix.Renameat(parentFD, filepath.Base(staging), parentFD, base); err != nil {
		if targetExists {
			if rollbackErr := unix.Renameat(parentFD, backupName, parentFD, base); rollbackErr != nil {
				return "", false, fmt.Errorf("无法替换前端目录（%v），且恢复旧版本失败（%v），请到服务器核对 %s", err, rollbackErr, parentPath)
			}
		}
		return "", false, fmt.Errorf("无法替换前端目录: %w", err)
	}
	return backupName, targetExists, nil
}

func (h *handler) restoreFrontend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	service, ok := h.manager.Service(id)
	if !ok {
		writeError(w, http.StatusNotFound, "应用不存在")
		return
	}
	if service.AppDir == "" {
		writeError(w, http.StatusConflict, "仅内置管理的应用支持前端发布")
		return
	}
	dir, displayPath, err := h.effectiveServiceDirAndDisplay(service)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端目录设置失败")
		return
	}
	h.runFrontendRestore(w, r, frontendDeployTarget{
		Kind:        "service",
		ServiceID:   service.ID,
		Name:        service.Name,
		Dir:         dir,
		DisplayPath: displayPath,
		AppDir:      service.AppDir,
	})
}

func (h *handler) restoreCustomFrontend(w http.ResponseWriter, r *http.Request) {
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
		log.Printf("read frontend target for restore: %v", err)
		writeError(w, http.StatusInternalServerError, "读取前端地址失败")
		return
	}
	h.runFrontendRestore(w, r, frontendDeployTarget{
		Kind:        "custom",
		CustomID:    target.ID,
		Name:        target.Name,
		Dir:         target.Dir,
		DisplayPath: target.Dir,
	})
}

// ensureFrontendTargetRegistered 必须在持有 frontendMu 时调用：复查手动地址是否已被并发删除。
// 注意这里只读 DB，不获取 frontendTargetsMu，避免与 deleteCustomFrontend 的加锁顺序形成反转。
func (h *handler) ensureFrontendTargetRegistered(target frontendDeployTarget) (int, string) {
	if target.Kind != "custom" {
		return 0, ""
	}
	if h.repository == nil {
		return http.StatusInternalServerError, "前端地址存储不可用"
	}
	latest, err := h.repository.FrontendTarget(target.CustomID)
	if err != nil {
		if errors.Is(err, ops.ErrNotFound) {
			return http.StatusNotFound, "该前端地址已被移除，请刷新列表后重试"
		}
		return http.StatusInternalServerError, "无法确认前端地址状态"
	}
	if latest.Dir != target.Dir {
		return http.StatusConflict, "前端地址目录已变化，请刷新列表后重试"
	}
	return 0, ""
}

func (h *handler) runFrontendRestore(w http.ResponseWriter, r *http.Request, target frontendDeployTarget) {
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	if status, msg := h.ensureFrontendTargetRegistered(target); status != 0 {
		writeError(w, status, msg)
		return
	}
	var body struct {
		Backup string `json:"backup"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求，请指定要还原的历史版本目录名")
		return
	}
	base := filepath.Base(target.Dir)
	backupName := strings.TrimSpace(body.Backup)
	if !isFrontendBackupName(base, backupName) {
		writeError(w, http.StatusBadRequest, "备份目录名无效，请从历史版本列表中选择")
		return
	}
	result, err := h.restoreFrontendBackup(r.Context(), target, backupName)
	if err != nil {
		failure := frontendFailure(err)
		log.Printf("frontend restore target=%q from=%q status=%d error=%v", target.key(), backupName, failure.status, err)
		writeError(w, failure.status, failure.message)
		return
	}
	log.Printf("frontend restore target=%q from=%q backup=%q files=%d bytes=%d", target.key(), result.RestoredFrom, result.Backup, result.Files, result.Size)
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) restoreFrontendBackup(ctx context.Context, target frontendDeployTarget, sourceBackupName string) (frontendDeployResult, error) {
	var result frontendDeployResult
	parentPath := filepath.Dir(target.Dir)
	base := filepath.Base(target.Dir)
	var parent *os.File
	var err error
	// 默认位置使用 <appDir>/front 只读句柄（不创建）；改过目录的应用按自身目录所在上级目录打开。
	if target.Kind == "service" && parentPath == filepath.Join(target.AppDir, frontendDirName) {
		// 还原是只读场景：不调用 openOrCreateFrontendDir，避免在无历史目录时凭空创建 front。
		parent, _, err = openAppDir(target.AppDir, frontendDirName)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
				return result, frontendError{http.StatusNotFound, "前端目录不存在（尚未发布过），无法还原"}
			}
			return result, frontendError{http.StatusConflict, "无法打开应用的 front 目录（不是普通目录或不可访问）"}
		}
	} else {
		parent, err = openFrontendParentDir(parentPath)
		if err != nil {
			return result, err
		}
	}
	defer parent.Close()
	parentFD := int(parent.Fd())
	available, err := jarDiskBudget(parentFD)
	if err != nil {
		return result, err
	}

	// 直接从已打开的父目录 fd 以 O_NOFOLLOW 打开源备份，拒绝符号链接且不受路径改名影响。
	srcFD, err := unix.Openat(parentFD, sourceBackupName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return result, frontendError{http.StatusNotFound, "所选历史版本目录不存在或已被清理，请刷新列表后重试"}
		}
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return result, frontendError{http.StatusConflict, "所选历史版本路径不是普通目录（可能是链接），无法还原"}
		}
		return result, fmt.Errorf("无法打开历史版本目录: %w", err)
	}
	sourceDir := os.NewFile(uintptr(srcFD), sourceBackupName)
	defer sourceDir.Close()

	var indexStat unix.Stat_t
	if err := unix.Fstatat(int(sourceDir.Fd()), "index.html", &indexStat, unix.AT_SYMLINK_NOFOLLOW); err != nil || indexStat.Mode&unix.S_IFMT != unix.S_IFREG || indexStat.Nlink != 1 {
		return result, frontendError{http.StatusBadRequest, "所选历史版本目录缺少有效的 index.html，不能作为前端版本还原"}
	}

	stagingName, stagingDir, err := mkdirFrontendTempDir(parentFD, "frontend-restore")
	if err != nil {
		return result, fmt.Errorf("无法创建还原临时目录: %w", err)
	}
	defer func() {
		stagingDir.Close()
		_ = os.RemoveAll(filepath.Join(parentPath, stagingName))
	}()
	budget := frontendCopyBudget{available: available, buf: make([]byte, 256<<10)}
	if err := copyFrontendTree(ctx, sourceDir, stagingDir, &budget); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return result, frontendError{http.StatusBadRequest, "还原已取消，请重试"}
		}
		return result, err
	}
	if budget.files == 0 {
		return result, frontendError{http.StatusBadRequest, "所选历史版本目录为空，不能还原"}
	}
	stagingPath := filepath.Join(parentPath, stagingName)
	if err := normalizeFrontendTree(stagingPath); err != nil {
		return result, err
	}
	if err := unix.Fchmod(int(stagingDir.Fd()), 0o755); err != nil {
		return result, fmt.Errorf("无法设置还原目录权限: %w", err)
	}

	// 复制全部完成后才替换线上目录；取消连接不影响后续原子提交。
	newBackupName, targetExists, err := commitFrontendDirSwap(parentFD, parentPath, base, stagingName)
	if err != nil {
		return result, err
	}
	result.Kind = target.Kind
	result.ServiceID = target.ServiceID
	result.CustomID = target.CustomID
	result.Path = target.DisplayPath
	result.Dir = target.Dir
	if targetExists {
		result.Backup = newBackupName
	}
	result.RestoredFrom = sourceBackupName
	result.Files = budget.files
	result.Size = budget.bytes
	result.DeployedAt = time.Now().UTC()
	if err := unix.Fsync(parentFD); err != nil {
		return result, frontendError{http.StatusInternalServerError, "历史版本已还原，但无法确认磁盘同步完成，请检查目录状态"}
	}
	if targetExists {
		// 同时保护源备份与刚备份的当前版本，避免非单调时间下任一备份被立刻清理。
		pruned, pruneErr := pruneFrontendBackups(parentPath, base, maxFrontendBackups, newBackupName, sourceBackupName)
		result.Pruned = pruned
		if pruneErr != nil {
			log.Printf("frontend restore prune target=%q dir=%q error=%v", target.key(), parentPath, pruneErr)
			result.Warning = "历史版本已还原，但清理超出保留数量的历史版本失败，请到服务器核对目标目录。"
		}
	}
	return result, nil
}

type frontendCopyBudget struct {
	dirs      int
	files     int
	bytes     int64
	available int64
	buf       []byte
}

func mkdirFrontendTempDir(parentFD int, kind string) (string, *os.File, error) {
	for attempt := 0; attempt < 10; attempt++ {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", nil, err
		}
		name := fmt.Sprintf(".jarops-%s-%x", kind, random[:])
		// 先以 0700 创建，复制/解压完成后再由调用方放开到 0755：半成品或崩溃残留不会对 Web 可读。
		err := unix.Mkdirat(parentFD, name, 0o700)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		fd, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			_ = unix.Unlinkat(parentFD, name, unix.AT_REMOVEDIR)
			return "", nil, err
		}
		return name, os.NewFile(uintptr(fd), name), nil
	}
	return "", nil, fmt.Errorf("临时目录命名冲突过多")
}

// copyFrontendTree 在已打开的源/目标目录句柄间复制：全程 fd 相对（Mkdirat/Openat/Fstatat）+ O_NOFOLLOW，
// 不跟随符号链接、硬链接或特殊文件；文件数与目录数分开限额，并检查总大小与磁盘空间预算。
func copyFrontendTree(ctx context.Context, src, dst *os.File, budget *frontendCopyBudget) error {
	entries, err := src.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("读取历史版本目录失败: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") || strings.ContainsRune(name, 0) {
			return frontendError{http.StatusBadRequest, "历史版本目录包含非法文件名，无法还原"}
		}
		var stat unix.Stat_t
		if err := unix.Fstatat(int(src.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("检查历史版本文件失败: %w", err)
		}
		switch stat.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			budget.dirs++
			if budget.dirs > maxFrontendZipEntries {
				return frontendError{http.StatusRequestEntityTooLarge, fmt.Sprintf("历史版本目录数量超过还原上限（%d 个）", maxFrontendZipEntries)}
			}
			if err := unix.Mkdirat(int(dst.Fd()), name, 0o755); err != nil {
				return fmt.Errorf("创建还原子目录失败: %w", err)
			}
			subSrcFD, err := unix.Openat(int(src.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				return fmt.Errorf("打开历史版本子目录失败: %w", err)
			}
			subDstFD, err := unix.Openat(int(dst.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				unix.Close(subSrcFD)
				return fmt.Errorf("打开还原子目录句柄失败: %w", err)
			}
			subSrc := os.NewFile(uintptr(subSrcFD), name)
			subDst := os.NewFile(uintptr(subDstFD), name)
			subErr := copyFrontendTree(ctx, subSrc, subDst, budget)
			subSrc.Close()
			subDst.Close()
			if subErr != nil {
				return subErr
			}
		case unix.S_IFREG:
			if stat.Nlink != 1 || stat.Size < 0 {
				return frontendError{http.StatusConflict, "历史版本文件链接数异常，无法还原：" + name}
			}
			budget.files++
			if budget.files > maxFrontendZipEntries {
				return frontendError{http.StatusRequestEntityTooLarge, fmt.Sprintf("历史版本文件数量超过还原上限（%d 个）", maxFrontendZipEntries)}
			}
			if uint64(stat.Size) > uint64(maxFrontendSingleFileBytes) || budget.bytes > maxFrontendExpandedBytes-stat.Size {
				return frontendError{http.StatusRequestEntityTooLarge, "历史版本内容超过还原大小上限"}
			}
			budget.bytes += stat.Size
			if budget.bytes > budget.available {
				return errJarDiskSpace
			}
			inFD, err := unix.Openat(int(src.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				return fmt.Errorf("打开历史版本文件失败: %w", err)
			}
			outFD, err := unix.Openat(int(dst.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
			if err != nil {
				unix.Close(inFD)
				return fmt.Errorf("写入还原临时文件失败: %w", err)
			}
			in := os.NewFile(uintptr(inFD), name)
			out := os.NewFile(uintptr(outFD), name)
			copyErr := copyFrontendFileData(ctx, in, out, stat.Size, budget.buf)
			in.Close()
			closeErr := out.Close()
			if copyErr != nil {
				if errors.Is(copyErr, context.Canceled) || errors.Is(copyErr, context.DeadlineExceeded) {
					return copyErr
				}
				return frontendError{http.StatusConflict, "历史版本文件在还原中读取异常：" + name}
			}
			if closeErr != nil {
				return fmt.Errorf("保存还原临时文件失败: %w", closeErr)
			}
		default:
			return frontendError{http.StatusConflict, "历史版本目录包含链接或特殊文件，无法还原：" + name}
		}
	}
	return nil
}

// copyFrontendFileData 按固定大块读写并在块间检查取消信号，避免 32 KB 小块系统调用和 ReadFrom 路径不确定性。
func copyFrontendFileData(ctx context.Context, in, out *os.File, size int64, buf []byte) error {
	if len(buf) == 0 {
		return fmt.Errorf("复制缓冲区为空")
	}
	remaining := size
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := int64(len(buf))
		if remaining < chunk {
			chunk = remaining
		}
		n, err := io.ReadFull(in, buf[:chunk])
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err != nil {
			return io.ErrUnexpectedEOF
		}
		remaining -= int64(n)
	}
	// 检查文件是否在复制期间被外部追加。
	extra, rerr := in.Read(buf[:1])
	if extra > 0 {
		return io.ErrUnexpectedEOF
	}
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return rerr
	}
	return nil
}

func frontendFailure(err error) frontendError {
	var failure frontendError
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, ops.ErrNotFound):
		return frontendError{http.StatusNotFound, "应用不存在"}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return frontendError{http.StatusBadRequest, "上传已取消，请重试"}
	case errors.Is(err, errJarDiskSpace), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return frontendError{http.StatusInsufficientStorage, "磁盘空间不足，请清理目标目录所在磁盘后重试"}
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.EROFS):
		return frontendError{http.StatusInternalServerError, "无法写入前端目录，请检查面板运行账号对目标目录的写权限"}
	default:
		return frontendError{http.StatusInternalServerError, err.Error()}
	}
}

const maxFrontendEditFileBytes = 2 << 20

func (h *handler) resolveFrontendFileTarget(w http.ResponseWriter, r *http.Request, kind string) (frontendDeployTarget, bool) {
	id := r.PathValue("id")
	if kind == "custom" {
		if h.repository == nil {
			writeError(w, http.StatusInternalServerError, "前端地址存储不可用")
			return frontendDeployTarget{}, false
		}
		target, err := h.repository.FrontendTarget(id)
		if err != nil {
			if errors.Is(err, ops.ErrNotFound) {
				writeError(w, http.StatusNotFound, "前端地址不存在")
			} else {
				log.Printf("read frontend target for files: %v", err)
				writeError(w, http.StatusInternalServerError, "读取前端地址失败")
			}
			return frontendDeployTarget{}, false
		}
		return frontendDeployTarget{Kind: "custom", CustomID: target.ID, Name: target.Name, Dir: target.Dir, DisplayPath: target.Dir}, true
	}
	service, ok := h.manager.Service(id)
	if !ok {
		writeError(w, http.StatusNotFound, "应用不存在")
		return frontendDeployTarget{}, false
	}
	if service.AppDir == "" {
		writeError(w, http.StatusConflict, "仅内置管理的应用支持前端发布")
		return frontendDeployTarget{}, false
	}
	dir, displayPath, err := h.effectiveServiceDirAndDisplay(service)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取前端目录设置失败")
		return frontendDeployTarget{}, false
	}
	return frontendDeployTarget{
		Kind: "service", ServiceID: service.ID, Name: service.Name,
		Dir: dir, DisplayPath: displayPath, AppDir: service.AppDir,
	}, true
}

func (h *handler) browseServiceFrontendFiles(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveFrontendFileTarget(w, r, "service")
	if ok {
		browseFrontendFiles(w, r, target)
	}
}

func (h *handler) browseCustomFrontendFiles(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveFrontendFileTarget(w, r, "custom")
	if ok {
		browseFrontendFiles(w, r, target)
	}
}

func (h *handler) saveServiceFrontendFiles(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveFrontendFileTarget(w, r, "service")
	if ok {
		h.saveFrontendFile(w, r, target)
	}
}

func (h *handler) saveCustomFrontendFiles(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveFrontendFileTarget(w, r, "custom")
	if ok {
		h.saveFrontendFile(w, r, target)
	}
}

// browseFrontendFiles 仅在目标前端目录内读取目录或文本文件（openAppFile 逐段 O_NOFOLLOW 防软链接逃逸）。
func browseFrontendFiles(w http.ResponseWriter, r *http.Request, target frontendDeployTarget) {
	root := target.Dir
	relative := r.URL.Query().Get("path")
	file, stat, err := openAppFile(root, relative)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
			writeError(w, http.StatusNotFound, "目录或文件不存在（前端目录可能尚未发布）")
		} else {
			writeError(w, http.StatusBadRequest, "无法访问该路径（不能越出发布目录，也不能是符号链接）")
		}
		return
	}
	defer file.Close()
	if stat.Mode&unix.S_IFMT == unix.S_IFDIR {
		entries, err := file.ReadDir(-1)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "无法读取目录")
			return
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir() != entries[j].IsDir() {
				return entries[i].IsDir()
			}
			return entries[i].Name() < entries[j].Name()
		})
		type entry struct {
			Name      string `json:"name"`
			Directory bool   `json:"directory"`
			Size      int64  `json:"size"`
			Modified  string `json:"modified"`
			Available bool   `json:"available"`
		}
		result := make([]entry, 0, len(entries))
		dirFD := int(file.Fd())
		for _, item := range entries {
			// 与 openAppFile 保持同一套路径规则（如拒绝 .env*），避免列表显示可用但打开被拒。
			if validateAppPath(item.Name()) != nil {
				result = append(result, entry{Name: item.Name(), Directory: item.IsDir(), Available: false})
				continue
			}
			// 直接基于已打开的当前目录 fd 用 Openat 打开，避免每个子项从根目录重新逐段走路径。
			fd, openErr := unix.Openat(dirFD, item.Name(), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if openErr != nil {
				result = append(result, entry{Name: item.Name(), Directory: item.IsDir(), Available: false})
				continue
			}
			var childStat unix.Stat_t
			statErr := unix.Fstat(fd, &childStat)
			unix.Close(fd)
			typ := childStat.Mode & unix.S_IFMT
			if statErr != nil || (typ != unix.S_IFDIR && (typ != unix.S_IFREG || childStat.Nlink != 1)) {
				result = append(result, entry{Name: item.Name(), Directory: item.IsDir(), Available: false})
				continue
			}
			modified := time.Unix(childStat.Mtim.Sec, childStat.Mtim.Nsec).UTC().Format("2006-01-02T15:04:05Z")
			result = append(result, entry{Name: item.Name(), Directory: typ == unix.S_IFDIR, Size: childStat.Size, Modified: modified, Available: true})
		}
		writeJSON(w, http.StatusOK, map[string]any{"type": "directory", "entries": result})
		return
	}
	info, err := file.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法读取文件信息")
		return
	}
	modified := info.ModTime().UTC().Format("2006-01-02T15:04:05Z")
	if stat.Size > maxFrontendEditFileBytes {
		writeJSON(w, http.StatusOK, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": false})
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFrontendEditFileBytes+1))
	if err != nil || len(data) > maxFrontendEditFileBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": false})
		return
	}
	digest := sha256.Sum256(data)
	writeJSON(w, http.StatusOK, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": true, "content": string(data), "version": hex.EncodeToString(digest[:])})
}

var errFrontendOwnerMismatch = errors.New("无法保留原文件属主和属组")

// preserveFileOwnership 尝试把临时文件属主/属组设为原文件的值；非 root chown EPERM 时核对真实属主，
// 不一致则返回 errFrontendOwnerMismatch（在 rename 前中止，避免静默把属主改成面板账号）。
func preserveFileOwnership(fd, uid, gid int) error {
	chownErr := unix.Fchown(fd, uid, gid)
	if chownErr == nil {
		return nil
	}
	if !errors.Is(chownErr, unix.EPERM) && !errors.Is(chownErr, unix.EINVAL) {
		return chownErr
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if int(st.Uid) != uid || int(st.Gid) != gid {
		return fmt.Errorf("%w（%d:%d）", errFrontendOwnerMismatch, uid, gid)
	}
	return nil
}

// saveFrontendFile 直接原子覆盖已有文本文件（按需求不生成历史备份），用 If-Match 防止覆盖外部修改。
func (h *handler) saveFrontendFile(w http.ResponseWriter, r *http.Request, target frontendDeployTarget) {
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, frontendBusyMessage)
		return
	}
	defer h.frontendMu.Unlock()
	if status, msg := h.ensureFrontendTargetRegistered(target); status != 0 {
		writeError(w, status, msg)
		return
	}
	relative := r.URL.Query().Get("path")
	if relative == "" || relative == "." || validateAppPath(relative) != nil {
		writeError(w, http.StatusBadRequest, "文件路径无效")
		return
	}
	expectedVersion := r.Header.Get("If-Match")
	if expectedVersion == "" {
		writeError(w, http.StatusPreconditionRequired, "缺少文件版本信息，请重新打开文件后再保存")
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 8*maxFrontendEditFileBytes); err != nil {
		writeError(w, http.StatusBadRequest, "无效请求")
		return
	}
	data := []byte(body.Content)
	if len(data) > maxFrontendEditFileBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "文件超过 2 MiB，不支持在线修改")
		return
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		writeError(w, http.StatusBadRequest, "只能保存 UTF-8 文本文件")
		return
	}

	root := target.Dir
	parentRel := filepath.ToSlash(filepath.Dir(relative))
	fileName := filepath.Base(relative)
	parentDir, _, err := openAppDir(root, parentRel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
			writeError(w, http.StatusNotFound, "目标文件不存在或已被替换")
		} else {
			writeError(w, http.StatusBadRequest, "目标文件路径不可访问")
		}
		return
	}
	defer parentDir.Close()
	parentFD := int(parentDir.Fd())

	fd, err := unix.Openat(parentFD, fileName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			writeError(w, http.StatusNotFound, "文件不存在，无法保存")
		} else {
			writeError(w, http.StatusBadRequest, "无法打开目标文件（不能是符号链接）")
		}
		return
	}
	existing := os.NewFile(uintptr(fd), fileName)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || stat.Size > maxFrontendEditFileBytes {
		existing.Close()
		writeError(w, http.StatusBadRequest, "只能修改 2 MiB 以内的普通文本文件")
		return
	}
	original, err := io.ReadAll(io.LimitReader(existing, maxFrontendEditFileBytes+1))
	existing.Close()
	if err != nil || len(original) > maxFrontendEditFileBytes {
		writeError(w, http.StatusInternalServerError, "无法读取原文件内容")
		return
	}
	sum := sha256.Sum256(original)
	if hex.EncodeToString(sum[:]) != expectedVersion {
		writeError(w, http.StatusPreconditionFailed, "文件已在服务器上发生变化，请重新加载后再保存")
		return
	}

	temp, err := openJarTemp(parentFD)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法创建临时文件，请检查目录写权限")
		return
	}
	tempName := filepath.Base(temp.Name())
	defer unix.Unlinkat(parentFD, tempName, 0)
	// 继承原文件的属主与权限，避免 nginx 因属主/权限变化读不到新文件。
	uid := int(stat.Uid)
	gid := int(stat.Gid)
	mode := uint32(stat.Mode & 0o7777)

	err = preserveFileOwnership(int(temp.Fd()), uid, gid)
	if err == nil {
		_, err = temp.Write(data)
	}
	if err == nil {
		err = temp.Sync()
	}
	if err == nil {
		err = unix.Fchmod(int(temp.Fd()), mode)
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = unix.Renameat(parentFD, tempName, parentFD, fileName)
	}
	if err == nil {
		err = unix.Fsync(parentFD)
	}
	if err != nil {
		if errors.Is(err, errFrontendOwnerMismatch) {
			writeError(w, http.StatusForbidden, err.Error()+"，为避免静默修改文件属主已中止保存，请用原文件属主账号运行面板或以 root 运行")
		} else if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			writeError(w, http.StatusForbidden, "没有写入权限，请检查面板运行账号对该目录的写权限")
		} else {
			writeError(w, http.StatusInternalServerError, "保存文件失败，请检查磁盘空间与目录权限")
		}
		return
	}
	newSum := sha256.Sum256(data)
	modified := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	if latest, _, openErr := openAppFile(root, relative); openErr == nil {
		if latestInfo, statErr := latest.Stat(); statErr == nil {
			modified = latestInfo.ModTime().UTC().Format("2006-01-02T15:04:05Z")
		}
		latest.Close()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type": "file", "size": len(data), "modified": modified,
		"preview": true, "content": body.Content, "version": hex.EncodeToString(newSum[:]),
	})
}
