package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"golang.org/x/sys/unix"
)

const (
	jarBackupName     = "previous.jar"
	jarBackupMetadata = "previous.json"
	jarBackupDirName  = "versions"
	// Keep recent replaced JARs so any of them can be restored later, mirroring
	// the bounded history kept for frontend dist deployments.
	maxJarBackupVersions = 20
	// Backup files are hard-linked between previous.jar and versions/<id>/ and
	// transiently while a new backup directory is staged.
	maxJarBackupLinks = 16
)

var jarBackupIDPattern = regexp.MustCompile(`^[0-9]{14}-[0-9a-f]{4}$`)

type jarBackupRecord struct {
	jarFileInfo
	ID     string    `json:"id,omitempty"`
	Name   string    `json:"name,omitempty"`
	Path   string    `json:"path"`
	SHA256 string    `json:"sha256"`
	Saved  time.Time `json:"saved"`
}

func validJarBackupVersionID(id string) bool {
	return id != "" && jarBackupIDPattern.MatchString(id)
}

func newJarBackupID() string {
	var suffix [2]byte
	_, _ = rand.Read(suffix[:])
	return time.Now().UTC().Format("20060102150405") + "-" + hex.EncodeToString(suffix[:])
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
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink < 1 || stat.Nlink > maxJarBackupLinks || stat.Mode&0077 != 0 {
		unix.Close(fd)
		return nil, stat, errors.New("上一版备份必须是仅属主可访问的普通文件")
	}
	return os.NewFile(uintptr(fd), name), stat, nil
}

