package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"jarops/internal/ops"

	"golang.org/x/sys/unix"
)

const (
	jarMultipartOverhead = 1 << 20
	jarDiskReserve       = 64 << 20
	jarUploadIdleTimeout = 2 * time.Minute
)

var errJarDiskSpace = errors.New("insufficient disk space")

type jarError struct {
	status  int
	message string
}

func (e jarError) Error() string { return e.message }

type jarFileInfo struct {
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

type jarUploadResult struct {
	JobID           string `json:"jobId"`
	Warning         string `json:"warning,omitempty"`
	Path            string `json:"path"`
	Size            int64  `json:"size"`
	SHA256          string `json:"sha256"`
	Replaced        bool   `json:"replaced"`
	Backup          bool   `json:"backup"`
	RestartRequired bool   `json:"restartRequired"`
	CanRestart      bool   `json:"canRestart"`
}

func validJarPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".jar") && validateAppPath(path) == nil
}

func (h *handler) launchJar(ctx context.Context, id string) (ops.LaunchSettings, error) {
	launch, err := h.manager.LaunchSettings(ctx, id)
	if err != nil {
		return ops.LaunchSettings{}, err
	}
	// The script can return "./app.jar" for an existing APP_JAR setting.
	path := filepath.Clean(launch.Jar)
	if !validJarPath(path) {
		return ops.LaunchSettings{}, errors.New("启动 JAR 不在可访问的应用路径内")
	}
	launch.Jar = path
	return launch, nil
}

func (h *handler) currentJar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	service, ok := h.manager.Service(id)
	if !ok {
		writeError(w, 404, "应用不存在")
		return
	}
	if service.AppDir == "" {
		writeError(w, 409, "请先切换为内置管理")
		return
	}
	result := struct {
		*jarFileInfo
		Path       string           `json:"path,omitempty"`
		Backup     *jarBackupRecord `json:"backup"`
		Disk       *ops.JarVersion  `json:"disk,omitempty"`
		LastLaunch *ops.JarLaunch   `json:"lastLaunch,omitempty"`
		Activation string           `json:"activation"`
	}{}
	launch, err := h.launchJar(r.Context(), id)
	if err == nil {
		disk, err := ops.InspectJar(r.Context(), service.AppDir, launch.Jar)
		if err == nil {
			result.Disk = &disk
			result.Path = disk.Path
			result.jarFileInfo = &jarFileInfo{Size: disk.Size, Modified: disk.Modified}
			result.Backup = h.previousJarInfo(service.AppDir, disk.Path)
		}
	}
	result.LastLaunch, result.Activation = h.manager.JarActivation(r.Context(), service, result.Disk)
	if result.Disk == nil && result.LastLaunch == nil {
		writeError(w, 404, "未找到可访问的启动 JAR，请检查应用目录和配置")
		return
	}
	writeJSON(w, 200, result)
}

func statJarInfo(stat unix.Stat_t) jarFileInfo {
	return jarFileInfo{Size: stat.Size, Modified: time.Unix(stat.Mtim.Sec, stat.Mtim.Nsec).UTC()}
}

func (h *handler) uploadJar(w http.ResponseWriter, r *http.Request) {
	select {
	case h.jarUploads <- struct{}{}:
		defer func() { <-h.jarUploads }()
	default:
		writeError(w, 409, "已有两个 JAR 正在上传，请稍后重试")
		return
	}

	id := r.PathValue("id")
	path := r.URL.Query().Get("path")
	var result jarUploadResult
	job, err := h.manager.WithJarUpload(id, func(service ops.Service, record func(ops.JarChange) error) (bool, error) {
		if service.AppDir == "" {
			return false, jarError{409, "请先切换为内置管理"}
		}
		limit := h.config.Server.MaxUploadBytes
		if limit == 0 {
			limit = ops.DefaultMaxUploadBytes
		}
		if r.ContentLength > limit+jarMultipartOverhead {
			return false, jarSizeError(limit)
		}
		prior, launchErr := h.launchJar(r.Context(), id)
		if path == "" {
			if launchErr != nil {
				return false, jarError{400, "未找到当前 JAR，请指定目标相对路径"}
			}
			path = prior.Jar
		}
		var err error
		result, err = h.installJar(w, r, service, path, prior, limit, record)
		if result.Path != "" {
			current, _ := h.launchJar(r.Context(), id)
			result.RestartRequired = current.Jar == path
			result.CanRestart = err == nil && result.RestartRequired && prior.Jar == path
		}
		return result.Path != "", err
	})
	if err != nil {
		failure := jarFailure(err)
		log.Printf("jar upload service=%q path=%q bytes=%d sha256=%q status=%d", id, path, result.Size, result.SHA256, failure.status)
		writeError(w, failure.status, failure.message)
		return
	}
	result.JobID, result.Warning = job.ID, job.Warning
	if result.Warning != "" {
		result.CanRestart = false
	}
	log.Printf("jar upload service=%q path=%q bytes=%d sha256=%s status=200", id, path, result.Size, result.SHA256)
	writeJSON(w, 200, result)
}

