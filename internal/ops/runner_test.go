package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestScriptRunnerCapturesConcurrentStdoutAndStderr(t *testing.T) {
	script := filepath.Join(t.TempDir(), "noisy.sh")
	contents := `#!/usr/bin/env bash
for i in {1..500}; do printf 'stderr-%s\n' "$i" >&2; done &
for i in {1..500}; do printf 'stdout-%s\n' "$i"; done
wait
`
	if err := os.WriteFile(script, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &ScriptRunner{Timeout: 5 * time.Second}
	output, err := runner.Run(context.Background(), Service{Script: script}, "start")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !strings.Contains(output, "stdout-1") || !strings.Contains(output, "stderr-1") {
		t.Fatalf("combined output misses stdout or stderr: %q", output)
	}
}

func TestScriptRunnerReturnsUnknownWhenStatusCommandFails(t *testing.T) {
	for _, scriptBody := range []string{
		"#!/usr/bin/env bash\necho not-json\n",
		"#!/usr/bin/env bash\necho '{\"status\":\"running\",\"pid\":42}'\nexit 1\n",
	} {
		script := filepath.Join(t.TempDir(), "status.sh")
		if err := os.WriteFile(script, []byte(scriptBody), 0o600); err != nil {
			t.Fatal(err)
		}
		status := (&ScriptRunner{StatusTimeout: time.Second}).Status(context.Background(), Service{Script: script})
		if status.Status != "unknown" || status.PID != nil {
			t.Fatalf("Status() = %#v, want unknown with no PID", status)
		}
	}
}

func TestScriptRunnerStatusReportsConfiguredPort(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
	}{
		{"string port", `echo '{"status":"running","pid":42,"port":"8080"}'`, "8080"},
		{"number port", `echo '{"status":"running","pid":42,"port":9090}'`, "9090"},
		{"invalid port", `echo '{"status":"running","pid":42,"port":"not-a-port"}'`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "status.sh")
			if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\n"+test.body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			status := (&ScriptRunner{StatusTimeout: time.Second}).Status(context.Background(), Service{Script: script})
			if status.Status != "running" || status.Port != test.want {
				t.Fatalf("Status() = %#v, want running with port %q", status, test.want)
			}
		})
	}
}

func TestScriptRunnerStatusDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want string
	}{
		{"invalid", `echo 'invalid secret'`, "状态脚本输出无效，请检查 status --json"},
		{"failure", `echo 'private stderr' >&2; exit 1`, "状态脚本执行失败，请检查脚本及应用配置"},
		{"timeout", `sleep 10`, "状态脚本执行超时，请检查脚本及系统负载"},
		{"legacy", `echo '{"status":"unknown","pid":null,"statusReason":"private script data"}'`, "状态脚本无法确认进程状态"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "app.sh")
			if err := os.WriteFile(script, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			status := (&ScriptRunner{StatusTimeout: 250 * time.Millisecond}).Status(t.Context(), Service{Script: script})
			if status.Status != "unknown" || status.PID != nil || status.StatusReason != test.want {
				t.Fatalf("Status() = %#v, want unknown with reason %q", status, test.want)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("Status() took %s after child inherited an output pipe", elapsed)
			}
		})
	}
}

