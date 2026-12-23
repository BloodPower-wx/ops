package ops

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type JarIdentity struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// StartJarRestart reserves the app before accepting an identity-bound restart.
func (m *Manager) StartJarRestart(id string, expected JarIdentity) (Job, error) {
	m.mu.Lock()
	service, ok := m.services[id]
	if !ok {
		m.mu.Unlock()
		return Job{}, ErrNotFound
	}
	runner, builtin := m.runner.(*ScriptRunner)
	if !builtin || service.AppDir == "" {
		m.mu.Unlock()
		return Job{}, fmt.Errorf("%w: 请先切换为内置管理", ErrConflict)
	}
	ids := []string{id}
	job, err := m.submitLocked(ids, Job{Action: "restart", TargetName: service.Name, Steps: makeSteps(ids, "restart")})
	if err == nil {
		job = cloneJob(job)
	}
	m.mu.Unlock()
	if err == nil {
		go m.execute(job.ID, false, func(ctx context.Context, service Service, _ string) (string, error) {
			locks, err := m.lockJarScopes(ctx, service, expected.Path)
			if err != nil {
				return "", err
			}
			defer locks.close()
			if _, _, err := snapshotLaunchJar(ctx, runner, service, &expected); err != nil {
				return "", err
			}
			stopped, err := runner.run(ctx, service, "stop", locks.own.path, nil)
			if err != nil {
				return stopped, err
			}
			// Keep the same delay between stopping and starting as app.sh restart.
			time.Sleep(2 * time.Second)
			started, err := m.runTrackedLaunch(ctx, runner, service, "start", locks.own.path, &expected)
			return strings.TrimSpace(stopped + "\n" + started), err
		}, nil)
	}
	return job, err
}

func snapshotLaunchJar(ctx context.Context, runner *ScriptRunner, service Service, expected *JarIdentity) (JarVersion, unix.Stat_t, error) {
	launch, err := runner.DescribeLaunch(ctx, service)
	path := filepath.Clean(launch.Jar)
	if expected != nil && (err != nil || path != expected.Path) {
		return JarVersion{}, unix.Stat_t{}, errors.New("启动 JAR 路径已变化或无法确认，请重新核对")
	}
	if err != nil {
		return JarVersion{}, unix.Stat_t{}, err
	}
	version, snapshot, err := inspectJar(ctx, service.AppDir, path)
	if expected != nil {
		if err != nil {
			return JarVersion{}, unix.Stat_t{}, fmt.Errorf("无法核对启动 JAR 的 SHA-256: %w", err)
		}
		if !strings.EqualFold(expected.SHA256, version.SHA256) {
			return JarVersion{}, unix.Stat_t{}, errors.New("启动 JAR 的 SHA-256 已变化，请重新核对")
		}
	}
	return version, snapshot, err
}
