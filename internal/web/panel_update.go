package web

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"jarops/internal/ops"

	"golang.org/x/sys/unix"
)

// BuildVersion 由发布脚本通过 -ldflags 写入，开发构建保持 dev。
var BuildVersion = "dev"

const (
	maxPanelBinaryBytes     = 256 << 20
	maxPanelPackageExpanded = 768 << 20
	panelBinaryName         = "jar-ops"
	panelPreviousName       = "jar-ops.previous"
	panelPIDFileName        = "jar-ops.pid"
	panelOpsScriptName      = "ops.sh"
)

// panelUpdater 负责把发布包里的 jar-ops 安装到当前程序所在目录。
type panelUpdater struct {
	mu             sync.Mutex
	goos           string
	goarch         string
	dir            string
	binary         string
	previous       string
	opsScript      string
	pidFile        string
	selfPID        int
	maxUploadBytes int64
	restartHook    func() error
}

func newPanelUpdater(config ops.Config) *panelUpdater {
	u := &panelUpdater{
		goos:           runtime.GOOS,
		goarch:         runtime.GOARCH,
		selfPID:        os.Getpid(),
		maxUploadBytes: config.Server.MaxUploadBytes,
	}
	if u.maxUploadBytes <= 0 {
		u.maxUploadBytes = ops.DefaultMaxUploadBytes
	}
	if executable, err := os.Executable(); err == nil {
		// 程序被替换但尚未重启时 /proc/self/exe 会带 " (deleted)" 后缀。
		executable = strings.TrimSuffix(executable, " (deleted)")
		if resolved, evalErr := filepath.EvalSymlinks(executable); evalErr == nil {
			executable = resolved
		}
		if absolute, absErr := filepath.Abs(executable); absErr == nil {
			u.binary = absolute
		} else {
			u.binary = executable
		}
		u.dir = filepath.Dir(u.binary)
		u.previous = filepath.Join(u.dir, panelPreviousName)
		u.opsScript = filepath.Join(u.dir, panelOpsScriptName)
		u.pidFile = filepath.Join(u.dir, panelPIDFileName)
	}
	return u
}

type panelUpdateError struct {
	status  int
	message string
}

func (e panelUpdateError) Error() string { return e.message }

type panelUpdateInfo struct {
	Supported        bool       `json:"supported"`
	Reason           string     `json:"reason,omitempty"`
	Version          string     `json:"version"`
	OS               string     `json:"os"`
	Arch             string     `json:"arch"`
	InstallDir       string     `json:"installDir"`
	BinarySize       int64      `json:"binarySize"`
	BinaryModified   time.Time  `json:"binaryModified"`
	Writable         bool       `json:"writable"`
	WriteHint        string     `json:"writeHint,omitempty"`
	CanRestart       bool       `json:"canRestart"`
	RestartHint      string     `json:"restartHint,omitempty"`
	HasPrevious      bool       `json:"hasPrevious"`
	PreviousSize     int64      `json:"previousSize,omitempty"`
	PreviousModified *time.Time `json:"previousModified,omitempty"`
	MaxUploadBytes   int64      `json:"maxUploadBytes"`
}

type panelUpdateResult struct {
	Installed       bool   `json:"installed"`
	Size            int64  `json:"size"`
	SHA256          string `json:"sha256"`
	PreviousSaved   bool   `json:"previousSaved"`
	RestartRequired bool   `json:"restartRequired"`
	CanRestart      bool   `json:"canRestart"`
	RestartHint     string `json:"restartHint,omitempty"`
}

type stagedPanelBinary struct {
	file *os.File
	path string
	size int64
	sha  string
	stat unix.Stat_t
}

func (s *stagedPanelBinary) discard() {
	if s == nil {
		return
	}
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	if s.path != "" {
		_ = os.Remove(s.path)
		s.path = ""
	}
}

func (u *panelUpdater) supported() bool { return u.goos == "linux" }

func (u *panelUpdater) writable() bool {
	return u.dir != "" && unix.Access(u.dir, unix.W_OK|unix.X_OK) == nil
}

