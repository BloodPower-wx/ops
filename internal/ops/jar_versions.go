package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type JarVersion struct {
	Path     string    `json:"path"`
	SHA256   string    `json:"sha256"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

type JarLaunch struct {
	Path        string    `json:"path"`
	SHA256      string    `json:"sha256"`
	ConfirmedAt time.Time `json:"confirmedAt"`
	PID         int       `json:"pid"`
}

type trackedJarLaunch struct {
	JarLaunch
	appDir   string
	identity string
}

// InspectJar hashes a snapshot of the named regular file for the selected
// application's version view. The group status poll does not call this.
func InspectJar(ctx context.Context, root, path string) (JarVersion, error) {
	version, _, err := inspectJar(ctx, root, path)
	return version, err
}

func inspectJar(ctx context.Context, root, path string) (JarVersion, unix.Stat_t, error) {
	file, before, err := openJarSnapshot(root, path)
	if err != nil {
		return JarVersion{}, before, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(jarVersionReader{ctx, file}, before.Size))
	if err != nil {
		return JarVersion{}, before, err
	}
	if size != before.Size || !unchangedJar(root, path, before) {
		return JarVersion{}, before, errors.New("JAR 在读取时发生变化")
	}
	return JarVersion{Path: path, SHA256: hex.EncodeToString(hash.Sum(nil)), Size: size,
		Modified: time.Unix(before.Mtim.Sec, before.Mtim.Nsec).UTC()}, before, nil
}

type jarVersionReader struct {
	ctx context.Context
	io.Reader
}

func (r jarVersionReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buffer)
}

func unchangedJar(root, path string, before unix.Stat_t) bool {
	file, after, err := openJarSnapshot(root, path)
	if err != nil {
		return false
	}
	file.Close()
	return before.Dev == after.Dev && before.Ino == after.Ino &&
		before.Size == after.Size && before.Mtim == after.Mtim && before.Ctim == after.Ctim
}

// Open each component without following links, as the project file viewer
// does. The nonblocking flag keeps an unexpected special file from hanging.
func openJarSnapshot(root, path string) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	if !filepath.IsLocal(path) || filepath.Clean(path) != path ||
		!strings.EqualFold(filepath.Ext(path), ".jar") {
		return nil, stat, errors.New("启动 JAR 不在可访问的应用路径内")
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if strings.HasPrefix(strings.ToLower(part), ".env") {
			return nil, stat, errors.New("启动 JAR 不在可访问的应用路径内")
		}
	}
	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open(root, flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, stat, err
	}
	for index, part := range parts {
		mode := flags
		if index < len(parts)-1 {
			mode |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, part, mode, 0)
		unix.Close(fd)
		if err != nil {
			return nil, stat, err
		}
		fd = next
	}
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, stat, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		unix.Close(fd)
		return nil, stat, errors.New("启动 JAR 必须是普通文件且不能是链接")
	}
	return os.NewFile(uintptr(fd), path), stat, nil
}

func (m *Manager) runLifecycle(ctx context.Context, service Service, action string) (string, error) {
	runner, builtin := m.runner.(*ScriptRunner)
	if !builtin || service.AppDir == "" || action == "stop" {
		return m.runner.Run(ctx, service, action)
	}
	lock, err := runner.lockJarLifecycle(ctx, service)
	if err != nil {
		// Preserve the script's own lock handling and diagnostic output.
		return runner.Run(ctx, service, action)
	}
	defer lock.close()
	return m.runTrackedLaunch(ctx, runner, service, action, lock.path, nil)
}

// A successful start can be a no-op when a process is already running.
// Confirm a new process under the same lifecycle lock as start/stop.
func (m *Manager) runTrackedLaunch(ctx context.Context, runner *ScriptRunner, service Service, action, lockPath string, expected *JarIdentity) (string, error) {
	before := runner.Status(ctx, service)
	if expected != nil && before.Status != "stopped" {
		return "", errors.New("无法确认应用已停止，未启动目标 JAR")
	}
	priorIdentity := ""
	if before.Status == "running" {
		if action == "start" || before.PID == nil {
			return runner.run(ctx, service, action, lockPath, nil)
		}
		priorIdentity = jarProcessIdentity(*before.PID)
		if priorIdentity == "" {
			return runner.run(ctx, service, action, lockPath, nil)
		}
	} else if before.Status != "stopped" {
		return runner.run(ctx, service, action, lockPath, nil)
	}
	version, snapshot, snapshotErr := snapshotLaunchJar(ctx, runner, service, expected)
	if expected != nil && snapshotErr != nil {
		return "", snapshotErr
	}
	output, err := runner.run(ctx, service, action, lockPath, expected)
	if err != nil || snapshotErr != nil {
		return output, err
	}
	path := version.Path
	launch, snapshotErr := runner.DescribeLaunch(ctx, service)
	if snapshotErr != nil || filepath.Clean(launch.Jar) != path || !unchangedJar(service.AppDir, path, snapshot) {
		return output, nil
	}
	after := runner.Status(ctx, service)
	if after.Status != "running" || after.PID == nil {
		return output, nil
	}
	identity := jarProcessIdentity(*after.PID)
	if identity == "" || before.PID != nil && *before.PID == *after.PID && priorIdentity == identity {
		return output, nil
	}
	tracked := trackedJarLaunch{JarLaunch: JarLaunch{
		Path: version.Path, SHA256: version.SHA256, ConfirmedAt: time.Now().UTC(), PID: *after.PID,
	}, appDir: service.AppDir, identity: identity}
	if err := m.saveJarLaunch(service.ID, tracked); err != nil {
		return output + "\n启动成功，但无法保存已启动的 JAR 版本记录。", nil
	}
	return output, nil
}

func (m *Manager) saveJarLaunch(id string, launch trackedJarLaunch) error {
	if m.repository != nil {
		if err := m.repository.saveJarLaunch(id, launch); err != nil {
			log.Printf("persist JAR launch for %q: %v", id, err)
			return err
		}
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jarLaunches[id] = launch
	return nil
}

func (m *Manager) JarActivation(ctx context.Context, service Service, disk *JarVersion) (*JarLaunch, string) {
	m.mu.RLock()
	tracked := m.jarLaunches[service.ID]
	m.mu.RUnlock()
	if m.repository != nil {
		var err error
		tracked, err = m.repository.loadJarLaunch(service.ID)
		if err != nil {
			log.Printf("read JAR launch for %q: %v", service.ID, err)
			return nil, "unknown"
		}
	}
	var last *JarLaunch
	sameProcess := false
	if tracked.appDir == service.AppDir && tracked.identity != "" {
		last = &tracked.JarLaunch
		sameProcess = jarProcessIdentity(tracked.PID) == tracked.identity
	}
	if last == nil && disk == nil {
		return nil, "unknown"
	}
	status := m.runner.Status(ctx, service)
	if status.Status == "stopped" && !sameProcess {
		return last, "stopped"
	}
	if !sameProcess || status.Status != "running" || status.PID == nil || *status.PID != tracked.PID || disk == nil {
		return last, "unknown"
	}
	if last.Path == disk.Path && last.SHA256 == disk.SHA256 {
		return last, "current"
	}
	return last, "pending"
}
