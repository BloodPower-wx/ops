package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

// jarBackupBaseName names a retained version after the original JAR plus the
// timestamp, mirroring frontend dist backups: cnt-auth-api.jar20261224152130.
// Without a trailing .jar it can never be globbed as an active JAR even if copied.
func jarBackupBaseName(record jarBackupRecord) string {
	base := filepath.Base(record.Path)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "app.jar"
	}
	return base + record.Saved.Local().Format("20060102150405")
}

// openJarBackupVersion opens a specific retained backup for path. An empty id or
// "legacy" refers to the current previous.jar (latest backup).
func (h *handler) openJarBackupVersion(root, path, id string) (*os.File, jarBackupRecord, unix.Stat_t, error) {
	if id == "" || id == "legacy" {
		return h.openPreviousJar(root, path)
	}
	if !validJarBackupVersionID(id) {
		return nil, jarBackupRecord{}, unix.Stat_t{}, errors.New("无效的历史版本编号")
	}
	backupRoot := h.jarBackupRoot()
	if backupRoot == "" {
		return nil, jarBackupRecord{}, unix.Stat_t{}, os.ErrNotExist
	}
	base, rootStat, err := openAppDir(backupRoot, ".")
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	defer base.Close()
	if rootStat.Mode&0777 != 0700 {
		return nil, jarBackupRecord{}, unix.Stat_t{}, errors.New("备份根目录权限不安全")
	}
	keyDir, err := openJarBackupDirAt(int(base.Fd()), jarBackupKey(root, path))
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	defer keyDir.Close()
	versionsDir, err := openJarBackupDirAt(int(keyDir.Fd()), jarBackupDirName)
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	defer versionsDir.Close()
	versionDir, err := openJarBackupDirAt(int(versionsDir.Fd()), id)
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	defer versionDir.Close()

	versionFD := int(versionDir.Fd())
	metaFile, _, err := openPrivateBackupFile(versionFD, jarBackupMetadata)
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	defer metaFile.Close()
	body, err := io.ReadAll(io.LimitReader(metaFile, (16<<10)+1))
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	var record jarBackupRecord
	if len(body) > (16<<10) || json.Unmarshal(body, &record) != nil ||
		record.Path != path || !validJarDigest(record.SHA256) || record.Size < 0 ||
		(record.ID != "" && record.ID != id) {
		return nil, jarBackupRecord{}, unix.Stat_t{}, errors.New("历史备份元数据无效或路径不匹配")
	}
	file, stat, err := openPrivateBackupFile(versionFD, jarBackupName)
	if err != nil {
		return nil, jarBackupRecord{}, unix.Stat_t{}, err
	}
	if record.Size != stat.Size {
		_ = file.Close()
		return nil, jarBackupRecord{}, unix.Stat_t{}, errors.New("历史备份大小与记录不匹配")
	}
	record.ID = id
	record.Name = jarBackupBaseName(record)
	return file, record, stat, nil
}

// listJarBackups returns retained backups newest first. Legacy single-slot
// backups created before versioned history are surfaced with id "legacy".
func (h *handler) listJarBackups(root, path string) []jarBackupRecord {
	backups := make([]jarBackupRecord, 0)
	backupRoot := h.jarBackupRoot()
	if backupRoot == "" {
		return backups
	}
	base, rootStat, err := openAppDir(backupRoot, ".")
	if err != nil || rootStat.Mode&0777 != 0700 {
		if base != nil {
			_ = base.Close()
		}
		return backups
	}
	defer base.Close()
	keyDir, err := openJarBackupDirAt(int(base.Fd()), jarBackupKey(root, path))
	if err != nil {
		return backups
	}
	defer keyDir.Close()
	versionsDir, err := openJarBackupDirAt(int(keyDir.Fd()), jarBackupDirName)
	if err == nil {
		defer versionsDir.Close()
		entries, readErr := versionsDir.ReadDir(-1)
		if readErr == nil {
			for _, entry := range entries {
				id := entry.Name()
				if !validJarBackupVersionID(id) {
					continue
				}
				versionDir, openErr := openJarBackupDirAt(int(versionsDir.Fd()), id)
				if openErr != nil {
					continue
				}
				metaFile, _, metaErr := openPrivateBackupFile(int(versionDir.Fd()), jarBackupMetadata)
				if metaErr == nil {
					body, readMetaErr := io.ReadAll(io.LimitReader(metaFile, (16<<10)+1))
					_ = metaFile.Close()
					var record jarBackupRecord
					if readMetaErr == nil && len(body) <= (16<<10) && json.Unmarshal(body, &record) == nil &&
						record.Path == path && validJarDigest(record.SHA256) {
						record.ID = id
						backups = append(backups, record)
					}
				}
				_ = versionDir.Close()
			}
		}
	}
	// Surface an unmigrated legacy previous.jar that has no versions entry yet.
	if len(backups) == 0 {
		if file, record, _, openErr := h.openPreviousJar(root, path); openErr == nil {
			_ = file.Close()
			if !validJarBackupVersionID(record.ID) {
				record.ID = "legacy"
				backups = append(backups, record)
			}
		}
	}
	sort.Slice(backups, func(i, j int) bool {
		if backups[i].Saved.Equal(backups[j].Saved) {
			return backups[i].ID > backups[j].ID
		}
		return backups[i].Saved.After(backups[j].Saved)
	})
	used := map[string]int{}
	for i := range backups {
		base := jarBackupBaseName(backups[i])
		used[base]++
		if count := used[base]; count > 1 {
			backups[i].Name = fmt.Sprintf("%s-%d", base, count)
		} else {
			backups[i].Name = base
		}
	}
	return backups
}

func (h *handler) jarBackups(w http.ResponseWriter, r *http.Request) {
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
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	problem := ""
	if path != "" {
		if !validJarPath(path) {
			writeError(w, 400, "无效的 JAR 相对路径")
			return
		}
	} else if launch, err := h.launchJar(r.Context(), id); err == nil {
		path = launch.Jar
	} else {
		problem = "无法确认当前启动 JAR 路径（请检查 APP_JAR 配置）。原路径下的历史备份仍保留在服务器 jar-backups 目录中，确认启动路径后再还原。"
	}
	if path == "" {
		writeJSON(w, 200, map[string]any{"path": "", "backups": []jarBackupRecord{}, "limit": maxJarBackupVersions, "problem": problem})
		return
	}
	writeJSON(w, 200, map[string]any{
		"path":    path,
		"backups": h.listJarBackups(service.AppDir, path),
		"limit":   maxJarBackupVersions,
	})
}
