package web

import (
	"archive/zip"
	"context"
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

	"jarops/internal/ops"

	"golang.org/x/sys/unix"
)

const (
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
	ServiceID    string     `json:"serviceId"`
	ServiceName  string     `json:"serviceName"`
	GroupID      string     `json:"groupId"`
	GroupName    string     `json:"groupName"`
	AppDir       string     `json:"appDir"`
	RelativePath string     `json:"relativePath"`
	DistExists   bool       `json:"distExists"`
	DistModified *time.Time `json:"distModified,omitempty"`
}

type frontendTargetInfo struct {
	frontendTargetSummary
	FileCount      int                  `json:"fileCount"`
	Size           int64                `json:"size"`
	Backups        []frontendBackupInfo `json:"backups"`
	MaxUploadBytes int64                `json:"maxUploadBytes"`
}

type frontendDeployResult struct {
	ServiceID    string    `json:"serviceId"`
	Path         string    `json:"path"`
	AbsolutePath string    `json:"absolutePath"`
	Backup       string    `json:"backup,omitempty"`
	Files        int       `json:"files"`
	Size         int64     `json:"size"`
	ZipSize      int64     `json:"zipSize"`
	SHA256       string    `json:"sha256"`
	DeployedAt   time.Time `json:"deployedAt"`
	Pruned       int       `json:"pruned"`
	Warning      string    `json:"warning,omitempty"`
}

func frontendSummary(service ops.Service, groupID, groupName string) frontendTargetSummary {
	summary := frontendTargetSummary{
		ServiceID:    service.ID,
		ServiceName:  service.Name,
		GroupID:      groupID,
		GroupName:    groupName,
		AppDir:       service.AppDir,
		RelativePath: frontendRelativeDist,
	}
	distPath := filepath.Join(service.AppDir, frontendDirName, frontendDistName)
	if info, err := os.Lstat(distPath); err == nil && info.IsDir() {
		summary.DistExists = true
		modified := info.ModTime().UTC()
		summary.DistModified = &modified
	}
	return summary
}

