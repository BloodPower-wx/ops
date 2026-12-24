package web

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"io/fs"
	"jarops/internal/ops"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const maxFileBytes = 512 << 10

func validateAppPath(relative string) error {
	if filepath.IsAbs(relative) || (relative != "." && (filepath.Clean(relative) != relative || strings.HasPrefix(relative, "../") || relative == "..")) || strings.ContainsRune(relative, 0) {
		return fmt.Errorf("invalid path")
	}
	for part := range strings.SplitSeq(relative, "/") {
		if part == ".." || strings.HasPrefix(strings.ToLower(part), ".env") {
			return fmt.Errorf("path is not available")
		}
	}
	return nil
}

// openAppFile walks from a directory descriptor without following any symlink.
func openAppFile(root, relative string) (*os.File, unix.Stat_t, error) {
	return openAppPath(root, relative, false)
}

func openAppDir(root, relative string) (*os.File, unix.Stat_t, error) {
	return openAppPath(root, relative, true)
}

func openAppPath(root, relative string, directory bool) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	if relative == "" {
		relative = "."
	}
	if err := validateAppPath(relative); err != nil {
		return nil, stat, err
	}
	parts := strings.Split(relative, "/")
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, stat, err
	}
	if relative != "." {
		for index, part := range parts {
			flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
			if directory || index < len(parts)-1 {
				flags |= unix.O_DIRECTORY
			}
			next, err := unix.Openat(fd, part, flags, 0)
			unix.Close(fd)
			if err != nil {
				return nil, stat, err
			}
			fd = next
		}
	}
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, stat, err
	}
	typ := stat.Mode & unix.S_IFMT
	if typ != unix.S_IFDIR && (typ != unix.S_IFREG || stat.Nlink != 1) {
		unix.Close(fd)
		return nil, stat, fmt.Errorf("unsupported file type")
	}
	return os.NewFile(uintptr(fd), relative), stat, nil
}

func (h *handler) browseFiles(w http.ResponseWriter, r *http.Request) {
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, 404, "service not found")
		return
	}
	root := service.AppDir
	if root == "" {
		root = filepath.Dir(service.Script)
	}
	relative := r.URL.Query().Get("path")
	file, stat, err := openAppFile(root, relative)
	if err != nil {
		writeError(w, 400, "无法访问该路径")
		return
	}
	defer file.Close()
	if stat.Mode&unix.S_IFMT == unix.S_IFDIR {
		entries, err := file.ReadDir(-1)
		if err != nil {
			writeError(w, 500, "无法读取目录")
			return
		}
		type entry struct {
			Name      string `json:"name"`
			Directory bool   `json:"directory"`
			Size      int64  `json:"size"`
			Modified  string `json:"modified"`
			Available bool   `json:"available"`
		}
		result := make([]entry, 0, len(entries))
		for _, item := range entries {
			child, _, openErr := openAppFile(root, filepath.Join(relative, item.Name()))
			if openErr != nil {
				result = append(result, entry{Name: item.Name(), Directory: item.IsDir(), Available: false})
				continue
			}
			info, statErr := child.Stat()
			child.Close()
			if statErr != nil {
				continue
			}
			result = append(result, entry{Name: item.Name(), Directory: info.IsDir(), Size: info.Size(), Modified: info.ModTime().UTC().Format("2006-01-02T15:04:05Z"), Available: true})
		}
		writeJSON(w, 200, map[string]any{"type": "directory", "entries": result})
		return
	}
	fileInfo, err := file.Stat()
	if err != nil {
		writeError(w, 500, "无法读取文件信息")
		return
	}
	modified := fileInfo.ModTime().UTC().Format("2006-01-02T15:04:05Z")
	switch strings.ToLower(filepath.Ext(relative)) {
	case ".jar", ".war", ".class", ".zip", ".gz", ".tar", ".7z":
		writeJSON(w, 200, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": false})
		return
	}
	if stat.Size > maxFileBytes {
		writeJSON(w, 200, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": false})
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		writeError(w, 500, "无法读取文件")
		return
	}
	if len(data) > maxFileBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		writeJSON(w, 200, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": false})
		return
	}
	digest := sha256.Sum256(data)
	writeJSON(w, 200, map[string]any{"type": "file", "size": stat.Size, "modified": modified, "preview": true, "content": string(data), "version": hex.EncodeToString(digest[:])})
}

var errFileChanged = errors.New("file changed")

func editableConfig(path string) bool {
	if !strings.HasPrefix(path, "config/") {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yml", ".yaml", ".properties", ".json", ".xml":
		return true
	}
	return false
}

func validateConfig(path string, data []byte) error {
	if !editableConfig(path) || len(data) > maxFileBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("文件类型或内容不受支持")
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		if !json.Valid(data) {
			return fmt.Errorf("JSON 格式不正确")
		}
	case ".xml":
		decoder := xml.NewDecoder(bytes.NewReader(data))
		depth, roots := 0, 0
		for {
			token, err := decoder.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("XML 格式不正确: %v", err)
			}
			switch value := token.(type) {
			case xml.StartElement:
				if depth == 0 {
					roots++
				}
				depth++
			case xml.EndElement:
				depth--
			case xml.CharData:
				if depth == 0 && len(bytes.TrimSpace(value)) != 0 {
					return fmt.Errorf("XML 根元素之外存在文本")
				}
			}
		}
		if roots != 1 || depth != 0 {
			return fmt.Errorf("XML 必须包含一个根元素")
		}
	case ".yml", ".yaml":
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var node yaml.Node
			err := decoder.Decode(&node)
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("YAML 格式不正确: %v", err)
			}
		}
	}
	return nil
}

