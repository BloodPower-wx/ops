package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"jarops/internal/ops"

	"golang.org/x/sys/unix"
)

func validJarDigest(digest string) bool {
	decoded, err := hex.DecodeString(digest)
	return err == nil && len(decoded) == sha256.Size
}

func (h *handler) restoreJar(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		ID     string `json:"id"`
	}
	if err := decodeJSON(w, r, &body); err != nil || !validJarPath(body.Path) || !validJarDigest(body.SHA256) ||
		(body.ID != "" && body.ID != "legacy" && !validJarBackupVersionID(body.ID)) {
		writeError(w, 400, "请重新读取上一版 JAR，并提交目标路径和完整 SHA-256")
		return
	}
	restore := &jarRestore{handler: h, path: body.Path, digest: strings.ToLower(body.SHA256), backupID: body.ID}
	job, err := h.manager.StartJarRestore(r.PathValue("id"), ops.JarRestore{
		Path:        body.Path,
		Verify:      restore.prepare,
		CheckTarget: restore.checkTarget,
		Replace:     restore.replace,
		Cleanup:     restore.close,
	})
	h.actionResponse(w, job, err)
}

type jarRestore struct {
	handler  *handler
	path     string
	digest   string
	backupID string
	parent   *os.File
	temp     *os.File
	undo     *stagedJarBackup

	parentStat unix.Stat_t
	targetStat unix.Stat_t
	stagedStat unix.Stat_t
	sourceStat unix.Stat_t
	installed  bool
}

// Prepare the validated replacement and the displaced version before stopping
// the process. The same directory descriptor is held until the job finishes.
func (r *jarRestore) prepare(ctx context.Context, service ops.Service) (string, error) {
	if err := r.checkLaunch(ctx, service); err != nil {
		return "", err
	}
	dir, name := filepath.Dir(r.path), filepath.Base(r.path)
	parent, stat, err := openAppDir(service.AppDir, dir)
	if err != nil {
		return "", fmt.Errorf("无法打开 JAR 所在目录: %w", err)
	}
	r.parent, r.parentStat = parent, stat
	fd := int(parent.Fd())
	before, exists, err := jarTargetStat(fd, name)
	if err != nil || !exists {
		return "", errors.New("未找到可安全替换的启动 JAR")
	}
	r.targetStat = before

	backup, record, backupStat, err := r.openBackup(service.AppDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if r.backupID != "" && r.backupID != "legacy" {
				return "", errors.New("该历史 JAR 备份不存在或已被清理")
			}
			return "", errors.New("当前启动 JAR 没有可恢复的上一版")
		}
		return "", fmt.Errorf("无法读取上一版 JAR: %w", err)
	}
	defer backup.Close()
	if !strings.EqualFold(record.SHA256, r.digest) {
		return "", errors.New("上一版备份已变化，请重新打开项目文件确认")
	}
	r.sourceStat = backupStat
	budget, err := jarDiskBudget(fd)
	if errors.Is(err, errJarDiskSpace) || err == nil && record.Size > budget {
		return "", errors.New("应用磁盘空间不足，无法暂存待恢复的 JAR")
	}
	if err != nil {
		return "", err
	}
	r.temp, err = openJarTemp(fd)
	if err != nil {
		return "", fmt.Errorf("无法在应用目录暂存 JAR: %w", err)
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(r.temp, hash), io.LimitReader(jarContextReader{ctx, backup}, record.Size+1))
	if err != nil {
		return "", fmt.Errorf("读取上一版 JAR 失败: %w", err)
	}
	if size != record.Size || fmt.Sprintf("%x", hash.Sum(nil)) != r.digest {
		return "", errors.New("上一版 JAR 的大小或 SHA-256 不匹配")
	}
	if err := prepareJar(r.temp, before.Uid, before.Gid, uint32(before.Mode&07777)); err != nil {
		return "", fmt.Errorf("无法同步临时 JAR 或保留权限: %w", err)
	}
	if err := unix.Fstat(int(r.temp.Fd()), &r.stagedStat); err != nil {
		return "", err
	}
	r.undo, err = r.handler.stageJarBackup(ctx, service.AppDir, r.path, fd, before)
	if err != nil {
		return "", fmt.Errorf("无法保存将被替换的 JAR: %w", err)
	}
	return fmt.Sprintf("已校验 %s 的上一版，%d 字节，SHA-256 %s", r.path, size, r.digest), nil
}

