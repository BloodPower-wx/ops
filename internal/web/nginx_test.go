package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jarops/internal/ops"
)

func writeFakeNginxWeb(t *testing.T, dir, confPath, stateDir string) string {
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
    printf 'nginx: configuration file %%s test is successful\n' "$CONF" >&2
    ;;
esac
exit 0
`, confPath, stateDir, filepath.Join(dir, "prefix"))
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func testNginxWebHandler(t *testing.T, nginxCfg ops.NginxConfig) (http.Handler, string, string) {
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
	if err := os.WriteFile(filepath.Join(confDir, "conf.d", "app.conf"), []byte("server {\n    listen 80;\n}\n"), 0o640); err != nil {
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
	bin := writeFakeNginxWeb(t, binDir, conf, stateDir)
	if nginxCfg.Bin == "" {
		nginxCfg.Bin = bin
	}
	if nginxCfg.Conf == "" {
		nginxCfg.Conf = conf
	}
	if nginxCfg.Service == "" {
		nginxCfg.Service = "jarops-test-missing-unit"
	}
	nginxCfg.Enabled = true

	repository, err := ops.OpenRepository(filepath.Join(t.TempDir(), "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repository.Close() })
	if err := repository.CreateGroup(ops.GroupInput{ID: "g", Name: "Group"}); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "app.sh")
	writeStatusScript(t, script, "stopped")
	if err := repository.CreateService(ops.ServiceInput{ID: "svc", GroupID: "g", Name: "Service", Script: script}); err != nil {
		t.Fatal(err)
	}
	inventory, err := repository.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	config := ops.Config{
		Server: ops.ServerConfig{DBPath: filepath.Join(t.TempDir(), "inventory.db"), Listen: "127.0.0.1:8080", PasswordHash: "pbkdf2-sha256$100000$00112233445566778899aabbccddeeff$349385d8369097aac69c91b9cf79c08cc236bd0eea62faca19643b117ca1f56e"},
		Nginx:  nginxCfg,
	}
	return NewHandler(config, ops.NewManager(inventory, &ops.ScriptRunner{}), repository), confDir, stateDir
}

func TestNginxAPIStatusFilesAndGuards(t *testing.T) {
	handler, confDir, _ := testNginxWebHandler(t, ops.NginxConfig{})
	// 未登录一律 401。
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/nginx/status", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d", unauthorized.Code)
	}
	cookie := loginForStream(t, handler)
	resolvedConfDir, err := filepath.EvalSymlinks(confDir)
	if err != nil {
		t.Fatal(err)
	}

	status := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/status")
	if status.Code != http.StatusOK {
		t.Fatalf("status = %d %s", status.Code, status.Body.String())
	}
	var statusBody struct {
		Enabled  bool   `json:"enabled"`
		Ready    bool   `json:"ready"`
		Writable bool   `json:"writable"`
		Version  string `json:"version"`
		ConfDir  string `json:"confDir"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &statusBody); err != nil {
		t.Fatal(err)
	}
	if !statusBody.Enabled || !statusBody.Ready || !statusBody.Writable || statusBody.Version != "1.25.3" || statusBody.ConfDir != resolvedConfDir {
		t.Fatalf("status body = %#v", statusBody)
	}

	files := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/files")
	if files.Code != http.StatusOK || !strings.Contains(files.Body.String(), `"path":"conf.d/app.conf"`) || !strings.Contains(files.Body.String(), `"main":true`) {
		t.Fatalf("files = %d %s", files.Code, files.Body.String())
	}
	read := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/file?path=conf.d/app.conf")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "listen 80") {
		t.Fatalf("read = %d %s", read.Code, read.Body.String())
	}
	for _, path := range []string{"../nginx.conf", "conf.d/../../x.conf", "link.conf", "missing.conf"} {
		res := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/file?path="+path)
		if res.Code == http.StatusOK {
			t.Fatalf("unsafe path %s returned %s", path, res.Body.String())
		}
	}
	noVersion := authenticatedJSONRequest(t, handler, cookie, http.MethodPut, "/api/nginx/file?path=conf.d/app.conf", `{"content":"server {}\n"}`)
	if noVersion.Code != http.StatusPreconditionRequired {
		t.Fatalf("save without If-Match = %d", noVersion.Code)
	}
}