func (u *panelUpdater) managed() bool {
	data, err := os.ReadFile(u.pidFile)
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 || fields[0] != strconv.Itoa(u.selfPID) {
		return false
	}
	info, err := os.Stat(u.opsScript)
	return err == nil && info.Mode().IsRegular()
}

func (u *panelUpdater) canRestart() bool {
	if !u.supported() || !u.managed() {
		return false
	}
	if _, err := exec.LookPath("bash"); err != nil {
		return false
	}
	return true
}

func (u *panelUpdater) restartHint() string {
	if !u.supported() {
		return "仅支持在 Linux 面板上在线更新。"
	}
	if !u.managed() {
		return "面板不是通过同目录的 ops.sh 启动的，替换程序后请在服务器上手动重启面板。"
	}
	if _, err := exec.LookPath("bash"); err != nil {
		return "未找到 bash，替换程序后请在服务器上手动重启面板。"
	}
	return ""
}

func (u *panelUpdater) tryLock() bool { return u.mu.TryLock() }
func (u *panelUpdater) unlock()       { u.mu.Unlock() }

func (u *panelUpdater) info() panelUpdateInfo {
	info := panelUpdateInfo{
		Supported:      u.supported(),
		Version:        BuildVersion,
		OS:             u.goos,
		Arch:           u.goarch,
		InstallDir:     u.dir,
		MaxUploadBytes: u.maxUploadBytes,
	}
	if !info.Supported {
		info.Reason = "仅支持在 Linux 面板上在线更新。"
		return info
	}
	if stat, err := os.Stat(u.binary); err == nil {
		info.BinarySize = stat.Size()
		info.BinaryModified = stat.ModTime().UTC()
	}
	info.Writable = u.writable()
	if !info.Writable {
		info.WriteHint = "运行面板的账号对安装目录没有写权限，无法在线更新。"
	}
	info.CanRestart = u.canRestart()
	if !info.CanRestart {
		info.RestartHint = u.restartHint()
	}
	if stat, err := os.Stat(u.previous); err == nil && stat.Mode().IsRegular() {
		info.HasPrevious = true
		info.PreviousSize = stat.Size()
		modified := stat.ModTime().UTC()
		info.PreviousModified = &modified
	}
	return info
}

