package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	jarBackupName     = "previous.jar"
	jarBackupMetadata = "previous.json"
)

type jarBackupRecord struct {
	jarFileInfo
	Path   string    `json:"path"`
	SHA256 string    `json:"sha256"`
	Saved  time.Time `json:"saved"`
}

func jarBackupKey(root, path string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(root+"\x00"+path)))
}

func (h *handler) jarBackupRoot() string {
	if !filepath.IsAbs(h.config.Server.DBPath) {
		return ""
	}
	return filepath.Join(filepath.Dir(h.config.Server.DBPath), "jar-backups")
}

func (h *handler) previousJarInfo(root, path string) *jarBackupRecord {
	file, record, _, err := h.openPreviousJar(root, path)
	if err != nil {
		return nil
	}
	file.Close()
	return &record
}

func (h *handler) openPreviousJar(root, path string) (*os.File, jarBackupRecord, unix.Stat_t, error) {
	var record jarBackupRecord
	var stat unix.Stat_t
	backupRoot := h.jarBackupRoot()
	if backupRoot == "" {
		return nil, record, stat, os.ErrNotExist
	}
	base, rootStat, err := openAppDir(backupRoot, ".")
	if err != nil {
		return nil, record, stat, err
	}
	defer base.Close()
	if rootStat.Mode&0777 != 0700 {
		return nil, record, stat, errors.New("备份根目录权限不安全")
	}
	fd, err := unix.Openat(int(base.Fd()), jarBackupKey(root, path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, record, stat, err
	}
	defer unix.Close(fd)
	var dirStat unix.Stat_t
	if err := unix.Fstat(fd, &dirStat); err != nil {
		return nil, record, stat, err
	}
	if dirStat.Mode&0777 != 0700 {
		return nil, record, stat, errors.New("上一版备份目录权限不安全")
	}
	metadata, metadataStat, err := openPrivateBackupFile(fd, jarBackupMetadata)
	if err != nil {
		return nil, record, stat, err
	}
	defer metadata.Close()
	const metadataLimit = 16 << 10
	if metadataStat.Size > metadataLimit {
		return nil, record, stat, errors.New("上一版备份元数据过大")
	}
	body, err := io.ReadAll(io.LimitReader(metadata, metadataLimit+1))
	if err != nil {
		return nil, record, stat, err
	}
	if len(body) > metadataLimit || json.Unmarshal(body, &record) != nil ||
		record.Path != path || !validJarDigest(record.SHA256) || record.Size < 0 {
		return nil, record, stat, errors.New("上一版备份元数据无效或路径不匹配")
	}
	file, stat, err := openPrivateBackupFile(fd, jarBackupName)
	if err != nil {
		return nil, record, stat, err
	}
	if record.Size != stat.Size {
		file.Close()
		return nil, record, stat, errors.New("上一版备份大小与记录不匹配")
	}
	return file, record, stat, nil
}

func openPrivateBackupFile(dirFD int, name string) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, stat, err
	}
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, stat, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || stat.Mode&0077 != 0 {
		unix.Close(fd)
		return nil, stat, errors.New("上一版备份必须是仅属主可访问的普通文件")
	}
	return os.NewFile(uintptr(fd), name), stat, nil
}

type stagedJarBackup struct {
	dir       *os.File
	staging   string
	key       string
	displaced bool
	published bool
	keepStage bool
}