func (r *jarRestore) checkLaunch(ctx context.Context, service ops.Service) error {
	launch, err := r.handler.launchJar(ctx, service.ID)
	if err != nil || launch.Jar != r.path {
		return errors.New("当前启动 JAR 路径已变化或无法确认，请检查 APP_JAR 后重试")
	}
	return nil
}

func (r *jarRestore) checkTarget(ctx context.Context, service ops.Service) error {
	if err := r.checkLaunch(ctx, service); err != nil {
		return err
	}
	fd := int(r.parent.Fd())
	if err := checkJarTarget(service.AppDir, filepath.Dir(r.path), r.parentStat, fd, filepath.Base(r.path), r.targetStat, true); err != nil {
		return errors.New("启动 JAR 或其目录已被外部修改，请核对后重试")
	}
	if r.installed {
		return nil
	}
	temp, exists, err := jarTargetStat(fd, r.temp.Name())
	if err != nil || !exists || !sameJarSnapshot(temp, r.stagedStat) {
		return errors.New("待恢复的临时 JAR 已变化，请重试")
	}
	backup, record, stat, err := r.openBackup(service.AppDir)
	if err != nil {
		return fmt.Errorf("无法重新核对上一版备份: %w", err)
	}
	backup.Close()
	if !strings.EqualFold(record.SHA256, r.digest) || !sameJarSnapshot(stat, r.sourceStat) {
		return errors.New("上一版备份已变化，请重新打开项目文件确认")
	}
	return nil
}

func (r *jarRestore) replace(ctx context.Context, service ops.Service) (string, error) {
	r.handler.jarCommitMu.Lock()
	defer r.handler.jarCommitMu.Unlock()
	if err := r.checkTarget(ctx, service); err != nil {
		return "", err
	}
	fd := int(r.parent.Fd())
	if err := replaceJar(fd, r.temp.Name(), filepath.Base(r.path), true); err != nil {
		return "", err
	}
	// Keep the validated previous backup published until the restore is durable.
	// After rename, preserve the displaced version even if publication fails.
	r.installed = true
	r.undo.keepStage = true
	if err := unix.Fsync(fd); err != nil {
		return "", fmt.Errorf("JAR 已改名，但目录同步失败。请核对文件和 jar-backups 后再启动: %w", err)
	}
	if err := r.undo.publish(); err != nil {
		return "", fmt.Errorf("JAR 已恢复，但无法发布被替换的版本。请核对 jar-backups（暂存目录 %s）后再启动: %w", filepath.Base(r.undo.staging), err)
	}
	r.undo.keepStage = false
	if err := unix.Fstat(int(r.temp.Fd()), &r.targetStat); err != nil {
		return "", fmt.Errorf("JAR 已恢复，但无法复核文件信息: %w", err)
	}
	return "已原子恢复上一版，替换前的 JAR 已保存为备份", nil
}

func (r *jarRestore) openBackup(root string) (*os.File, jarBackupRecord, unix.Stat_t, error) {
	if r.backupID == "" || r.backupID == "legacy" {
		return r.handler.openPreviousJar(root, r.path)
	}
	return r.handler.openJarBackupVersion(root, r.path, r.backupID)
}

func (r *jarRestore) close() {
	if r.undo != nil {
		r.undo.close()
	}
	if r.temp != nil {
		_ = unix.Unlinkat(int(r.parent.Fd()), r.temp.Name(), 0)
		r.temp.Close()
	}
	if r.parent != nil {
		r.parent.Close()
	}
}