func jarSizeError(limit int64) jarError {
	return jarError{413, fmt.Sprintf("文件过大，单个 JAR 上限为 %d 字节，请选择较小的文件或调整 server.max_upload_bytes", limit)}
}

func jarFailure(err error) jarError {
	var failure jarError
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, ops.ErrNotFound):
		return jarError{404, "应用不存在"}
	case errors.Is(err, ops.ErrConflict):
		return jarError{409, err.Error()}
	case errors.Is(err, errFileChanged):
		return jarError{412, "目标 JAR 或其目录在上传期间已变化，请核对后重试"}
	case errors.Is(err, errJarDiskSpace), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return jarError{507, "磁盘空间不足，请清理应用目录或备份目录所在磁盘后重试"}
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.EROFS):
		return jarError{500, "无法写入 JAR 或备份，请检查面板运行账号的目录写权限和文件属主"}
	default:
		return jarError{500, err.Error()}
	}
}

func (h *handler) installJar(w http.ResponseWriter, r *http.Request, service ops.Service, path string, prior ops.LaunchSettings, limit int64, record func(ops.JarChange) error) (jarUploadResult, error) {
	var result jarUploadResult
	if !validJarPath(path) {
		return result, jarError{400, "请输入应用目录内规范的 .jar 相对路径"}
	}
	root := service.AppDir
	dir, name := filepath.Dir(path), filepath.Base(path)
	parent, parentStat, err := openAppDir(root, dir)
	if err != nil {
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			return result, err
		}
		return result, jarError{400, "目标父目录不存在或不可访问"}
	}
	defer parent.Close()
	parentFD := int(parent.Fd())
	before, exists, err := jarTargetStat(parentFD, name)
	if err != nil {
		return result, err
	}
	if !exists && changesAutoJarSelection(prior, path) && h.manager.Status(r.Context(), service.ID).Status != "stopped" {
		return result, jarError{409, "该路径会改变当前启动 JAR 的识别，请先停止应用或选择当前 JAR 路径"}
	}
	available, err := jarDiskBudget(parentFD)
	if err != nil {
		return result, err
	}
	// Content-Length includes the multipart envelope. Unknown-length uploads
	// are checked against the available budget during streaming.
	if min(r.ContentLength, limit) > available {
		return result, errJarDiskSpace
	}
	temp, err := openJarTemp(parentFD)
	if err != nil {
		return result, fmt.Errorf("无法在目标目录创建上传临时文件: %w", err)
	}
	defer temp.Close()
	defer unix.Unlinkat(parentFD, temp.Name(), 0)
	size, hash, err := receiveJar(w, r, temp, limit, available)
	if err != nil {
		return result, err
	}
	if err := validateJar(r.Context(), temp, size); err != nil {
		return result, err
	}
	if _, err := jarDiskBudget(parentFD); err != nil {
		return result, err
	}

	uid, gid, mode := parentStat.Uid, parentStat.Gid, uint32(0640)
	if exists {
		uid, gid, mode = before.Uid, before.Gid, uint32(before.Mode&07777)
	}
	if err := prepareJar(temp, uid, gid, mode); err != nil {
		return result, fmt.Errorf("无法设置权限或写入 JAR: %w", err)
	}
	var staged unix.Stat_t
	if err := unix.Fstat(int(temp.Fd()), &staged); err != nil {
		return result, fmt.Errorf("无法读取上传临时文件信息: %w", err)
	}

	if err := r.Context().Err(); err != nil {
		return result, err
	}
	if err := checkJarTarget(root, dir, parentStat, parentFD, name, before, exists); err != nil {
		return result, err
	}
	var backup *stagedJarBackup
	if exists {
		backup, err = h.stageJarBackup(r.Context(), root, path, parentFD, before)
		if err != nil {
			return result, fmt.Errorf("无法备份原 JAR: %w", err)
		}
		defer backup.close()
	}

	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	apps, unlock, err := h.manager.LockJarPublication(r.Context(), service, path)
	if err != nil {
		return result, err
	}
	defer unlock()

	// Serialize the final check with filesystem changes from a restore.
	h.jarCommitMu.Lock()
	defer h.jarCommitMu.Unlock()
	recheck := func() error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		if err := checkJarTarget(root, dir, parentStat, parentFD, name, before, exists); err != nil {
			return err
		}
		current, ok, err := jarTargetStat(parentFD, temp.Name())
		if err != nil || !ok || !sameJarSnapshot(staged, current) {
			return jarError{412, "上传临时文件在写入期间已变化，请重试"}
		}
		return nil
	}
	if err := recheck(); err != nil {
		return result, err
	}
	if !exists {
		target := filepath.Join(root, path)
		for _, app := range apps {
			relative, err := filepath.Rel(app.AppDir, target)
			if err != nil {
				return result, err
			}
			current, err := h.launchJar(r.Context(), app.ID)
			if err != nil && app.ID == service.ID {
				current = prior
			}
			changesSelection := changesAutoJarSelection(current, relative)
			unresolvedCandidate := current.Jar == "" && isAutoJarCandidate(relative)
			if !changesSelection && !unresolvedCandidate {
				continue
			}
			status := h.manager.Status(r.Context(), app.ID).Status
			if status == "running" || changesSelection && status != "stopped" {
				return result, jarError{409, "该路径会改变当前启动 JAR 的识别，请先停止应用或选择当前 JAR 路径"}
			}
		}
	}
	if err := record(ops.JarChange{Path: path, Size: size, SHA256: hash, Backup: exists}); err != nil {
		return result, err
	}
	if backup != nil {
		if err := backup.publish(); err != nil {
			return result, fmt.Errorf("无法保存上一版 JAR: %w", err)
		}
	}
	// Publishing the backup may perform I/O. Check again immediately before rename.
	if err = recheck(); err == nil {
		err = replaceJar(parentFD, temp.Name(), name, exists)
	}
	if err != nil {
		if backup != nil {
			err = errors.Join(err, backup.rollback())
		}
		return result, err
	}
	result = jarUploadResult{Path: path, Size: size, SHA256: hash, Replaced: exists, Backup: exists}
	if err := unix.Fsync(parentFD); err != nil {
		return result, jarError{500, "JAR 已替换，但无法确认磁盘同步完成。请核对目标文件后再重启或重试。"}
	}
	return result, nil
}

