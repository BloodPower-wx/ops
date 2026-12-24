package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func resolvedDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func writeFakeNginx(t *testing.T, dir, confPath, stateDir string) string {
	t.Helper()
	script := filepath.Join(dir, "nginx")
	body := fmt.Sprintf(`#!/usr/bin/env bash
CONF=%q
STATE=%q
printf '%%s\n' "$*" >> "$STATE/calls.log"
case "$1" in
  -V)
    printf 'nginx version: nginx/1.25.3\n' >&2
    printf 'configure arguments: --prefix=%%s --conf-path=%%s\n' %q "$CONF" >&2
    ;;
  -t)
    if grep -rq 'broken_directive' "$(dirname "$CONF")" 2>/dev/null; then
      badfile=$(grep -rl 'broken_directive' "$(dirname "$CONF")" 2>/dev/null | head -n 1)
      printf 'nginx: [emerg] unknown directive "broken_directive" in %%s:3\n' "$badfile" >&2
      printf 'nginx: configuration file %%s test failed\n' "$CONF" >&2
      exit 1
    fi
    printf 'nginx: the configuration file %%s syntax is ok\n' "$CONF" >&2
    printf 'nginx: configuration file %%s test is successful\n' "$CONF" >&2
    ;;
  -s)
    if [[ "$2" == "reload" && -f "$STATE/fail_reload" ]]; then
      printf 'nginx: [error] open() "/run/nginx.pid" failed\n' >&2
      exit 1
    fi
    ;;
esac
exit 0
`, confPath, stateDir, filepath.Join(dir, "prefix"))
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func newTestNginx(t *testing.T) (*NginxManager, string, string) {
	t.Helper()
	root := t.TempDir()
	confDir := filepath.Join(root, "nginx")
	if err := os.MkdirAll(filepath.Join(confDir, "conf.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(confDir, "nginx.conf")
	if err := os.WriteFile(conf, []byte("events {}\nhttp {\n    include conf.d/*.conf;\n}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "conf.d", "site.conf"), []byte("server {\n    listen 80;\n}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "mime.types"), []byte("types {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, ".hidden.conf"), []byte("# hidden\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := writeFakeNginx(t, binDir, conf, stateDir)
	manager := NewNginxManager(NginxConfig{Enabled: true, Bin: bin, Conf: conf}, filepath.Join(root, "backups"))
	manager.lookPath = func(name string) (string, error) {
		if name == "systemctl" {
			return "", exec.ErrNotFound
		}
		return exec.LookPath(name)
	}
	return manager, confDir, stateDir
}

func TestNginxDetectionListsManagedFiles(t *testing.T) {
	manager, confDir, _ := newTestNginx(t)
	status := manager.Status()
	if !status.Enabled || !status.Ready || status.Problem != "" {
		t.Fatalf("status = %#v", status)
	}
	if status.Version != "1.25.3" || status.Conf != filepath.Join(resolvedDir(t, confDir), "nginx.conf") || status.ConfSource != "config" {
		t.Fatalf("detected = %#v", status)
	}
	if !status.Writable || status.RestartMode != "signal" {
		t.Fatalf("writable/restart = %#v", status)
	}
	files, err := manager.Files()
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}
	joined := strings.Join(paths, ",")
	if joined != "conf.d/site.conf,nginx.conf" {
		t.Fatalf("files = %s", joined)
	}
	if files[1].Main != true || files[0].Main != false {
		t.Fatalf("main flags = %#v", files)
	}

	// 未配置 conf 时从 nginx -V 的 --conf-path 自动识别。
	auto := NewNginxManager(NginxConfig{Enabled: true, Bin: filepath.Join(filepath.Dir(confDir), "bin", "nginx")}, filepath.Join(t.TempDir(), "backups"))
	auto.lookPath = manager.lookPath
	autoStatus := auto.Status()
	if !autoStatus.Ready || autoStatus.Conf != status.Conf || autoStatus.ConfSource != "auto" {
		t.Fatalf("auto status = %#v", autoStatus)
	}
}

func TestNginxSaveBackupAndRestore(t *testing.T) {
	manager, confDir, _ := newTestNginx(t)
	target := filepath.Join(confDir, "conf.d", "site.conf")
	original := "server {\n    listen 80;\n}\n"
	read, err := manager.ReadFile("conf.d/site.conf")
	if err != nil || !read.Preview || read.Content != original {
		t.Fatalf("read = %#v, err = %v", read, err)
	}
	if _, err := manager.SaveFile("conf.d/site.conf", "server { listen 8080; }\n", strings.Repeat("0", 64)); !errors.Is(err, ErrNginxChanged) {
		t.Fatalf("stale version error = %v", err)
	}
	updated := "server {\n    listen 8080;\n}\n"
	saved, err := manager.SaveFile("conf.d/site.conf", updated, read.Version)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Content != updated || saved.Version == read.Version {
		t.Fatalf("saved = %#v", saved)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, err = %v", info.Mode(), err)
	}
	backups, err := manager.History("conf.d/site.conf")
	if err != nil || len(backups) != 1 {
		t.Fatalf("history = %#v, err = %v", backups, err)
	}
	previous, err := manager.BackupContent("conf.d/site.conf", backups[0].ID)
	if err != nil || previous != original {
		t.Fatalf("backup content = %q, err = %v", previous, err)
	}
	restored, err := manager.RestoreBackup("conf.d/site.conf", backups[0].ID, saved.Version)
	if err != nil || restored.Content != original {
		t.Fatalf("restored = %#v, err = %v", restored, err)
	}
	backups, err = manager.History("conf.d/site.conf")
	if err != nil || len(backups) != 2 {
		t.Fatalf("history after restore = %#v, err = %v", backups, err)
	}
	if _, err := manager.SaveFile("conf.d/site.conf", "x", ""); !errors.Is(err, ErrNginxChanged) {
		t.Fatalf("empty version error = %v", err)
	}
}

func TestNginxRejectsPathEscapeAndSymlink(t *testing.T) {
	manager, confDir, _ := newTestNginx(t)
	outside := filepath.Join(t.TempDir(), "outside.conf")
	if err := os.WriteFile(outside, []byte("server {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(confDir, "link.conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(confDir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../outside.conf", "conf.d/../../outside.conf", "/etc/nginx/nginx.conf", ".hidden.conf", "link.conf", "linkdir/x.conf", "mime.types", "", "conf.d/"} {
		if _, err := manager.ReadFile(rel); !errors.Is(err, ErrNginxPath) {
			t.Fatalf("ReadFile(%q) error = %v", rel, err)
		}
	}
	files, err := manager.Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.Contains(file.Path, "link") || strings.HasPrefix(file.Path, ".") {
			t.Fatalf("unsafe file listed: %#v", file)
		}
	}
	if _, err := manager.SaveFile("nginx.conf", string(make([]byte, maxNginxFileBytes+1)), "x"); !errors.Is(err, ErrNginxContent) {
		t.Fatalf("oversize error = %v", err)
	}
}

func TestNginxReloadRequiresPassingTestAndFreshFingerprint(t *testing.T) {
	manager, confDir, stateDir := newTestNginx(t)
	if _, err := manager.Reload(); !errors.Is(err, ErrNginxNotTested) {
		t.Fatalf("reload before test error = %v", err)
	}
	read, err := manager.ReadFile("conf.d/site.conf")
	if err != nil {
		t.Fatal(err)
	}
	broken := "server {\n    broken_directive on;\n}\n"
	if _, err := manager.SaveFile("conf.d/site.conf", broken, read.Version); err != nil {
		t.Fatal(err)
	}
	failed, err := manager.TestConfig()
	if err != nil {
		t.Fatal(err)
	}
	if failed.Passed || len(failed.Errors) != 1 {
		t.Fatalf("failed test = %#v", failed)
	}
	item := failed.Errors[0]
	if item.Path != "conf.d/site.conf" || item.Line != 3 || !item.Managed || item.Level != "emerg" {
		t.Fatalf("parsed error = %#v", item)
	}
	if _, err := manager.Reload(); !errors.Is(err, ErrNginxNotTested) {
		t.Fatalf("reload after failed test error = %v", err)
	}
	if _, err := manager.Restart(); !errors.Is(err, ErrNginxNotTested) {
		t.Fatalf("restart after failed test error = %v", err)
	}

	// 修正配置并通过测试后允许重载。
	current, err := manager.ReadFile("conf.d/site.conf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SaveFile("conf.d/site.conf", "server {\n    listen 81;\n}\n", current.Version); err != nil {
		t.Fatal(err)
	}
	passed, err := manager.TestConfig()
	if err != nil || !passed.Passed || len(passed.Errors) != 0 {
		t.Fatalf("passed test = %#v, err = %v", passed, err)
	}
	if status := manager.Status(); !status.Reloadable || status.LastTest == nil || status.LastTest.Stale {
		t.Fatalf("status after pass = %#v", status)
	}
	if _, err := manager.Reload(); err != nil {
		t.Fatalf("reload after pass error = %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	if !strings.Contains(string(calls), "-s reload -c "+filepath.Join(confDir, "nginx.conf")) {
		t.Fatalf("reload not invoked: %s", calls)
	}

	// 测试通过后文件被外部修改，必须重新测试。
	if err := os.WriteFile(filepath.Join(confDir, "conf.d", "site.conf"), []byte("server {\n    listen 82;\n}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if status := manager.Status(); status.Reloadable || status.LastTest == nil || !status.LastTest.Stale {
		t.Fatalf("status after external change = %#v", status)
	}
	if _, err := manager.Reload(); !errors.Is(err, ErrNginxStale) {
		t.Fatalf("reload after external change error = %v", err)
	}

	// 重载命令失败时返回 nginx 的输出。
	if err := os.WriteFile(filepath.Join(stateDir, "fail_reload"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.TestConfig(); err != nil {
		t.Fatal(err)
	}
	result, err := manager.Reload()
	if err == nil || !strings.Contains(err.Error(), "重载失败") || !strings.Contains(result.Output, "nginx.pid") {
		t.Fatalf("failed reload = %#v, err = %v", result, err)
	}
}

func TestNginxRestartUsesSystemdWhenUnitExists(t *testing.T) {
	root := t.TempDir()
	confDir := filepath.Join(root, "nginx")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(confDir, "nginx.conf")
	if err := os.WriteFile(conf, []byte("events {}\nhttp {}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := writeFakeNginx(t, binDir, conf, stateDir)
	systemctl := filepath.Join(root, "systemctl")
	systemctlBody := fmt.Sprintf(`#!/usr/bin/env bash
STATE=%q
printf 'systemctl %%s\n' "$*" >> "$STATE/calls.log"
case "$1" in
  cat) exit 0 ;;
  is-active) echo active; exit 0 ;;
  restart) exit 0 ;;
esac
exit 0
`, stateDir)
	if err := os.WriteFile(systemctl, []byte(systemctlBody), 0o755); err != nil {
		t.Fatal(err)
	}
	manager := NewNginxManager(NginxConfig{Enabled: true, Bin: bin, Conf: conf, Service: "nginx"}, filepath.Join(root, "backups"))
	manager.systemdDir = t.TempDir() // 模拟 systemd 正作为 init 运行
	manager.lookPath = func(name string) (string, error) {
		if name == "systemctl" {
			return systemctl, nil
		}
		return exec.LookPath(name)
	}
	status := manager.Status()
	if status.RestartMode != "systemd" || status.Service != "nginx" || status.Running == nil || !*status.Running {
		t.Fatalf("status = %#v", status)
	}
	if _, err := manager.Restart(); !errors.Is(err, ErrNginxNotTested) {
		t.Fatalf("restart before test error = %v", err)
	}
	if result, err := manager.TestConfig(); err != nil || !result.Passed {
		t.Fatalf("test = %#v, err = %v", result, err)
	}
	if _, err := manager.Restart(); err != nil {
		t.Fatalf("restart error = %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	if !strings.Contains(string(calls), "systemctl restart nginx") {
		t.Fatalf("systemctl restart not invoked: %s", calls)
	}
}

func TestNginxSignalRestartStartsAfterQuit(t *testing.T) {
	manager, confDir, stateDir := newTestNginx(t)
	pidFile := filepath.Join(confDir, "nginx.pid")
	confPath := filepath.Join(confDir, "nginx.conf")
	if err := os.WriteFile(confPath, []byte("pid "+pidFile+";\nevents {}\nhttp {}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, []byte("43210\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	masterAlive := true
	manager.pidAlive = func(pid int) bool { return masterAlive }
	origRun := manager.run
	manager.run = func(ctx context.Context, name string, args ...string) (string, error) {
		out, err := origRun(ctx, name, args...)
		if len(args) >= 2 && args[0] == "-s" && args[1] == "quit" {
			masterAlive = false // 模拟优雅退出完成后进程消失
			_ = os.Remove(pidFile)
		}
		return out, err
	}
	if _, err := manager.TestConfig(); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Restart(); err != nil {
		t.Fatalf("restart error = %v", err)
	}
	calls, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	text := string(calls)
	quitAt := strings.Index(text, "-s quit -c "+confPath)
	startAt := strings.LastIndex(text, "-c "+confPath+"\n")
	if quitAt < 0 || startAt < 0 || startAt <= quitAt {
		t.Fatalf("signal restart calls = %s", text)
	}
}

func TestNginxSignalRestartDoesNotStartBeforeOldProcessExits(t *testing.T) {
	manager, confDir, stateDir := newTestNginx(t)
	pidFile := filepath.Join(confDir, "nginx.pid")
	if err := os.WriteFile(filepath.Join(confDir, "nginx.conf"), []byte("pid "+pidFile+";\nevents {}\nhttp {}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, []byte("43211\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manager.pidAlive = func(pid int) bool { return true } // 长连接导致旧进程一直不退
	manager.quitLimit = 250 * time.Millisecond
	if _, err := manager.TestConfig(); err != nil {
		t.Fatal(err)
	}
	callsBefore, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	if _, err := manager.Restart(); err == nil || !strings.Contains(err.Error(), "未退出") {
		t.Fatalf("expected graceful-quit timeout error, got %v", err)
	}
	callsAfter, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	added := string(callsAfter[len(callsBefore):])
	if strings.Contains(added, "\n-c ") || strings.HasPrefix(strings.TrimSpace(added), "-c ") {
		t.Fatalf("must not start new nginx before old process exits, calls: %s", added)
	}
}

func TestNginxStatusRefreshesRunningAndFingerprintTracksIncludedFiles(t *testing.T) {
	manager, confDir, _ := newTestNginx(t)
	pidFile := filepath.Join(confDir, "nginx.pid")
	if err := os.WriteFile(filepath.Join(confDir, "nginx.conf"), []byte("pid "+pidFile+";\nevents {}\nhttp {}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, []byte("43212\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	alive := false
	manager.pidAlive = func(pid int) bool { return alive }
	if got := manager.Status().Running; got == nil || *got {
		t.Fatalf("initial running = %v", got)
	}
	alive = true
	if got := manager.Status().Running; got == nil || !*got {
		t.Fatalf("running after external start must be refreshed, got %v", got)
	}

	// 非 .conf 文件与符号链接目标（如 sites-enabled/default）变化也要让测试失效。
	incFile := filepath.Join(confDir, "inc-snippet")
	if err := os.WriteFile(incFile, []byte("# one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	externalTarget := filepath.Join(t.TempDir(), "site-target")
	if err := os.WriteFile(externalTarget, []byte("server { listen 80; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(externalTarget, filepath.Join(confDir, "site-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.TestConfig(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incFile, []byte("# two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reload(); !errors.Is(err, ErrNginxStale) {
		t.Fatalf("non-conf include change should stale test, got %v", err)
	}
	if _, err := manager.TestConfig(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(externalTarget, []byte("server { listen 81; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reload(); !errors.Is(err, ErrNginxStale) {
		t.Fatalf("symlink target change should stale test, got %v", err)
	}
}

func TestValidateNginxServiceNameAndHiddenErrorJump(t *testing.T) {
	for _, bad := range []string{"--force", "nginx -h", "bad;name", "a\nb"} {
		if err := validateNginxConfig(NginxConfig{Service: bad}); err == nil {
			t.Fatalf("accepted unsafe nginx.service %q", bad)
		}
	}
	for _, ok := range []string{"", "nginx", "openresty@main", "nginx.service"} {
		if err := validateNginxConfig(NginxConfig{Service: ok}); err != nil {
			t.Fatalf("rejected valid nginx.service %q: %v", ok, err)
		}
	}
	det := &nginxDetection{confDir: "/etc/nginx", conf: "/etc/nginx/nginx.conf"}
	items := parseNginxTestErrors(`nginx: [emerg] bad in /etc/nginx/.private/x.conf:2`, det)
	if len(items) != 1 || items[0].Managed || items[0].Path != "" {
		t.Fatalf("hidden file must not be marked managed: %#v", items)
	}
}

func TestParseNginxTestErrors(t *testing.T) {
	det := &nginxDetection{confDir: "/etc/nginx", conf: "/etc/nginx/nginx.conf"}
	output := strings.Join([]string{
		`nginx: [emerg] unknown directive "proxy_pas" in /etc/nginx/conf.d/site.conf:12`,
		`nginx: [emerg] invalid parameter "in /x" in /etc/nginx/nginx.conf:4`,
		`nginx: [emerg] open() "/etc/nginx/conf.d/missing.conf" failed (2: No such file or directory) in /etc/nginx/nginx.conf:7`,
		`nginx: [emerg] unknown directive "x" in /other/nginx.conf:1`,
		`nginx: configuration file /etc/nginx/nginx.conf test failed`,
	}, "\n")
	items := parseNginxTestErrors(output, det)
	if len(items) != 4 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].Path != "conf.d/site.conf" || items[0].Line != 12 || !items[0].Managed {
		t.Fatalf("first = %#v", items[0])
	}
	if items[1].Path != "nginx.conf" || items[1].Line != 4 || items[1].Message != `invalid parameter "in /x"` {
		t.Fatalf("second = %#v", items[1])
	}
	if items[2].Line != 7 || items[2].Path != "nginx.conf" {
		t.Fatalf("third = %#v", items[2])
	}
	if items[3].Managed || items[3].Path != "" || items[3].File != "/other/nginx.conf" {
		t.Fatalf("fourth = %#v", items[3])
	}
}

func TestLoadConfigParsesNginxSection(t *testing.T) {
	cfg, err := LoadConfig(strings.NewReader(validConfigYAML + `
nginx:
  enabled: true
  bin: /usr/local/nginx/sbin/nginx
  conf: /usr/local/nginx/conf/nginx.conf
  service: nginx
`))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if !cfg.Nginx.Enabled || cfg.Nginx.Bin != "/usr/local/nginx/sbin/nginx" || cfg.Nginx.Conf != "/usr/local/nginx/conf/nginx.conf" || cfg.Nginx.Service != "nginx" {
		t.Fatalf("nginx config = %#v", cfg.Nginx)
	}
	if _, err := LoadConfig(strings.NewReader(validConfigYAML + "\nnginx:\n  enabled: true\n  conf: relative/nginx.conf\n")); err == nil {
		t.Fatal("LoadConfig() accepted relative nginx.conf")
	}
	if _, err := LoadConfig(strings.NewReader(validConfigYAML + "\nnginx:\n  enabled: true\n  unknown: 1\n")); err == nil {
		t.Fatal("LoadConfig() accepted unknown nginx field")
	}
}