func TestBuiltinStatusWithReadiness(t *testing.T) {
	dir := t.TempDir()
	service := Service{AppDir: dir}
	for _, name := range []string{"config", "run", "bin", fmt.Sprintf("proc/%d", os.Getpid())} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("app.jar", "")
	write("run/app.pid", fmt.Sprintf("%d\n", os.Getpid()))
	write(fmt.Sprintf("proc/%d/cmdline", os.Getpid()), "java\x00-jar\x00app.jar\x00")
	if err := os.Symlink(dir, filepath.Join(dir, fmt.Sprintf("proc/%d/cwd", os.Getpid()))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APP_PROC_ROOT", filepath.Join(dir, "proc"))
	t.Setenv("HEALTHCHECK_URL", "")
	t.Setenv("APP_PORT", "")
	t.Setenv("ENABLE_PORT_CHECK", "true")
	t.Setenv("PROBE_CALLED", filepath.Join(dir, "probe-called"))
	write("bin/curl", "#!/bin/bash\ntouch \"$PROBE_CALLED\"\necho sensitive >&2\nexit \"$PROBE_EXIT\"\n")
	write("bin/ss", "#!/bin/bash\necho 'LISTEN 0 128 0.0.0.0:8080 0.0.0.0:*'\nexit \"$PORT_EXIT\"\n")
	write("config/.env", "APP_JAR=app.jar\nHEALTHCHECK_URL=http://user:secret@example.test/health?token=secret\nAPP_PORT=8080\n")
	t.Setenv("PROBE_EXIT", "22")
	t.Setenv("PORT_EXIT", "0")
	script, err := filepath.Abs("../../app.sh")
	if err != nil {
		t.Fatal(err)
	}
	runner := &ScriptRunner{BuiltinScript: script}
	fast := runner.Status(t.Context(), service)
	if fast.Status != "running" || fast.PID == nil || *fast.PID != os.Getpid() || fast.Readiness != nil {
		t.Fatalf("Status() = %#v, want running without readiness", fast)
	}
	if fast.Port != "8080" {
		t.Fatalf("Status() port = %q, want 8080 from config/.env", fast.Port)
	}
	if _, err := os.Stat(filepath.Join(dir, "probe-called")); !os.IsNotExist(err) {
		t.Fatalf("process-only check called curl, stat returned %v", err)
	}
	for _, test := range []struct {
		name, config, exit, portExit string
		process, readiness, reason   string
	}{
		{"HTTP failure takes precedence over listening port", "HEALTHCHECK_URL=http://user:secret@example.test/health?token=secret\nAPP_PORT=8080\n", "22", "0", "running", "not_ready", "健康检查 URL 返回了错误状态"},
		{"HTTP success", "HEALTHCHECK_URL=http://example.test/health\n", "0", "0", "running", "ready", ""},
		{"HTTP timeout", "HEALTHCHECK_URL=http://example.test/health\n", "28", "0", "running", "not_ready", "健康检查 URL 请求超时"},
		{"port listening", "APP_PORT=8080\nENABLE_PORT_CHECK=yes\n", "22", "0", "running", "ready", ""},
		{"cannot read port table", "APP_PORT=8080\n", "22", "1", "running", "unknown", "无法读取监听端口，请检查 ss 或 netstat"},
		{"port disabled", "APP_PORT=8080\nENABLE_PORT_CHECK=false\n", "22", "0", "running", "", ""},
		{"stale PID", "APP_PORT=8080\n", "22", "0", "stopped", "unknown", "应用进程未运行，未执行就绪检查"},
		{"unverified PID", "APP_PORT=8080\n", "22", "0", "unknown", "unknown", "无法确认进程身份，未执行就绪检查"},
	} {
		t.Run(test.name, func(t *testing.T) {
			write("config/.env", "APP_JAR=app.jar\n"+test.config)
			t.Setenv("PROBE_EXIT", test.exit)
			t.Setenv("PORT_EXIT", test.portExit)
			if test.process == "stopped" {
				write("run/app.pid", "99999999\n")
			}
			if test.process == "unknown" {
				write("run/app.pid", fmt.Sprintf("%d\n", os.Getpid()))
				t.Setenv("APP_PROC_ROOT", filepath.Join(dir, "missing-proc"))
			}
			start := time.Now().Add(-time.Second)
			got, _ := runner.status(t.Context(), service, "--readiness")
			if got.Status != test.process {
				t.Fatalf("process status = %q, want %q", got.Status, test.process)
			}
			if test.process == "unknown" && got.StatusReason != "PID 文件指向存活进程，但无法确认进程身份" {
				t.Fatalf("unknown process reason = %q", got.StatusReason)
			}
			if test.readiness == "" {
				if got.Readiness != nil {
					t.Fatalf("no configured readiness check, got %#v", got.Readiness)
				}
				return
			}
			if got.Readiness == nil || got.Readiness.Status != test.readiness || got.Readiness.Reason != test.reason {
				t.Fatalf("readiness = %#v, want %q, %q", got.Readiness, test.readiness, test.reason)
			}
			checkedAt := got.Readiness.CheckedAt
			if test.process == "running" {
				if checkedAt == nil || checkedAt.Before(start) || checkedAt.Location() != time.UTC {
					t.Fatalf("readiness checkedAt = %v, want recent UTC timestamp", checkedAt)
				}
			} else if checkedAt != nil {
				t.Fatalf("probe skipped, checkedAt = %v", checkedAt)
			}
			encoded, err := json.Marshal(got)
			if err != nil || strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "sensitive") || strings.Contains(string(encoded), "example.test") {
				t.Fatalf("unexpected JSON %q, err %v", encoded, err)
			}
			if test.process == "stopped" {
				if pid, err := os.ReadFile(filepath.Join(dir, "run/app.pid")); err != nil || string(pid) != "99999999\n" {
					t.Fatalf("status changed stale PID file: %q, %v", pid, err)
				}
			}
		})
	}
}

