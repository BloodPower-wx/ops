package ops

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

type jarLifecycleLock struct {
	path string
	fds  []int
}

type jarScopeLocks struct {
	apps  []Service
	locks []*jarLifecycleLock
	own   *jarLifecycleLock
}

const stableJarLockPath = "run/.jar-ops-lifecycle.lock"

func (l *jarScopeLocks) close() {
	for _, lock := range slices.Backward(l.locks) {
		lock.close()
	}
}

func (m *Manager) lockJarScopes(ctx context.Context, service Service, path string) (*jarScopeLocks, error) {
	runner, builtin := m.runner.(*ScriptRunner)
	if !builtin || service.AppDir == "" {
		return nil, fmt.Errorf("%w: 请先切换为内置管理", ErrConflict)
	}
	target := filepath.Join(service.AppDir, path)
	dirs := map[string]Service{service.AppDir: service}
	m.mu.RLock()
	for _, candidate := range m.services {
		if candidate.AppDir == "" || candidate.AppDir == service.AppDir {
			continue
		}
		if relative, err := filepath.Rel(candidate.AppDir, target); err == nil && filepath.IsLocal(relative) && relative != "." {
			dirs[candidate.AppDir] = candidate
		}
	}
	m.mu.RUnlock()

	scopes := &jarScopeLocks{apps: make([]Service, 0, len(dirs))}
	for _, app := range dirs {
		scopes.apps = append(scopes.apps, app)
	}
	slices.SortFunc(scopes.apps, func(a, b Service) int { return strings.Compare(a.AppDir, b.AppDir) })
	for _, app := range scopes.apps {
		lock, err := runner.lockJarLifecycle(ctx, app)
		if err != nil {
			scopes.close()
			return nil, err
		}
		scopes.locks = append(scopes.locks, lock)
		if app.AppDir == service.AppDir {
			scopes.own = lock
		}
	}
	return scopes, nil
}

func (l *jarLifecycleLock) close() {
	for _, fd := range slices.Backward(l.fds) {
		unix.Close(fd)
	}
}

func (r *ScriptRunner) jarLifecyclePaths(parent context.Context, service Service) ([]string, error) {
	ctx, cancel := context.WithTimeout(parent, r.statusTimeout())
	defer cancel()
	var output limitedBuffer
	output.limit = 8192
	cmd := r.command(ctx, service, "lock-path")
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil || output.Truncated() {
		return nil, errors.New("无法读取内置脚本的应用锁路径")
	}
	encoded, valid := strings.CutSuffix(output.String(), "\x00")
	paths := strings.Split(encoded, "\x00")
	if !valid || len(paths) > 2 || len(paths) == 2 && (paths[0] != stableJarLockPath || paths[0] == paths[1]) {
		return nil, errors.New("内置脚本返回了无效的应用锁路径")
	}
	for _, path := range paths {
		name := filepath.Base(path)
		if path != "run/"+name || !strings.HasSuffix(name, ".lock") {
			return nil, errors.New("内置脚本返回了无效的应用锁路径")
		}
	}
	return paths, nil
}

// lockJarLifecycle takes the same file lock as the built-in start/stop script.
// Its descriptors stay in the panel and are never inherited by the JVM.
func (r *ScriptRunner) lockJarLifecycle(parent context.Context, service Service) (*jarLifecycleLock, error) {
	paths, err := r.jarLifecyclePaths(parent, service)
	if err != nil {
		return nil, err
	}

	const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW
	appDir, err := unix.Open(service.AppDir, dirFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("无法打开应用目录以获取应用锁: %w", err)
	}
	defer unix.Close(appDir)
	if err = unix.Mkdirat(appDir, "run", 0777); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, fmt.Errorf("无法创建应用运行目录: %w", err)
	}
	runDir, err := unix.Openat(appDir, "run", dirFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("无法打开应用运行目录以获取应用锁: %w", err)
	}
	defer unix.Close(runDir)

	lock := &jarLifecycleLock{}
	acquire := func(path string) error {
		fd, err := openJarLifecycleLock(runDir, filepath.Base(path))
		if err == nil {
			lock.fds = append(lock.fds, fd)
			lock.path = path
		}
		return err
	}
	if err := acquire(paths[0]); err != nil {
		return nil, err
	}
	if paths[0] == stableJarLockPath {
		// Resolve the compatibility lock after excluding newer scripts that
		// could already have changed the selected JAR while we acquired it.
		paths, err = r.jarLifecyclePaths(parent, service)
		if err == nil && paths[0] != stableJarLockPath {
			err = errors.New("应用锁在读取期间已变化，请重试")
		}
		if err == nil && len(paths) == 2 {
			err = acquire(paths[1])
		}
		if err != nil {
			lock.close()
			return nil, err
		}
	}
	return lock, nil
}

func openJarLifecycleLock(runDir int, name string) (int, error) {
	fd, err := unix.Openat(runDir, name, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0666)
	if err != nil {
		return -1, fmt.Errorf("无法打开应用锁文件: %w", err)
	}
	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		unix.Close(fd)
		return -1, errors.New("应用锁不是可用的普通文件")
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return -1, fmt.Errorf("%w: 其他进程正在进行应用启停，请稍后重试", ErrConflict)
		}
		return -1, fmt.Errorf("无法获取应用锁: %w", err)
	}
	return fd, nil
}