func (u *panelUpdater) currentStat() (unix.Stat_t, error) {
	var stat unix.Stat_t
	if err := unix.Stat(u.binary, &stat); err != nil {
		return stat, fmt.Errorf("无法读取当前面板程序: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return stat, panelUpdateError{500, "当前面板程序不是普通文件，无法在线替换。"}
	}
	return stat, nil
}

func (u *panelUpdater) checkReady() error {
	if !u.supported() {
		return panelUpdateError{409, "仅支持在 Linux 面板上在线更新。"}
	}
	if u.binary == "" || u.dir == "" {
		return panelUpdateError{500, "无法定位当前面板程序所在目录。"}
	}
	if !u.writable() {
		return panelUpdateError{500, "安装目录不可写，请检查面板运行账号对安装目录的写权限。"}
	}
	return nil
}

func createPanelTemp(dir, prefix string) (*os.File, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, fmt.Sprintf(".%s-%x.tmp", prefix, raw))
	fd, err := unix.Open(name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func preparePanelFile(file *os.File, stat unix.Stat_t) error {
	fd := int(file.Fd())
	if err := unix.Fchown(fd, int(stat.Uid), int(stat.Gid)); err != nil {
		return err
	}
	mode := uint32(stat.Mode & 07777)
	if mode&0111 == 0 {
		mode |= 0755
	}
	if err := unix.Fchmod(fd, mode); err != nil {
		return err
	}
	return file.Sync()
}

func syncDirectory(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

func panelBinaryEntry(name string) bool {
	clean := path.Clean(name)
	if clean == "." || strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	parts := strings.Split(clean, "/")
	if len(parts) == 1 {
		return parts[0] == panelBinaryName
	}
	return len(parts) == 2 && !strings.HasPrefix(parts[0], ".") && parts[1] == panelBinaryName
}

func panelPackageError() error {
	return panelUpdateError{400, "发布包不是有效的 tar.gz，请上传 jar-ops-linux-<架构>.tar.gz 发布包。"}
}

func extractPanelPackage(reader io.Reader, dest io.Writer) (int64, string, error) {
	archive, err := gzip.NewReader(reader)
	if err != nil {
		return 0, "", panelPackageError()
	}
	defer archive.Close()
	limited := &io.LimitedReader{R: archive, N: maxPanelPackageExpanded + 1}
	entries := tar.NewReader(limited)
	hash := sha256.New()
	var found bool
	var size int64
	for {
		header, err := entries.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if limited.N <= 0 {
				return 0, "", panelUpdateError{413, "发布包解压后内容过大，请确认上传的是标准发布包。"}
			}
			return 0, "", panelPackageError()
		}
		if !panelBinaryEntry(header.Name) {
			continue
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			return 0, "", panelUpdateError{400, "发布包里的 jar-ops 不是普通文件。"}
		}
		if found {
			return 0, "", panelUpdateError{400, "发布包里包含多个 jar-ops，无法确认要安装的程序。"}
		}
		if header.Size <= 0 || header.Size > maxPanelBinaryBytes {
			return 0, "", panelUpdateError{413, fmt.Sprintf("发布包里的 jar-ops 大小异常，上限为 %d MiB。", maxPanelBinaryBytes>>20)}
		}
		found = true
		written, copyErr := io.Copy(io.MultiWriter(dest, hash), io.LimitReader(entries, header.Size+1))
		if copyErr != nil {
			if limited.N <= 0 {
				return 0, "", panelUpdateError{413, "发布包解压后内容过大，请确认上传的是标准发布包。"}
			}
			return 0, "", copyErr
		}
		if written != header.Size {
			return 0, "", panelPackageError()
		}
		size = written
	}
	if !found {
		return 0, "", panelUpdateError{400, "发布包里没有找到 jar-ops 程序，请上传完整发布包。"}
	}
	return size, hex.EncodeToString(hash.Sum(nil)), nil
}

func validatePanelBinary(file *os.File, goarch string) error {
	var header [64]byte
	if _, err := file.ReadAt(header[:], 0); err != nil {
		return panelUpdateError{400, "发布包里的 jar-ops 不是有效的 Linux 程序。"}
	}
	if header[0] != 0x7f || header[1] != 'E' || header[2] != 'L' || header[3] != 'F' || header[4] != 2 || header[5] != 1 {
		return panelUpdateError{400, "发布包里的 jar-ops 不是 64 位 Linux 程序。"}
	}
	kind := binary.LittleEndian.Uint16(header[16:18])
	if kind != 2 && kind != 3 {
		return panelUpdateError{400, "发布包里的 jar-ops 不是可执行的 Linux 程序。"}
	}
	want := map[string]uint16{"amd64": 62, "arm64": 183}[goarch]
	machine := binary.LittleEndian.Uint16(header[18:20])
	if want == 0 || machine != want {
		names := map[uint16]string{3: "386", 40: "arm", 62: "amd64", 183: "arm64", 243: "riscv64"}
		actual := names[machine]
		if actual == "" {
			actual = fmt.Sprintf("未知架构(%d)", machine)
		}
		return panelUpdateError{400, fmt.Sprintf("发布包不是当前架构的程序：当前面板为 linux/%s，包内程序为 %s。请上传 jar-ops-linux-%s.tar.gz。", goarch, actual, goarch)}
	}
	return nil
}

func (u *panelUpdater) stagePackage(reader io.Reader) (*stagedPanelBinary, error) {
	if err := u.checkReady(); err != nil {
		return nil, err
	}
	stat, err := u.currentStat()
	if err != nil {
		return nil, err
	}
	return u.stage(stat, func(dest io.Writer) (int64, string, error) {
		return extractPanelPackage(reader, dest)
	})
}

func (u *panelUpdater) stagePrevious() (*stagedPanelBinary, error) {
	if err := u.checkReady(); err != nil {
		return nil, err
	}
	info, err := os.Stat(u.previous)
	if errors.Is(err, os.ErrNotExist) {
		return nil, panelUpdateError{409, "没有可恢复的上一版程序。"}
	}
	if err != nil {
		return nil, fmt.Errorf("无法读取上一版程序: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, panelUpdateError{400, "上一版备份不是普通文件，无法恢复。"}
	}
	stat, err := u.currentStat()
	if err != nil {
		return nil, err
	}
	return u.stage(stat, func(dest io.Writer) (int64, string, error) {
		source, openErr := os.Open(u.previous)
		if openErr != nil {
			return 0, "", fmt.Errorf("无法读取上一版程序: %w", openErr)
		}
		defer source.Close()
		hash := sha256.New()
		written, copyErr := io.Copy(io.MultiWriter(dest, hash), io.LimitReader(source, maxPanelBinaryBytes+1))
		if copyErr != nil {
			return 0, "", copyErr
		}
		if written > maxPanelBinaryBytes {
			return 0, "", panelUpdateError{413, "上一版程序大小异常，无法恢复。"}
		}
		return written, hex.EncodeToString(hash.Sum(nil)), nil
	})
}

func (u *panelUpdater) stage(stat unix.Stat_t, write func(io.Writer) (int64, string, error)) (*stagedPanelBinary, error) {
	temp, err := createPanelTemp(u.dir, "jarops-update")
	if err != nil {
		return nil, fmt.Errorf("无法在安装目录创建临时文件: %w", err)
	}
	staged := &stagedPanelBinary{file: temp, path: temp.Name(), stat: stat}
	size, digest, err := write(temp)
	if err != nil {
		staged.discard()
		return nil, err
	}
	if err := validatePanelBinary(temp, u.goarch); err != nil {
		staged.discard()
		return nil, err
	}
	if err := preparePanelFile(temp, stat); err != nil {
		staged.discard()
		return nil, fmt.Errorf("无法设置新程序的文件权限: %w", err)
	}
	staged.size = size
	staged.sha = digest
	return staged, nil
}

func (u *panelUpdater) backupCurrent(stat unix.Stat_t) error {
	source, err := os.Open(u.binary)
	if err != nil {
		return fmt.Errorf("无法读取当前面板程序用于备份: %w", err)
	}
	defer source.Close()
	temp, err := createPanelTemp(u.dir, "jarops-previous")
	if err != nil {
		return fmt.Errorf("无法创建上一版备份文件: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if _, err := io.Copy(temp, source); err != nil {
		return fmt.Errorf("无法备份当前面板程序: %w", err)
	}
	if err := preparePanelFile(temp, stat); err != nil {
		return fmt.Errorf("无法设置上一版备份的文件权限: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("无法保存上一版备份: %w", err)
	}
	if err := os.Rename(tempPath, u.previous); err != nil {
		return fmt.Errorf("无法保存上一版备份: %w", err)
	}
	if err := syncDirectory(u.dir); err != nil {
		return fmt.Errorf("无法确认上一版备份已写入磁盘: %w", err)
	}
	return nil
}

// commitStaged 在调用方已持有更新锁的前提下完成备份和替换。
func (u *panelUpdater) commitStaged(staged *stagedPanelBinary) (panelUpdateResult, error) {
	current, err := u.currentStat()
	if err != nil {
		return panelUpdateResult{}, err
	}
	if current.Dev != staged.stat.Dev || current.Ino != staged.stat.Ino || current.Size != staged.stat.Size || current.Mtim != staged.stat.Mtim {
		return panelUpdateResult{}, panelUpdateError{412, "面板程序在上传期间已被其他操作修改，请重新上传。"}
	}
	if err := staged.file.Close(); err != nil {
		return panelUpdateResult{}, fmt.Errorf("无法保存新程序: %w", err)
	}
	staged.file = nil
	if err := u.backupCurrent(staged.stat); err != nil {
		return panelUpdateResult{}, err
	}
	if err := os.Rename(staged.path, u.binary); err != nil {
		return panelUpdateResult{}, fmt.Errorf("无法替换面板程序: %w", err)
	}
	staged.path = ""
	if err := syncDirectory(u.dir); err != nil {
		result := u.result(staged.size, staged.sha)
		return result, panelUpdateError{500, "程序已替换，但无法确认磁盘同步完成，请核对安装目录后重启面板。"}
	}
	return u.result(staged.size, staged.sha), nil
}

func (u *panelUpdater) result(size int64, digest string) panelUpdateResult {
	result := panelUpdateResult{
		Installed:       true,
		Size:            size,
		SHA256:          digest,
		PreviousSaved:   true,
		RestartRequired: true,
		CanRestart:      u.canRestart(),
	}
	if !result.CanRestart {
		result.RestartHint = u.restartHint()
	}
	return result
}

func (u *panelUpdater) spawnRestart() error {
	if !u.canRestart() {
		return panelUpdateError{409, u.restartHint()}
	}
	if u.restartHook != nil {
		return u.restartHook()
	}
	logPath := filepath.Join(u.dir, "jar-ops.log")
	logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("无法打开面板日志: %w", err)
	}
	defer logFile.Close()
	// 二进制替换后旧进程的 /proc/<pid>/exe 带 " (deleted)"，旧版 ops.sh 的
	// 进程校验会失败；这里按自身 PID 停掉旧进程后再交给 ops.sh start。
	const script = `pid="$1"; pid_file="$2"; ops_script="$3"
alive() {
    local stat_line
    IFS= read -r stat_line 2>/dev/null < "/proc/$1/stat" || return 1
    [[ "${stat_line##*) }" != Z* && "${stat_line##*) }" != X* ]]
}
sleep 0.5
kill -TERM "$pid" 2>/dev/null || true
for ((i=0; i<100; i++)); do
    alive "$pid" || break
    sleep 0.2
done
if alive "$pid"; then
    kill -KILL "$pid" 2>/dev/null || true
    sleep 0.5
fi
if alive "$pid"; then
    printf '无法停止面板进程 %s\n' "$pid" >&2
    exit 1
fi
if [[ -f "$pid_file" ]] && [[ "$(cut -d' ' -f1 -- "$pid_file" 2>/dev/null)" == "$pid" ]]; then
    rm -f -- "$pid_file"
fi
exec bash "$ops_script" start`
	command := exec.Command("bash", "-c", script, "jar-ops-restart", strconv.Itoa(u.selfPID), u.pidFile, u.opsScript)
	command.Dir = u.dir
	command.Stdin = nil
	command.Stdout = logFile
	command.Stderr = logFile
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return fmt.Errorf("无法启动重启脚本: %w", err)
	}
	go func() { _ = command.Wait() }()
	return nil
}

func panelSizeError(limit int64) error {
	return panelUpdateError{413, fmt.Sprintf("发布包过大，上限为 %d MiB，请调整 server.max_upload_bytes 或选择较小的文件。", limit>>20)}
}

func panelMultipartError(err error, limit int64) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return panelSizeError(limit)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return panelUpdateError{408, "上传已超时，请检查连接后重试。"}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return panelUpdateError{400, "上传已取消，请重试。"}
	}
	return panelUpdateError{400, "未收到完整的发布包，请检查连接和上传表单后重试。"}
}

func panelUpdateFailure(err error) panelUpdateError {
	var failure panelUpdateError
	if errors.As(err, &failure) {
		return failure
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return panelUpdateError{413, "发布包超过上传上限。"}
	case errors.Is(err, os.ErrDeadlineExceeded):
		return panelUpdateError{408, "上传或更新已超时，请重试。"}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return panelUpdateError{400, "上传已取消，请重试。"}
	case errors.Is(err, errJarDiskSpace), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return panelUpdateError{507, "磁盘空间不足，请清理安装目录所在磁盘后重试。"}
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.EROFS):
		return panelUpdateError{500, "无法写入面板程序或备份，请检查面板运行账号对安装目录的写权限。"}
	}
	return panelUpdateError{500, "面板更新失败，请稍后重试或查看面板日志。"}
}