func TestNginxAPISaveTestReloadHistoryFlow(t *testing.T) {
	handler, _, _ := testNginxWebHandler(t, ops.NginxConfig{})
	cookie := loginForStream(t, handler)
	read := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/file?path=conf.d/app.conf")
	var current struct {
		Content string `json:"content"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if current.Version == "" {
		t.Fatal("read returned no version")
	}

	put := func(content, version string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/api/nginx/file?path=conf.d/app.conf", strings.NewReader(fmt.Sprintf(`{"content":%q}`, content)))
		request.AddCookie(cookie)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("If-Match", version)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if res := put("server {}\n", strings.Repeat("a", 64)); res.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale save = %d %s", res.Code, res.Body.String())
	}
	broken := "server {\n    broken_directive on;\n}\n"
	res := put(broken, current.Version)
	if res.Code != http.StatusOK {
		t.Fatalf("save = %d %s", res.Code, res.Body.String())
	}
	var saved struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &saved); err != nil || saved.Version == "" || saved.Version == current.Version {
		t.Fatalf("saved version = %#v, err = %v", saved, err)
	}

	if res := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/reload"); res.Code != http.StatusConflict {
		t.Fatalf("reload before test = %d %s", res.Code, res.Body.String())
	}
	testRes := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/test")
	if testRes.Code != http.StatusOK {
		t.Fatalf("test = %d %s", testRes.Code, testRes.Body.String())
	}
	var testBody struct {
		Passed bool `json:"passed"`
		Errors []struct {
			Path    string `json:"path"`
			Line    int    `json:"line"`
			Managed bool   `json:"managed"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(testRes.Body.Bytes(), &testBody); err != nil {
		t.Fatal(err)
	}
	if testBody.Passed || len(testBody.Errors) != 1 || testBody.Errors[0].Path != "conf.d/app.conf" || testBody.Errors[0].Line != 3 || !testBody.Errors[0].Managed {
		t.Fatalf("test body = %#v", testBody)
	}
	if res := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/reload"); res.Code != http.StatusConflict {
		t.Fatalf("reload after failed test = %d %s", res.Code, res.Body.String())
	}

	fixed := "server {\n    listen 8080;\n}\n"
	res = put(fixed, saved.Version)
	if res.Code != http.StatusOK {
		t.Fatalf("fix save = %d %s", res.Code, res.Body.String())
	}
	var fixedSaved struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &fixedSaved); err != nil || fixedSaved.Version == "" {
		t.Fatalf("fixed version = %#v, err = %v", fixedSaved, err)
	}
	if res := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/reload"); res.Code != http.StatusConflict {
		t.Fatalf("reload with stale test = %d %s", res.Code, res.Body.String())
	}
	testRes = authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/test")
	if err := json.Unmarshal(testRes.Body.Bytes(), &testBody); err != nil {
		t.Fatal(err)
	}
	if !testBody.Passed {
		t.Fatalf("expected passing test: %s", testRes.Body.String())
	}
	reload := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/reload")
	if reload.Code != http.StatusOK || !strings.Contains(reload.Body.String(), "已重载") {
		t.Fatalf("reload = %d %s", reload.Code, reload.Body.String())
	}

	// 历史版本：保存了两次，应有两条备份；恢复最早一版。
	history := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/file/history?path=conf.d/app.conf")
	var historyBody struct {
		Backups []struct {
			ID string `json:"id"`
		} `json:"backups"`
	}
	if err := json.Unmarshal(history.Body.Bytes(), &historyBody); err != nil {
		t.Fatal(err)
	}
	if len(historyBody.Backups) != 2 {
		t.Fatalf("history = %s", history.Body.String())
	}
	oldest := historyBody.Backups[1].ID
	contentRes := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/file/history/content?path=conf.d/app.conf&id="+oldest)
	if contentRes.Code != http.StatusOK || !strings.Contains(contentRes.Body.String(), "listen 80") {
		t.Fatalf("history content = %d %s", contentRes.Code, contentRes.Body.String())
	}
	restoreReq := httptest.NewRequest(http.MethodPost, "/api/nginx/file/restore?path=conf.d/app.conf", strings.NewReader(fmt.Sprintf(`{"id":%q}`, oldest)))
	restoreReq.AddCookie(cookie)
	restoreReq.Header.Set("Content-Type", "application/json")
	restoreReq.Header.Set("If-Match", fixedSaved.Version)
	restoreRes := httptest.NewRecorder()
	handler.ServeHTTP(restoreRes, restoreReq)
	if restoreRes.Code != http.StatusOK || !strings.Contains(restoreRes.Body.String(), "listen 80") {
		t.Fatalf("restore = %d %s", restoreRes.Code, restoreRes.Body.String())
	}
	// 恢复后配置又变了，重载需要重新测试。
	if res := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/nginx/reload"); res.Code != http.StatusConflict {
		t.Fatalf("reload after restore = %d %s", res.Code, res.Body.String())
	}
	status := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/status")
	if !strings.Contains(status.Body.String(), `"reloadable":false`) {
		t.Fatalf("status after restore = %s", status.Body.String())
	}
}

func TestNginxAPIDisabledReturnsNotFound(t *testing.T) {
	handler := testHandlerWithPaths(t, filepath.Join(t.TempDir(), "app.sh"), "", "")
	cookie := loginForStream(t, handler)
	status := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/status")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"enabled":false`) {
		t.Fatalf("disabled status = %d %s", status.Code, status.Body.String())
	}
	files := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/nginx/files")
	if files.Code != http.StatusNotFound {
		t.Fatalf("disabled files = %d %s", files.Code, files.Body.String())
	}
}