func (h *handler) validateFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 4*maxFileBytes); err != nil {
		writeError(w, 400, "无效请求")
		return
	}
	if err := validateConfig(path, []byte(body.Content)); err != nil {
		writeError(w, 422, err.Error())
		return
	}
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, 404, "service not found")
		return
	}
	root := service.AppDir
	if root == "" {
		root = filepath.Dir(service.Script)
	}
	file, _, err := openAppFile(root, path)
	if err != nil {
		writeError(w, 400, "无法访问文件")
		return
	}
	file.Close()
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) saveFile(w http.ResponseWriter, r *http.Request) {
	path, version := r.URL.Query().Get("path"), r.Header.Get("If-Match")
	if version == "" {
		writeError(w, 428, "需要文件版本")
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSONWithLimit(w, r, &body, 4*maxFileBytes); err != nil {
		writeError(w, 400, "无效请求")
		return
	}
	data := []byte(body.Content)
	if err := validateConfig(path, data); err != nil {
		writeError(w, 422, err.Error())
		return
	}
	h.inventoryMu.Lock()
	defer h.inventoryMu.Unlock()
	err := h.manager.WithReservedService(r.PathValue("id"), func(service ops.Service) error {
		root := service.AppDir
		if root == "" {
			root = filepath.Dir(service.Script)
		}
		file, info, err := openAppFile(root, path)
		if err != nil {
			return err
		}
		defer file.Close()
		if info.Size > maxFileBytes {
			return fmt.Errorf("文件过大")
		}
		original, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(original)
		if hex.EncodeToString(sum[:]) != version {
			return errFileChanged
		}
		if !filepath.IsAbs(h.config.Server.DBPath) {
			return fmt.Errorf("备份目录不可用")
		}
		backupDir := filepath.Join(filepath.Dir(h.config.Server.DBPath), "config-backups")
		if err = os.MkdirAll(backupDir, 0700); err != nil {
			return err
		}
		dirInfo, err := os.Lstat(backupDir)
		if err != nil || !dirInfo.IsDir() || dirInfo.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("备份目录权限不安全")
		}
		key := sha256.Sum256([]byte(root + "\x00" + path))
		backupName := hex.EncodeToString(key[:])
		backup, err := os.CreateTemp(backupDir, ".backup-")
		if err != nil {
			return err
		}
		backupTemp := backup.Name()
		defer os.Remove(backupTemp)
		if _, err = backup.Write(original); err == nil {
			err = backup.Sync()
		}
		if closeErr := backup.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		parent, _, err := openAppFile(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		defer parent.Close()
		var random [16]byte
		if _, err = rand.Read(random[:]); err != nil {
			return err
		}
		tempName := ".jarops-" + hex.EncodeToString(random[:])
		parentFD := int(parent.Fd())
		tempFD, err := unix.Openat(parentFD, tempName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
		if err != nil {
			return err
		}
		defer unix.Unlinkat(parentFD, tempName, 0)
		temp := os.NewFile(uintptr(tempFD), tempName)
		// 非 root 不能 chown 给其他账号（EPERM），不应因此中断本可通过目录写权限完成的替换；
		// 权限位保持 0600 直到写完并 Sync，在提交替换前再恢复。
		if chownErr := unix.Fchown(tempFD, int(info.Uid), int(info.Gid)); chownErr != nil && !errors.Is(chownErr, unix.EPERM) && !errors.Is(chownErr, unix.EINVAL) {
			err = chownErr
		}
		if err == nil {
			_, err = temp.Write(data)
		}
		if err == nil {
			err = temp.Sync()
		}
		if err == nil {
			err = unix.Fchmod(tempFD, uint32(info.Mode&07777))
		}
		if closeErr := temp.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		current, currentStat, err := openAppFile(root, path)
		if err != nil {
			return err
		}
		currentData, err := io.ReadAll(io.LimitReader(current, maxFileBytes+1))
		current.Close()
		if err != nil {
			return err
		}
		currentSum := sha256.Sum256(currentData)
		if currentStat.Ino != info.Ino || currentStat.Dev != info.Dev || currentSum != sum {
			return errFileChanged
		}
		if err = os.Rename(backupTemp, filepath.Join(backupDir, backupName)); err != nil {
			return err
		}
		if err = unix.Renameat(parentFD, tempName, parentFD, filepath.Base(path)); err != nil {
			return err
		}
		return unix.Fsync(parentFD)
	})
	if errors.Is(err, errFileChanged) {
		writeError(w, 412, "文件已变化，请重新对比")
		return
	}
	if errors.Is(err, ops.ErrConflict) {
		writeError(w, 409, err.Error())
		return
	}
	if errors.Is(err, ops.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		writeError(w, 404, "文件不存在")
		return
	}
	if err != nil {
		writeError(w, 400, "保存失败："+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) previousFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if !editableConfig(path) {
		writeError(w, 400, "不支持的文件")
		return
	}
	service, ok := h.manager.Service(r.PathValue("id"))
	if !ok {
		writeError(w, 404, "service not found")
		return
	}
	root := service.AppDir
	if root == "" {
		root = filepath.Dir(service.Script)
	}
	current, _, err := openAppFile(root, path)
	if err != nil {
		writeError(w, 400, "无法访问文件")
		return
	}
	current.Close()
	if !filepath.IsAbs(h.config.Server.DBPath) {
		writeError(w, 404, "没有上一版")
		return
	}
	key := sha256.Sum256([]byte(root + "\x00" + path))
	backup, _, err := openAppFile(filepath.Join(filepath.Dir(h.config.Server.DBPath), "config-backups"), hex.EncodeToString(key[:]))
	if err != nil {
		writeError(w, 404, "没有上一版")
		return
	}
	defer backup.Close()
	data, err := io.ReadAll(io.LimitReader(backup, maxFileBytes+1))
	if err != nil || len(data) > maxFileBytes || !utf8.Valid(data) {
		writeError(w, 500, "无法读取上一版")
		return
	}
	writeJSON(w, 200, map[string]string{"content": string(data)})
}