func (h *handler) panelUpdateInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.updater.info())
}

func (h *handler) uploadPanelUpdate(w http.ResponseWriter, r *http.Request) {
	if err := h.updater.checkReady(); err != nil {
		failure := panelUpdateFailure(err)
		writeError(w, failure.status, failure.message)
		return
	}
	if !h.updater.tryLock() {
		writeError(w, http.StatusConflict, "已有面板更新操作正在进行，请稍后重试。")
		return
	}
	defer h.updater.unlock()
	limit := h.updater.maxUploadBytes
	if limit <= 0 {
		limit = ops.DefaultMaxUploadBytes
	}
	if r.ContentLength > limit+jarMultipartOverhead {
		failure := panelUpdateFailure(panelSizeError(limit))
		writeError(w, failure.status, failure.message)
		return
	}
	result, err := h.receivePanelUpdate(w, r, limit)
	if err != nil {
		failure := panelUpdateFailure(err)
		log.Printf("panel update failed: %v", err)
		writeError(w, failure.status, failure.message)
		return
	}
	log.Printf("panel update installed size=%d sha256=%s restart=%t", result.Size, result.SHA256, result.CanRestart)
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) receivePanelUpdate(w http.ResponseWriter, r *http.Request, limit int64) (panelUpdateResult, error) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return panelUpdateResult{}, panelUpdateError{400, "请使用 multipart/form-data 上传发布包。"}
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(jarUploadIdleTimeout)); err == nil {
		defer controller.SetReadDeadline(time.Time{})
		r.Body = jarIdleBody{ReadCloser: r.Body, controller: controller}
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit+jarMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return panelUpdateResult{}, panelUpdateError{400, "请使用 multipart/form-data 上传发布包。"}
	}
	part, err := reader.NextRawPart()
	if err != nil {
		return panelUpdateResult{}, panelMultipartError(err, limit)
	}
	name := strings.ToLower(part.FileName())
	if part.FormName() != "file" || !(strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz")) ||
		part.Header.Get("Content-Transfer-Encoding") != "" {
		return panelUpdateResult{}, panelUpdateError{400, "请选择 .tar.gz 发布包，并使用 file 字段上传。"}
	}
	staged, err := h.updater.stagePackage(jarContextReader{r.Context(), part})
	if err != nil {
		return panelUpdateResult{}, err
	}
	defer staged.discard()
	if _, err := reader.NextRawPart(); err != io.EOF {
		if err != nil {
			return panelUpdateResult{}, panelMultipartError(err, limit)
		}
		return panelUpdateResult{}, panelUpdateError{400, "每次只能上传一个发布包。"}
	}
	if _, err := io.Copy(io.Discard, jarContextReader{r.Context(), r.Body}); err != nil {
		return panelUpdateResult{}, panelMultipartError(err, limit)
	}
	return h.updater.commitStaged(staged)
}