func TestScriptRunnerTimesOutLifecycleCommand(t *testing.T) {
	script := filepath.Join(t.TempDir(), "slow.sh")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\necho starting\nsleep 3 &\nwait\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	output, err := (&ScriptRunner{Timeout: 500 * time.Millisecond}).Run(t.Context(), Service{Script: script}, "start")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("Run() error = %v, want timeout error", err)
	}
	if !strings.Contains(output, "starting") {
		t.Fatalf("Run() discarded output before timeout: %q", output)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Run() took %s while a child held the output pipe", elapsed)
	}
}

func TestScriptRunnerKeepsBackgroundProcessAfterSuccessfulAction(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SCRIPT_RUNNER_TEST_DIR", dir)
	script := filepath.Join(dir, "launch.sh")
	contents := `cd -- "$SCRIPT_RUNNER_TEST_DIR"
(
    for ((i=0; i<60; i++)); do
        if [[ -f release ]]; then touch survived; exit; fi
        sleep 0.05
    done
) &
echo started
`
	if err := os.WriteFile(script, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	output, err := (&ScriptRunner{Timeout: 5 * time.Second}).Run(t.Context(), Service{Script: script}, "start")
	if err != nil || !strings.Contains(output, "started") {
		t.Fatalf("Run() = %q, %v, want successful launch", output, err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Run() took %s while the background process held the output pipe", elapsed)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "survived")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background process did not survive the action")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLimitedBufferSupportsConcurrentWriters(t *testing.T) {
	buffer := &limitedBuffer{limit: 64 * 1024}
	var writers sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		writers.Add(1)
		go func(worker int) {
			defer writers.Done()
			for item := 0; item < 100; item++ {
				_, _ = buffer.Write([]byte("writer-output-line\n"))
			}
		}(worker)
	}
	writers.Wait()
	if got := strings.Count(buffer.String(), "writer-output-line"); got != 800 {
		t.Fatalf("captured lines = %d, want 800", got)
	}
}

func TestReadinessDescriptionOmitsCredentials(t *testing.T) {
	check := parseReadiness("http://user:secret@example.test:8080/health?token=secret\x008080\x00true\x00")
	if check.URL != "http://example.test:8080/health" || check.Port != "8080" || !check.PortEnabled {
		t.Fatalf("check = %#v", check)
	}
}

func TestScriptRunnerStreamsBeforeScriptExits(t *testing.T) {
	dir := t.TempDir()
	gate := filepath.Join(dir, "release")
	script := filepath.Join(dir, "app.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\necho starting\nwhile [ ! -f '"+gate+"' ]; do sleep 0.05; done\necho ready\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reported := make(chan string, 1)
	report := func(output string) {
		select {
		case reported <- output:
		default:
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, outputReporterKey{}, report)
	done := make(chan error, 1)
	runner := &ScriptRunner{}
	go func() { _, err := runner.Run(ctx, Service{Script: script}, "start"); done <- err }()
	select {
	case output := <-reported:
		if !strings.Contains(output, "starting") {
			t.Fatalf("output %q", output)
		}
	case <-ctx.Done():
		t.Fatal("no live output")
	}
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
