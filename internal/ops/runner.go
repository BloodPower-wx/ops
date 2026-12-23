package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const MaxCommandOutput = 64 * 1024

type ServiceStatus struct {
	Status       string           `json:"status"`
	PID          *int             `json:"pid"`
	Port         string           `json:"port,omitempty"`
	StatusReason string           `json:"statusReason,omitempty"`
	Readiness    *ReadinessStatus `json:"readiness,omitempty"`
}

type Runner interface {
	Run(context.Context, Service, string) (string, error)
	Status(context.Context, Service) ServiceStatus
	CheckBuiltin(context.Context, string) error
	BuiltinLogPath(context.Context, string) (string, error)
	DescribeLaunch(context.Context, Service) (LaunchSettings, error)
}

type ScriptRunner struct {
	Timeout       time.Duration
	StatusTimeout time.Duration
	BuiltinScript string
	readiness     readinessSampler
}

func (r *ScriptRunner) command(ctx context.Context, service Service, args ...string) *exec.Cmd {
	if service.AppDir != "" {
		args = append([]string{r.BuiltinScript, "--app-dir", service.AppDir}, args...)
	} else {
		args = append([]string{service.Script}, args...)
	}
	return exec.CommandContext(ctx, "/bin/bash", args...)
}

func (r *ScriptRunner) CheckBuiltin(parent context.Context, appDir string) error {
	ctx, cancel := context.WithTimeout(parent, r.statusTimeout())
	defer cancel()
	cmd := r.command(ctx, Service{AppDir: appDir}, "check")
	output := &limitedBuffer{limit: 4096}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Run(); err != nil {
		if detail := strings.TrimSpace(output.String()); detail != "" {
			return errors.New(detail)
		}
		return err
	}
	return nil
}

func (r *ScriptRunner) BuiltinLogPath(parent context.Context, appDir string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, r.statusTimeout())
	defer cancel()
	cmd := r.command(ctx, Service{AppDir: appDir}, "log-path")
	output := &limitedBuffer{limit: 8192}
	cmd.Stdout = output
	if err := cmd.Run(); err != nil || output.Truncated() {
		return "", fmt.Errorf("无法识别脚本日志路径，请检查应用目录和 JAR 配置")
	}
	path, terminated := strings.CutSuffix(output.String(), "\x00")
	if !terminated || !filepath.IsAbs(path) || strings.ContainsRune(path, '\x00') {
		return "", fmt.Errorf("内置脚本返回了无效的日志路径")
	}
	return path, nil
}

func (r *ScriptRunner) Run(parent context.Context, service Service, action string) (string, error) {
	return r.run(parent, service, action, "", nil)
}

func (r *ScriptRunner) run(parent context.Context, service Service, action, lockPath string, expected *JarIdentity) (string, error) {
	if !validAction(action) {
		return "", fmt.Errorf("unsupported action %q", action)
	}
	ctx, cancel := context.WithTimeout(parent, r.timeout())
	defer cancel()
	args := []string{action}
	if lockPath != "" {
		args = append(args, "--locked", "--lock-path", lockPath)
	}
	if expected != nil {
		args = append(args, "--expect-jar", expected.Path, strings.ToLower(expected.SHA256))
	}
	if service.AppDir != "" && service.LaunchArgs != nil && action != "stop" {
		args = append(args, "--launch-args")
		args = append(args, service.LaunchArgs.JVMArgs...)
		args = append(args, "")
		args = append(args, service.LaunchArgs.AppArgs...)
	}
	cmd := r.command(ctx, service, args...)
	// A launched application can inherit the script's output pipes. Bound the
	// wait for those pipes while keeping cancellation scoped to the shell.
	cmd.WaitDelay = 100 * time.Millisecond
	var output limitedBuffer
	output.limit = MaxCommandOutput
	writer := &progressOutput{buffer: &output}
	writer.report, _ = parent.Value(outputReporterKey{}).(func(string))
	cmd.Stdout = writer
	cmd.Stderr = writer
	err := cmd.Run()
	text := output.String()
	if output.Truncated() {
		text += "\n[output truncated]"
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return text, fmt.Errorf("script timed out after %s", r.timeout())
		}
		return text, fmt.Errorf("script failed: %w", err)
	}
	return text, nil
}

