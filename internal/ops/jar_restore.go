package ops

import (
	"context"
	"errors"
	"fmt"
)

const (
	verifyJar  = "verify-jar"
	restoreJar = "restore-jar"
)

// JarRestore supplies the filesystem steps for a managed single-app restore.
type JarRestore struct {
	Path        string
	Verify      func(context.Context, Service) (string, error)
	CheckTarget func(context.Context, Service) error
	Replace     func(context.Context, Service) (string, error)
	Cleanup     func()
}

func (m *Manager) StartJarRestore(id string, restore JarRestore) (Job, error) {
	m.mu.Lock()
	service, exists := m.services[id]
	if !exists {
		m.mu.Unlock()
		return Job{}, ErrNotFound
	}
	if service.AppDir == "" {
		m.mu.Unlock()
		return Job{}, fmt.Errorf("%w: 请先切换为内置管理", ErrConflict)
	}
	runner, ok := m.runner.(*ScriptRunner)
	if !ok {
		m.mu.Unlock()
		return Job{}, errors.New("JAR 恢复需要内置启停脚本")
	}
	ids := []string{id}
	steps := make([]Step, 0, 4)
	for _, action := range []string{verifyJar, "stop", restoreJar, "start"} {
		steps = append(steps, Step{ServiceID: id, Action: action, Status: "pending"})
	}
	job, err := m.submitLocked(ids, Job{Action: restoreJar, TargetName: service.Name, Steps: steps})
	if err == nil {
		job = cloneJob(job)
	}
	m.mu.Unlock()
	if err == nil {
		var locks *jarScopeLocks
		cleanup := func() {
			if locks != nil {
				defer locks.close()
			}
			restore.Cleanup()
		}
		go m.execute(job.ID, false, func(ctx context.Context, service Service, action string) (string, error) {
			switch action {
			case verifyJar:
				return restore.Verify(ctx, service)
			case restoreJar:
				if m.runner.Status(ctx, service).Status != "stopped" {
					return "", errors.New("无法确认应用已停止，未恢复 JAR")
				}
				return restore.Replace(ctx, service)
			case "stop":
				acquired, err := m.lockJarScopes(ctx, service, restore.Path)
				if err != nil {
					return "", err
				}
				locks = acquired
				if err := restore.CheckTarget(ctx, service); err != nil {
					return "", err
				}
				switch m.runner.Status(ctx, service).Status {
				case "stopped":
					return "应用已停止", nil
				case "running":
					return runner.run(ctx, service, action, locks.own.path, nil)
				default:
					return "", errors.New("无法确认应用状态，请检查进程后重试")
				}
			case "start":
				if err := restore.CheckTarget(ctx, service); err != nil {
					return "", err
				}
				if runner.Status(ctx, service).Status != "stopped" {
					return "", errors.New("应用状态在恢复期间已变化，请核对运行进程")
				}
				output, err := m.runTrackedLaunch(ctx, runner, service, action, locks.own.path, nil)
				if err == nil && runner.Status(ctx, service).Status != "running" {
					err = errors.New("启动脚本已返回，但无法确认恢复后的应用正在运行")
				}
				return output, err
			default:
				return "", fmt.Errorf("未知 JAR 恢复步骤 %q", action)
			}
		}, cleanup)
	}
	return job, err
}