func (h *handler) frontendTargets(w http.ResponseWriter, r *http.Request) {
	targets := make([]frontendTargetSummary, 0)
	for _, group := range h.manager.Groups() {
		for _, service := range h.manager.ServicesInGroup(group) {
			if service.AppDir == "" {
				continue
			}
			targets = append(targets, frontendSummary(service, group.ID, group.Name))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": targets})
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
	info := frontendTargetInfo{
		frontendTargetSummary: frontendSummary(service, service.GroupID, groupName),
		Backups:               listFrontendBackups(filepath.Join(service.AppDir, frontendDirName)),
		MaxUploadBytes:        h.maxFrontendUploadBytes(),
	}
	distPath := filepath.Join(service.AppDir, frontendDirName, frontendDistName)
	if stat, err := os.Lstat(distPath); err == nil && stat.IsDir() {
		_ = filepath.WalkDir(distPath, func(_ string, entry fs.DirEntry, walkErr error) error {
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
	writeJSON(w, http.StatusOK, info)
}

func (h *handler) maxFrontendUploadBytes() int64 {
	limit := h.config.Server.MaxUploadBytes
	if limit <= 0 {
		limit = ops.DefaultMaxUploadBytes
	}
	return limit
}

func listFrontendBackups(frontDir string) []frontendBackupInfo {
	backups := make([]frontendBackupInfo, 0)
	entries, err := os.ReadDir(frontDir)
	if err != nil {
		return backups
	}
	for _, entry := range entries {
		if !entry.IsDir() || !isFrontendBackupName(entry.Name()) {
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

// isFrontendBackupName 匹配 distYYYYMMDDHHMMSS 以及同秒冲突时的 -2 后缀。
func isFrontendBackupName(name string) bool {
	if !strings.HasPrefix(name, frontendDistName) {
		return false
	}
	rest := strings.TrimPrefix(name, frontendDistName)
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
	if !h.frontendMu.TryLock() {
		writeError(w, http.StatusConflict, "已有前端发布任务正在进行，请稍后重试")
		return
	}
	defer h.frontendMu.Unlock()
	limit := h.maxFrontendUploadBytes()
	if r.ContentLength > limit+jarMultipartOverhead {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("前端 ZIP 超过上传上限（%d MiB），请调整 server.max_upload_bytes 或选择较小的文件", limit>>20))
		return
	}
	result, err := h.installFrontend(w, r, service, limit)
	if err != nil {
		failure := frontendFailure(err)
		log.Printf("frontend deploy service=%q bytes=%d status=%d error=%v", id, result.ZipSize, failure.status, err)
		writeError(w, failure.status, failure.message)
		return
	}
	log.Printf("frontend deploy service=%q path=%q backup=%q files=%d bytes=%d zip=%d sha256=%s", id, result.Path, result.Backup, result.Files, result.Size, result.ZipSize, result.SHA256)
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) installFrontend(w http.ResponseWriter, r *http.Request, service ops.Service, limit int64) (frontendDeployResult, error) {
	var result frontendDeployResult
	front, err := openOrCreateFrontendDir(service.AppDir)
	if err != nil {
		return result, err
	}
	defer front.Close()
	frontPath := filepath.Join(service.AppDir, frontendDirName)
	available, err := jarDiskBudget(int(front.Fd()))
	if err != nil {
		return result, err
	}
	if min(r.ContentLength, limit) > available {
		return result, errJarDiskSpace
	}

	upload, err := os.CreateTemp(frontPath, ".jarops-frontend-upload-*.zip")
	if err != nil {
		return result, fmt.Errorf("无法在前端目录创建上传临时文件: %w", err)
	}
	uploadPath := upload.Name()
	defer func() {
		upload.Close()
		_ = os.Remove(uploadPath)
	}()
	size, digest, err := receiveFrontendZip(w, r, upload, limit, available)
	if err != nil {
		return result, err
	}
	result.ZipSize, result.SHA256 = size, digest
	if err := upload.Sync(); err != nil {
		return result, fmt.Errorf("无法写入上传的 ZIP: %w", err)
	}

	staging, err := os.MkdirTemp(frontPath, ".jarops-frontend-")
	if err != nil {
		return result, fmt.Errorf("无法在前端目录创建临时目录: %w", err)
	}
	defer os.RemoveAll(staging)
	files, expanded, err := extractFrontendZip(r.Context(), upload, size, staging)
	if err != nil {
		return result, err
	}
	if err := normalizeFrontendTree(staging); err != nil {
		return result, err
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return result, fmt.Errorf("无法设置新前端目录权限: %w", err)
	}

	distPath := filepath.Join(frontPath, frontendDistName)
	backupName, err := chooseFrontendBackupName(frontPath)
	if err != nil {
		return result, err
	}
	distExists := false
	if info, statErr := os.Lstat(distPath); statErr == nil {
		if !info.IsDir() {
			return result, frontendError{http.StatusConflict, "front/dist 不是普通目录，无法自动备份，请先在服务器上核对"}
		}
		distExists = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return result, fmt.Errorf("无法读取当前前端目录: %w", statErr)
	}
	if distExists {
		if err := os.Rename(distPath, filepath.Join(frontPath, backupName)); err != nil {
			return result, fmt.Errorf("无法备份当前前端目录: %w", err)
		}
	}
	if err := os.Rename(staging, distPath); err != nil {
		if distExists {
			if rollbackErr := os.Rename(filepath.Join(frontPath, backupName), distPath); rollbackErr != nil {
				return result, fmt.Errorf("无法替换前端目录（%v），且恢复旧版本失败（%v），请到服务器核对 %s", err, rollbackErr, frontPath)
			}
		}
		return result, fmt.Errorf("无法替换前端目录: %w", err)
	}
	result.ServiceID = service.ID
	result.Path = frontendRelativeDist
	result.AbsolutePath = distPath
	if distExists {
		result.Backup = backupName
	}
	result.Files, result.Size = files, expanded
	result.DeployedAt = time.Now().UTC()
	if err := syncDirectory(frontPath); err != nil {
		return result, frontendError{http.StatusInternalServerError, "前端文件已更新，但无法确认磁盘同步完成，请检查目录状态"}
	}
	if distExists {
		pruned, pruneErr := pruneFrontendBackups(frontPath, maxFrontendBackups, backupName)
		result.Pruned = pruned
		if pruneErr != nil {
			log.Printf("frontend backup prune service=%q dir=%q error=%v", service.ID, frontPath, pruneErr)
			result.Warning = "前端已更新，但清理超出保留数量的历史版本失败，请到服务器核对 front 目录。"
		}
	}
	return result, nil
}

// pruneFrontendBackups 只保留最新的 keep 个 dist<时间戳> 备份目录，并确保刚生成的 protect 不被清理。
func pruneFrontendBackups(frontDir string, keep int, protect string) (int, error) {
	entries, err := os.ReadDir(frontDir)
	if err != nil {
		return 0, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && isFrontendBackupName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return names[i] > names[j] })
	keepSet := make(map[string]bool, keep+1)
	for _, name := range names {
		if len(keepSet) < keep {
			keepSet[name] = true
		}
	}
	if protect != "" && !keepSet[protect] {
		oldest := ""
		for name := range keepSet {
			if oldest == "" || name < oldest {
				oldest = name
			}
		}
		if oldest != "" {
			delete(keepSet, oldest)
		}
		keepSet[protect] = true
	}
	removed := 0
	var firstErr error
	for _, name := range names {
		if keepSet[name] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(frontDir, name)); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", name, err)
			}
			continue
		}
		removed++
	}
	if removed > 0 {
		_ = syncDirectory(frontDir)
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

func chooseFrontendBackupName(frontPath string) (string, error) {
	base := frontendDistName + time.Now().Format("20060102150405")
	for attempt := 1; attempt <= 1000; attempt++ {
		name := base
		if attempt > 1 {
			name = fmt.Sprintf("%s-%d", base, attempt)
		}
		_, err := os.Lstat(filepath.Join(frontPath, name))
		if errors.Is(err, os.ErrNotExist) {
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

// detectFrontendRoot 兼容三种常见压缩方式：dist 目录内容直接打包、外层带 dist/、外层带 front/dist/ 或单个顶层目录。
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
		return frontendError{http.StatusInsufficientStorage, "磁盘空间不足，请清理应用目录所在磁盘后重试"}
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.EROFS):
		return frontendError{http.StatusInternalServerError, "无法写入前端目录，请检查面板运行账号对 <应用目录>/front 的写权限"}
	default:
		return frontendError{http.StatusInternalServerError, err.Error()}
	}
}
