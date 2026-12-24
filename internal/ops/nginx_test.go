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

func TestNginxSitesAvailableAndInternalSymlink(t *testing.T) {
	manager, confDir, _ := newTestNginx(t)
	availableDir := filepath.Join(confDir, "sites-available")
	enabledDir := filepath.Join(confDir, "sites-enabled")
	for _, dir := range []string{availableDir, enabledDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	original := "server {\n    listen 80;\n    server_name example.com;\n}\n"
	if err := os.WriteFile(filepath.Join(availableDir, "default"), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(enabledDir, "default")
	if err := os.Symlink(filepath.Join("..", "sites-available", "default"), linkPath); err != nil {
		t.Fatal(err)
	}
	// 指向 confDir 外部的软链接仍然必须拒绝。
	outside := filepath.Join(t.TempDir(), "outside.conf")
	_ = os.WriteFile(outside, []byte("server {}\n"), 0o644)
	_ = os.Symlink(outside, filepath.Join(enabledDir, "outside.conf"))

	files, err := manager.Files()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	linkTargets := map[string]string{}
	for _, file := range files {
		seen[file.Path] = true
		linkTargets[file.Path] = file.LinkTo
	}
	if !seen["sites-available/default"] || !seen["sites-enabled/default"] || seen["sites-enabled/outside.conf"] {
		t.Fatalf("files = %v", seen)
	}
	if linkTargets["sites-enabled/default"] != "sites-available/default" || linkTargets["sites-available/default"] != "" {
		t.Fatalf("linkTo map = %v", linkTargets)
	}

	read, err := manager.ReadFile("sites-enabled/default")
	if err != nil || read.Content != original {
		t.Fatalf("read via symlink = %#v, err = %v", read, err)
	}
	updated := "server {\n    listen 8080;\n    server_name example.com;\n}\n"
	saved, err := manager.SaveFile("sites-enabled/default", updated, read.Version)
	if err != nil || saved.Content != updated {
		t.Fatalf("save via symlink: content=%q err=%v", saved.Content, err)
	}
	linkInfo, err := os.Lstat(linkPath)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink must be preserved, info = %v, err = %v", linkInfo, err)
	}
	targetBody, err := os.ReadFile(filepath.Join(availableDir, "default"))
	if err != nil || string(targetBody) != updated {
		t.Fatalf("target file content = %q, err = %v", targetBody, err)
	}
	// 通过 sites-available 查看历史应能看到刚才通过 sites-enabled 保存的版本（按真实目标共享历史）。
	backups, err := manager.History("sites-available/default")
	if err != nil || len(backups) != 1 {
		t.Fatalf("shared history = %#v, err = %v", backups, err)
	}
	if _, err := manager.ReadFile("sites-enabled/outside.conf"); !errors.Is(err, ErrNginxPath) {
		t.Fatalf("external symlink must still be rejected, err = %v", err)
	}

	errItems := parseNginxTestErrors("nginx: [emerg] invalid directive in "+linkPath+":2\n", manager.detectLocked())
	if len(errItems) != 1 || !errItems[0].Managed || errItems[0].Path != "sites-enabled/default" || errItems[0].Line != 2 {
		t.Fatalf("error jump item = %#v", errItems)
	}
}

func TestNginxUnreadyDetectionRetriesAndRefresh(t *testing.T) {
	root := t.TempDir()
	confDir := filepath.Join(root, "conf")
	_ = os.MkdirAll(confDir, 0o755)
	conf := filepath.Join(confDir, "nginx.conf")
	_ = os.WriteFile(conf, []byte("events {}\n"), 0o644)
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	bin := writeFakeNginx(t, root, conf, stateDir)
	missingBin := filepath.Join(root, "missing-nginx")
	manager := NewNginxManager(NginxConfig{Enabled: true, Bin: missingBin, Conf: conf}, filepath.Join(root, "backups"))
	manager.lookPath = func(string) (string, error) { return "", exec.ErrNotFound }

	if got := manager.Status(); got.Ready {
		t.Fatalf("expected unready before binary exists, got %#v", got)
	}
	// 在服务器上放置好二进制后，无需重启面板再次 Status 即可自动恢复。
	_ = os.Rename(bin, missingBin)
	manager.cfg.Bin = missingBin
	if got := manager.Status(); !got.Ready || got.Bin != missingBin {
		t.Fatalf("expected automatic recovery when unready, got %#v", got)
	}
	// 已就绪结果缓存后，显式 Refresh 应清除缓存重新探测新配置。
	otherConf := filepath.Join(confDir, "other.conf")
	_ = os.WriteFile(otherConf, []byte("events {}\n"), 0o644)
	manager.cfg.Conf = otherConf
	if got := manager.Status(); got.Conf == otherConf {
		t.Fatalf("expected cached conf before Refresh, got %#v", got)
	}
	if got := manager.Refresh(); got.Conf != otherConf || !got.Ready {
		t.Fatalf("expected refreshed conf after Refresh, got %#v", got)
	}
}

func TestNginxPendingApplyLoadedFilesAndSearch(t *testing.T) {
	manager, _, _ := newTestNginx(t)
	if status := manager.Status(); status.PendingApply != nil {
		t.Fatalf("expected unknown pendingApply before first reload, got %#v", status.PendingApply)
	}
	if _, err := manager.TestConfig(); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reload(); err != nil {
		t.Fatal(err)
	}
	if status := manager.Status(); status.PendingApply == nil || *status.PendingApply {
		t.Fatalf("expected pendingApply=false after reload, got %#v", status.PendingApply)
	}
	confDir := filepath.Dir(manager.Status().Conf)
	siteFile := filepath.Join(confDir, "conf.d", "site.conf")
	_ = os.WriteFile(siteFile, []byte("server {\n    listen 8088;\n}\n"), 0o640)
	if status := manager.Status(); status.PendingApply == nil || !*status.PendingApply {
		t.Fatalf("expected pendingApply=true after external edit, got %#v", status.PendingApply)
	}

	// LoadedFiles 基于 nginx -T 输出解析文件列表（先确保 detection 已缓存，再替换 run 桩）。
	_ = manager.Status()
	origRun := manager.run
	manager.run = func(ctx context.Context, name string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "-T" {
			return "# configuration file " + manager.Status().Conf + ":\nserver {}\n# configuration file " + siteFile + ":\n", nil
		}
		return origRun(ctx, name, args...)
	}
	loaded, err := manager.LoadedFiles()
	wantSite := filepath.ToSlash(siteFile)
	found := false
	for _, f := range loaded.Files {
		if f == wantSite {
			found = true
		}
	}
	if err != nil || !loaded.Available || !found {
		t.Fatalf("loaded files = %#v, err=%v", loaded, err)
	}
	manager.run = func(ctx context.Context, name string, args ...string) (string, error) {
		return "nginx: configuration file test failed", errors.New("exit status 1")
	}
	failedLoad, err := manager.LoadedFiles()
	if err != nil || failedLoad.Available {
		t.Fatalf("failed nginx -T must return available=false without error, got %#v err=%v", failedLoad, err)
	}

	// 内容搜索大小写不敏感，且只搜可管理配置文件（不搜 mime.types）。
	siteBody := "server {\n    proxy_set_header X-Custom-Token AbCdEf;\n}\n"
	_ = os.WriteFile(siteFile, []byte(siteBody), 0o640)
	search, err := manager.SearchContent("x-custom-token abcdef", 50)
	if err != nil || len(search.Matches) != 1 || search.Matches[0].Path != "conf.d/site.conf" || search.Matches[0].Line != 2 {
		t.Fatalf("search result = %#v, err=%v", search, err)
	}
	mimeSearch, err := manager.SearchContent("types", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mimeSearch.Matches {
		if m.Path == "mime.types" {
			t.Fatalf("mime.types should not be searched: %#v", m)
		}
	}
}