type stagedJarBackup struct {
	h         *handler
	dir       *os.File
	staging   string
	key       string
	id        string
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
	stage := &stagedJarBackup{h: h, dir: dir, key: jarBackupKey(root, path), id: newJarBackupID()}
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
	if err := stage.archiveVersions(ctx, root, path); err != nil {
		return nil, fmt.Errorf("无法整理历史 JAR 版本: %w", err)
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
	record := jarBackupRecord{jarFileInfo: info, ID: b.id, Path: path, SHA256: fmt.Sprintf("%x", hash.Sum(nil)), Saved: time.Now().UTC()}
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

// archiveVersions builds staging/versions/<id>/ entries for the new backup plus
// all previously retained versions. Hard links avoid copying large JARs while the
// existing atomic directory swap still commits everything together.
func (b *stagedJarBackup) archiveVersions(ctx context.Context, root, path string) error {
	stageDir, err := os.Open(b.staging)
	if err != nil {
		return err
	}
	defer stageDir.Close()
	stageFD := int(stageDir.Fd())

	if err := unix.Mkdirat(stageFD, jarBackupDirName, 0700); err != nil {
		return err
	}
	versionsDir, err := openJarBackupDirAt(stageFD, jarBackupDirName)
	if err != nil {
		return err
	}
	defer versionsDir.Close()
	versionsFD := int(versionsDir.Fd())

	newMetaFile, _, err := openPrivateBackupFile(stageFD, jarBackupMetadata)
	if err != nil {
		return err
	}
	newMetaBody, err := io.ReadAll(io.LimitReader(newMetaFile, (16<<10)+1))
	_ = newMetaFile.Close()
	if err != nil {
		return err
	}
	var newMeta jarBackupRecord
	if json.Unmarshal(newMetaBody, &newMeta) != nil || newMeta.Saved.IsZero() {
		return errors.New("暂存备份元数据无效")
	}

	times := map[string]time.Time{}
	linkStagedPair := func(id string, saved time.Time) error {
		if err := unix.Mkdirat(versionsFD, id, 0700); err != nil {
			return err
		}
		sub, err := openJarBackupDirAt(versionsFD, id)
		if err != nil {
			return err
		}
		defer sub.Close()
		if err := linkJarBackupFile(stageFD, jarBackupName, int(sub.Fd()), jarBackupName); err != nil {
			return err
		}
		if err := linkJarBackupFile(stageFD, jarBackupMetadata, int(sub.Fd()), jarBackupMetadata); err != nil {
			return err
		}
		if err := sub.Sync(); err != nil {
			return err
		}
		times[id] = saved
		return nil
	}
	if err := linkStagedPair(b.id, newMeta.Saved); err != nil {
		return err
	}

	// Carry forward the previously published latest backup.
	oldFile, oldRecord, _, err := b.h.openPreviousJar(root, path)
	if err == nil {
		_ = oldFile.Close()
		oldID := oldRecord.ID
		if !validJarBackupVersionID(oldID) || oldID == b.id {
			oldID = newJarBackupID()
		}
		if _, exists := times[oldID]; !exists {
			oldKeyDir, openErr := openJarBackupDirAt(int(b.dir.Fd()), b.key)
			if openErr != nil {
				return openErr
			}
			err := writeJarVersionFromDir(oldKeyDir, oldRecord, versionsFD, oldID, false)
			_ = oldKeyDir.Close()
			if err != nil {
				return err
			}
			times[oldID] = oldRecord.Saved
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取现有上一版备份失败: %w", err)
	}

	// Carry forward all earlier retained versions via hard links.
	oldVersions, err := openJarBackupDirAt(int(b.dir.Fd()), b.key)
	if err == nil {
		versionsParent, openErr := openJarBackupDirAt(int(oldVersions.Fd()), jarBackupDirName)
		_ = oldVersions.Close()
		if openErr == nil {
			defer versionsParent.Close()
			entries, readErr := versionsParent.ReadDir(-1)
			if readErr != nil {
				return readErr
			}
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				id := entry.Name()
				if !validJarBackupVersionID(id) || id == b.id {
					continue
				}
				if _, exists := times[id]; exists {
					continue
				}
				src, openErr := openJarBackupDirAt(int(versionsParent.Fd()), id)
				if openErr != nil {
					continue
				}
				saved, metaErr := readJarBackupSaved(int(src.Fd()))
				if metaErr != nil {
					// 单个历史版本元数据损坏不应阻塞后续上传/还原；跳过该条目。
					_ = src.Close()
					continue
				}
				metaFile, _, _ := openPrivateBackupFile(int(src.Fd()), jarBackupMetadata)
				var meta jarBackupRecord
				if metaFile != nil {
					body, _ := io.ReadAll(io.LimitReader(metaFile, (16<<10)+1))
					_ = metaFile.Close()
					_ = json.Unmarshal(body, &meta)
				}
				err := writeJarVersionFromDir(src, meta, versionsFD, id, true)
				_ = src.Close()
				if err != nil {
					return err
				}
				times[id] = saved
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// Bound history inside staging only; published versions are untouched until swap.
	type versionEntry struct {
		id    string
		saved time.Time
	}
	ordered := make([]versionEntry, 0, len(times))
	for id, saved := range times {
		ordered = append(ordered, versionEntry{id: id, saved: saved})
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].saved.Equal(ordered[j].saved) {
			return ordered[i].id < ordered[j].id
		}
		return ordered[i].saved.Before(ordered[j].saved)
	})
	for len(ordered) > maxJarBackupVersions {
		drop := 0
		if ordered[0].id == b.id && len(ordered) > 1 {
			drop = 1
		}
		victim := ordered[drop].id
		sub, err := openJarBackupDirAt(versionsFD, victim)
		if err != nil {
			return err
		}
		subFD := int(sub.Fd())
		_ = unix.Unlinkat(subFD, jarBackupName, 0)
		_ = unix.Unlinkat(subFD, jarBackupMetadata, 0)
		_ = sub.Close()
		if err := unix.Unlinkat(versionsFD, victim, unix.AT_REMOVEDIR); err != nil {
			return err
		}
		ordered = append(ordered[:drop], ordered[drop+1:]...)
	}
	return versionsDir.Sync()
}

// writeJarVersionFromDir hard-links previous.jar from srcDir into a fresh
// versions/<id>/ under dstParent. With linkMetadata it also hard-links the
// metadata; otherwise it writes fresh metadata carrying record.ID.
func writeJarVersionFromDir(srcDir *os.File, record jarBackupRecord, dstParent int, id string, linkMetadata bool) error {
	if err := unix.Mkdirat(dstParent, id, 0700); err != nil {
		return err
	}
	sub, err := openJarBackupDirAt(dstParent, id)
	if err != nil {
		return err
	}
	defer sub.Close()
	subFD := int(sub.Fd())
	if err := linkJarBackupFile(int(srcDir.Fd()), jarBackupName, subFD, jarBackupName); err != nil {
		return err
	}
	if linkMetadata {
		if err := linkJarBackupFile(int(srcDir.Fd()), jarBackupMetadata, subFD, jarBackupMetadata); err != nil {
			return err
		}
	} else {
		record.ID = id
		if err := writeJarBackupMetadataFile(subFD, record); err != nil {
			return err
		}
	}
	return sub.Sync()
}

func openJarBackupDirAt(parentFD int, name string) (*os.File, error) {
	fd, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0777 != 0700 {
		unix.Close(fd)
		return nil, errors.New("历史备份目录权限不安全")
	}
	return os.NewFile(uintptr(fd), name), nil
}

func linkJarBackupFile(srcFD int, srcName string, dstFD int, dstName string) error {
	var stat unix.Stat_t
	if err := unix.Fstatat(srcFD, srcName, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0077 != 0 || stat.Nlink < 1 || stat.Nlink > maxJarBackupLinks {
		return errors.New("历史备份文件状态不安全")
	}
	return unix.Linkat(srcFD, srcName, dstFD, dstName, 0)
}

func writeJarBackupMetadataFile(dirFD int, record jarBackupRecord) error {
	fd, err := unix.Openat(dirFD, jarBackupMetadata, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), jarBackupMetadata)
	defer file.Close()
	if err := json.NewEncoder(file).Encode(record); err != nil {
		return err
	}
	return file.Sync()
}

func readJarBackupSaved(dirFD int) (time.Time, error) {
	file, _, err := openPrivateBackupFile(dirFD, jarBackupMetadata)
	if err != nil {
		return time.Time{}, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, (16<<10)+1))
	if err != nil {
		return time.Time{}, err
	}
	var record jarBackupRecord
	if json.Unmarshal(body, &record) != nil || record.Saved.IsZero() {
		return time.Time{}, errors.New("备份元数据无效")
	}
	return record.Saved, nil
}