func (r *ScriptRunner) Status(parent context.Context, service Service) ServiceStatus {
	status, _ := r.status(parent, service, "--diagnostics")
	return status
}

func (r *ScriptRunner) status(parent context.Context, service Service, details ...string) (ServiceStatus, string) {
	unknown := func(reason string) (ServiceStatus, string) {
		return ServiceStatus{Status: "unknown", StatusReason: reason}, ""
	}
	ctx, cancel := context.WithTimeout(parent, r.statusTimeout())
	defer cancel()
	builtin := service.AppDir != ""
	args := []string{"status", "--json"}
	if builtin {
		args = append(args, details...)
	}
	cmd := r.command(ctx, service, args...)
	// A status script can spawn helpers that inherit stdout. Cancel its process
	// group on timeout and bound the wait for any helper that detached itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 100 * time.Millisecond
	var output limitedBuffer
	output.limit = 16 * 1024
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return unknown("状态脚本执行超时，请检查脚本及系统负载")
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return unknown("状态检查已取消")
		}
		return unknown("状态脚本执行失败，请检查脚本及应用配置")
	}
	var payload struct {
		Status   string          `json:"status"`
		PID      *int            `json:"pid"`
		Port     json.RawMessage `json:"port"`
		Reason   json.RawMessage `json:"reason"`
		Probe    json.RawMessage `json:"probe"`
		ProbeKey json.RawMessage `json:"probeKey"`
	}
	if output.Truncated() || json.Unmarshal(bytes.TrimSpace(output.Bytes()), &payload) != nil ||
		(payload.Status != "running" && payload.Status != "stopped" && payload.Status != "unknown") ||
		(payload.PID != nil && *payload.PID < 1) {
		return unknown("状态脚本输出无效，请检查 status --json")
	}
	status := ServiceStatus{Status: payload.Status, PID: payload.PID}
	if len(payload.Port) > 0 {
		var port string
		if json.Unmarshal(payload.Port, &port) != nil {
			var number json.Number
			if json.Unmarshal(payload.Port, &number) == nil {
				port = number.String()
			}
		}
		if validPortNumber(port) {
			status.Port = port
		}
	}
	if payload.Status == "unknown" {
		status.StatusReason = "状态脚本无法确认进程状态"
		if builtin {
			var reason string
			_ = json.Unmarshal(payload.Reason, &reason)
			switch reason {
			case "unverified_pid":
				status.StatusReason = "PID 文件指向存活进程，但无法确认进程身份"
			case "unmanaged_process":
				status.StatusReason = "发现匹配的进程，请检查当前应用的 PID 文件"
			}
		}
	}
	var probeKey string
	if builtin && len(details) > 0 && details[0] != "--diagnostics" {
		var probe string
		_ = json.Unmarshal(payload.Probe, &probe)
		_ = json.Unmarshal(payload.ProbeKey, &probeKey)
		status.Readiness = readinessStatus(probe)
	}
	return status, probeKey
}

func (r *ScriptRunner) timeout() time.Duration {
	if r.Timeout <= 0 {
		return 2 * time.Minute
	}
	return r.Timeout
}

func (r *ScriptRunner) statusTimeout() time.Duration {
	if r.StatusTimeout > 0 {
		return r.StatusTimeout
	}
	if r.Timeout > 0 && r.Timeout < 5*time.Second {
		return r.Timeout
	}
	return 5 * time.Second
}

func validAction(action string) bool {
	return action == "start" || action == "stop" || action == "restart"
}

type progressOutput struct {
	buffer *limitedBuffer
	report func(string)
}

func (w *progressOutput) Write(data []byte) (int, error) {
	n, err := w.buffer.Write(data)
	if w.report != nil {
		w.report(w.buffer.String())
	}
	return n, err
}

type limitedBuffer struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	original := len(p)
	remaining := b.limit - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
			b.truncated = true
		}
		_, _ = b.buffer.Write(p)
	} else if len(p) > 0 {
		b.truncated = true
	}
	return original, nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func (b *limitedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buffer.Bytes()...)
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func clippedError(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}