func (h *handler) rollbackPanelUpdate(w http.ResponseWriter, r *http.Request) {
	if err := h.updater.checkReady(); err != nil {
		failure := panelUpdateFailure(err)
		writeError(w, failure.status, failure.message)
		return
	}
	if !h.updater.tryLock() {
		writeError(w, http.StatusConflict, "已有面板更新操作正在进行，请稍后重试。")
		return
	}
	defer h.updater.unlock()
	staged, err := h.updater.stagePrevious()
	if err == nil {
		defer staged.discard()
		var result panelUpdateResult
		result, err = h.updater.commitStaged(staged)
		if err == nil {
			log.Printf("panel rollback installed size=%d sha256=%s restart=%t", result.Size, result.SHA256, result.CanRestart)
			writeJSON(w, http.StatusOK, result)
			return
		}
	}
	failure := panelUpdateFailure(err)
	log.Printf("panel rollback failed: %v", err)
	writeError(w, failure.status, failure.message)
}

func (h *handler) restartPanel(w http.ResponseWriter, r *http.Request) {
	if !h.updater.canRestart() {
		writeError(w, http.StatusConflict, h.updater.restartHint())
		return
	}
	if !h.updater.tryLock() {
		writeError(w, http.StatusConflict, "已有面板更新操作正在进行，请稍后重试。")
		return
	}
	err := h.updater.spawnRestart()
	h.updater.unlock()
	if err != nil {
		failure := panelUpdateFailure(err)
		log.Printf("panel restart failed: %v", err)
		writeError(w, failure.status, failure.message)
		return
	}
	log.Printf("panel restart requested via ops.sh")
	writeJSON(w, http.StatusAccepted, map[string]bool{"restarting": true})
}