// The built-in script checks visible JARs at the root first and then in lib/.
// A new candidate at the same or higher priority can hide the process that
// the script was managing under the previously selected JAR.
func changesAutoJarSelection(prior ops.LaunchSettings, target string) bool {
	if prior.Jar == "" || prior.Jar == target || prior.JarPathConfigured || !isAutoJarCandidate(target) {
		return false
	}
	return filepath.Dir(target) == "." || filepath.Dir(prior.Jar) == "lib"
}

func isAutoJarCandidate(target string) bool {
	dir := filepath.Dir(target)
	return (dir == "." || dir == "lib") && !strings.HasPrefix(filepath.Base(target), ".")
}

func jarTargetStat(parent int, name string) (unix.Stat_t, bool, error) {
	var stat unix.Stat_t
	err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return stat, false, nil
	}
	if err != nil {
		return stat, false, fmt.Errorf("无法读取目标 JAR 信息: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return stat, false, jarError{400, "目标 JAR 必须是普通文件，不能是目录、链接或特殊文件"}
	}
	return stat, true, nil
}

func sameJarSnapshot(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size &&
		a.Mtim == b.Mtim && a.Ctim == b.Ctim && a.Nlink == b.Nlink
}

func checkJarTarget(root, dir string, originalParent unix.Stat_t, parentFD int, name string, original unix.Stat_t, existed bool) error {
	parent, stat, err := openAppDir(root, dir)
	if err != nil {
		return errFileChanged
	}
	parent.Close()
	if stat.Dev != originalParent.Dev || stat.Ino != originalParent.Ino {
		return errFileChanged
	}
	current, exists, err := jarTargetStat(parentFD, name)
	if err != nil || exists != existed || exists && !sameJarSnapshot(original, current) {
		return errFileChanged
	}
	return nil
}