func (h *handler) stageJarBackup(ctx context.Context, root, path string, parentFD int, original unix.Stat_t) (*stagedJarBackup, error) {
	sourceFD, err := unix.Openat(parentFD, filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
			return nil, errFileChanged
		}
		return nil, err
	}
	source := os.NewFile(uintptr(sourceFD), path)
	defer source.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(sourceFD, &opened); err != nil {
		return nil, err
	}
	if !sameJarSnapshot(original, opened) {
		return nil, errFileChanged
	}

	backupRoot := h.jarBackupRoot()
	if backupRoot == "" {
		return nil, errors.New("备份目录不可用，请检查 server.db_path")
	}
	dbDir, err := os.Open(filepath.Dir(backupRoot))
	if err != nil {
		return nil, err
	}
	defer dbDir.Close()
	if err := unix.Mkdirat(int(dbDir.Fd()), filepath.Base(backupRoot), 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	}
	dir, stat, err := openAppFile(backupRoot, ".")
	if err != nil {
		return nil, err
	}
	if stat.Mode&0777 != 0700 {
		dir.Close()
		return nil, errors.New("备份目录权限不安全，请设为 0700")
	}
	stage := &stagedJarBackup{dir: dir, key: jarBackupKey(root, path)}
	ready := false
	defer func() {
		if !ready {
			stage.close()
		}
	}()
	if err := dbDir.Sync(); err != nil {
		return nil, err
	}
	budget, err := jarDiskBudget(int(dir.Fd()))
	if err != nil {
		return nil, err
	}
	if original.Size > budget {
		return nil, errJarDiskSpace
	}
	stage.staging, err = os.MkdirTemp(backupRoot, ".jarops-backup-")
	if err != nil {
		return nil, err
	}
	if err := stage.write(ctx, source, path, original); err != nil {
		return nil, err
	}
	if err := dir.Sync(); err != nil {
		return nil, err
	}
	ready = true
	return stage, nil
}

func (b *stagedJarBackup) write(ctx context.Context, source *os.File, path string, original unix.Stat_t) error {
	backupPath := filepath.Join(b.staging, jarBackupName)
	file, err := os.OpenFile(backupPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(jarContextReader{ctx, source}, original.Size+1))
	if err != nil {
		return err
	}
	if size != original.Size {
		return errFileChanged
	}
	info := statJarInfo(original)
	if err := os.Chtimes(backupPath, info.Modified, info.Modified); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}

	metadata, err := os.OpenFile(filepath.Join(b.staging, jarBackupMetadata), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer metadata.Close()
	record := jarBackupRecord{jarFileInfo: info, Path: path, SHA256: fmt.Sprintf("%x", hash.Sum(nil)), Saved: time.Now().UTC()}
	if err := json.NewEncoder(metadata).Encode(record); err != nil {
		return err
	}
	if err := metadata.Sync(); err != nil {
		return err
	}
	dir, err := os.Open(b.staging)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Publish both backup files together. Keep the displaced directory until the
// target rename succeeds, so a failed target write can restore the prior backup.
func (b *stagedJarBackup) publish() error {
	fd, staging := int(b.dir.Fd()), filepath.Base(b.staging)
	var current unix.Stat_t
	err := unix.Fstatat(fd, b.key, &current, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		err = renameJarExclusive(fd, staging, b.key)
	case err != nil:
		return err
	case current.Mode&unix.S_IFMT != unix.S_IFDIR || current.Mode&0777 != 0700:
		return errors.New("上一版备份目录不是权限为 0700 的普通目录")
	default:
		err = swapJarBackupDirs(fd, staging, b.key)
		b.displaced = err == nil
	}
	if err != nil {
		return err
	}
	b.published = true
	if err := b.dir.Sync(); err != nil {
		return errors.Join(err, b.rollback())
	}
	return nil
}

func (b *stagedJarBackup) rollback() error {
	if !b.published {
		return nil
	}
	fd, staging := int(b.dir.Fd()), filepath.Base(b.staging)
	var err error
	if b.displaced {
		err = swapJarBackupDirs(fd, staging, b.key)
	} else {
		err = renameJarExclusive(fd, b.key, staging)
	}
	if err != nil {
		b.keepStage = true
		return fmt.Errorf("无法还原上一版备份目录: %w", err)
	}
	b.published = false
	return b.dir.Sync()
}

func (b *stagedJarBackup) close() {
	if b.staging != "" && !b.keepStage {
		_ = os.RemoveAll(b.staging)
	}
	b.dir.Close()
}