func replaceJar(parent int, temp, name string, exists bool) error {
	if exists {
		if err := unix.Renameat(parent, temp, parent, name); err != nil {
			return fmt.Errorf("无法原子替换目标 JAR: %w", err)
		}
		return nil
	}
	if err := renameJarExclusive(parent, temp, name); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return errFileChanged
		}
		return fmt.Errorf("无法原子安装目标 JAR: %w", err)
	}
	return nil
}

func jarDiskBudget(fd int) (int64, error) {
	var stats unix.Statfs_t
	if err := unix.Fstatfs(fd, &stats); err != nil {
		return 0, fmt.Errorf("无法检查剩余磁盘空间: %w", err)
	}
	// Saturate before multiplication. Only an upper bound on any file size
	// is needed when the volume reports more than MaxInt64 bytes available.
	const maxBytes = 1<<63 - 1
	blockSize := uint64(stats.Bsize)
	if blockSize == 0 {
		return 0, errJarDiskSpace
	}
	available := int64(maxBytes)
	if uint64(stats.Bavail) <= maxBytes/blockSize {
		available = int64(uint64(stats.Bavail) * blockSize)
	}
	if available < jarDiskReserve {
		return 0, errJarDiskSpace
	}
	return available - jarDiskReserve, nil
}

func openJarTemp(parentFD int) (*os.File, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	name := fmt.Sprintf(".jarops-upload-%x.tmp", random)
	fd, err := unix.Openat(parentFD, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func receiveJar(w http.ResponseWriter, r *http.Request, temp *os.File, limit, available int64) (int64, string, error) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return 0, "", jarError{400, "请使用 multipart/form-data 上传 JAR"}
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(jarUploadIdleTimeout)); err == nil {
		defer controller.SetReadDeadline(time.Time{})
		r.Body = jarIdleBody{ReadCloser: r.Body, controller: controller}
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit+jarMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return 0, "", jarError{400, "请使用 multipart/form-data 上传 JAR"}
	}
	part, err := reader.NextRawPart()
	if err != nil {
		return 0, "", jarMultipartError(err, limit)
	}
	if part.FormName() != "file" || !strings.EqualFold(filepath.Ext(part.FileName()), ".jar") ||
		part.Header.Get("Content-Transfer-Encoding") != "" {
		return 0, "", jarError{400, "请选择一个 .jar 文件并使用 file 字段上传"}
	}
	hash := sha256.New()
	limited := &io.LimitedReader{R: jarContextReader{r.Context(), part}, N: min(limit, available) + 1}
	size, err := io.Copy(io.MultiWriter(temp, hash), limited)
	if err != nil {
		var fileError *os.PathError
		if errors.As(err, &fileError) {
			return 0, "", fmt.Errorf("无法写入 JAR: %w", err)
		}
		return 0, "", jarMultipartError(err, limit)
	}
	if size > limit {
		return 0, "", jarSizeError(limit)
	}
	if size > available {
		return 0, "", errJarDiskSpace
	}
	if _, err := reader.NextRawPart(); err != io.EOF {
		if err != nil {
			return 0, "", jarMultipartError(err, limit)
		}
		return 0, "", jarError{400, "每次只能上传一个 file 文件部分"}
	}
	// Count bytes after the final multipart boundary against the request limit.
	if _, err := io.Copy(io.Discard, jarContextReader{r.Context(), r.Body}); err != nil {
		return 0, "", jarMultipartError(err, limit)
	}
	return size, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func jarMultipartError(err error, limit int64) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return jarSizeError(limit)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return jarError{408, "上传已超时，请检查连接后重试"}
	}
	return jarError{400, "未收到完整的 JAR 文件，请检查连接和上传表单后重试"}
}

type jarContextReader struct {
	ctx context.Context
	io.Reader
}

func (r jarContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

type jarIdleBody struct {
	io.ReadCloser
	controller *http.ResponseController
}

func (body jarIdleBody) Read(p []byte) (int, error) {
	if err := body.controller.SetReadDeadline(time.Now().Add(jarUploadIdleTimeout)); err != nil {
		return 0, err
	}
	return body.ReadCloser.Read(p)
}

func prepareJar(file *os.File, uid, gid uint32, mode uint32) error {
	fd := int(file.Fd())
	if err := unix.Fchown(fd, int(uid), int(gid)); err != nil {
		return err
	}
	if err := unix.Fchmod(fd, mode); err != nil {
		return err
	}
	return file.Sync()
}
