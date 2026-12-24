package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jarops/internal/ops"
)

func frontendTestHandler(t *testing.T) (http.Handler, *ops.Manager, *http.Cookie, string, string) {
	t.Helper()
	root := t.TempDir()
	appDir := filepath.Join(root, "app")
	frontDir := filepath.Join(appDir, "front")
	if err := os.MkdirAll(filepath.Join(frontDir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontDir, "dist", "index.html"), []byte("old index"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := ops.LoadConfig(strings.NewReader("server:\n  password: correct horse\n  db_path: " + filepath.Join(root, "inventory.db") + "\n  max_upload_bytes: 4194304\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Groups = []ops.Group{{ID: "g", Name: "Group", StartMode: ops.StartSequential, Services: []string{"app"}}}
	cfg.Services = []ops.Service{{ID: "app", GroupID: "g", Name: "App", AppDir: appDir}}
	repository, err := ops.OpenRepository(filepath.Join(root, "inventory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repository.Close() })
	manager := ops.NewManager(cfg, nil)
	handler := NewHandler(cfg, manager, repository)
	return handler, manager, loginForStream(t, handler), appDir, frontDir
}

func frontendZipFixture(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	for name, content := range files {
		part, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func frontendUploadRequest(t *testing.T, cookie *http.Cookie, filename string, data []byte) *http.Request {
	t.Helper()
	return frontendUploadRequestTo(t, cookie, "/api/services/app/frontend", filename, data)
}

func frontendUploadRequestTo(t *testing.T, cookie *http.Cookie, endpoint, filename string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, endpoint, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func frontendJSONRequest(t *testing.T, cookie *http.Cookie, method, endpoint string, body any) *http.Request {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, endpoint, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func decodeFrontendResult(t *testing.T, res *httptest.ResponseRecorder) frontendDeployResult {
	t.Helper()
	var result frontendDeployResult
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v, body=%s", err, res.Body.String())
	}
	return result
}

func TestFrontendDeployReplacesDistAndKeepsBackup(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)

	first := frontendZipFixture(t, map[string]string{
		"index.html":    "new index",
		"assets/app.js": "console.log('v1')",
	})
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendUploadRequest(t, cookie, "dist.zip", first))
	if res.Code != http.StatusOK {
		t.Fatalf("deploy status = %d: %s", res.Code, res.Body.String())
	}
	result := decodeFrontendResult(t, res)
	if result.Path != "front/dist" || result.Files != 2 || result.Backup == "" || !isFrontendBackupName("dist", result.Backup) {
		t.Fatalf("unexpected result: %#v", result)
	}
	if data, err := os.ReadFile(filepath.Join(frontDir, "dist", "index.html")); err != nil || string(data) != "new index" {
		t.Fatalf("dist/index.html = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(frontDir, "dist", "assets", "app.js")); err != nil || string(data) != "console.log('v1')" {
		t.Fatalf("dist/assets/app.js = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(frontDir, result.Backup, "index.html")); err != nil || string(data) != "old index" {
		t.Fatalf("backup index.html = %q, %v", data, err)
	}

	// 第二次上传：zip 外层带 dist/ 目录，应自动剥离该层并保留两个历史版本。
	second := frontendZipFixture(t, map[string]string{
		"dist/index.html":    "v2 index",
		"dist/assets/app.js": "console.log('v2')",
	})
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, frontendUploadRequest(t, cookie, "dist2.zip", second))
	if res.Code != http.StatusOK {
		t.Fatalf("second deploy status = %d: %s", res.Code, res.Body.String())
	}
	secondResult := decodeFrontendResult(t, res)
	if secondResult.Backup == "" || secondResult.Backup == result.Backup {
		t.Fatalf("second backup name = %q, first = %q", secondResult.Backup, result.Backup)
	}
	if data, err := os.ReadFile(filepath.Join(frontDir, "dist", "index.html")); err != nil || string(data) != "v2 index" {
		t.Fatalf("second dist/index.html = %q, %v", data, err)
	}
	infoReq := httptest.NewRequest(http.MethodGet, "/api/services/app/frontend", nil)
	infoReq.AddCookie(cookie)
	infoRes := httptest.NewRecorder()
	handler.ServeHTTP(infoRes, infoReq)
	if infoRes.Code != http.StatusOK {
		t.Fatalf("info status = %d: %s", infoRes.Code, infoRes.Body.String())
	}
	var info frontendTargetInfo
	if err := json.Unmarshal(infoRes.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.DistExists || info.FileCount != 2 || info.Size == 0 || len(info.Backups) != 2 {
		t.Fatalf("unexpected info: %#v", info)
	}
}

func TestFrontendDeployRejectsUnsafeOrInvalidZip(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)

	cases := []struct {
		name     string
		filename string
		build    func() []byte
	}{
		{name: "missing index", filename: "dist.zip", build: func() []byte {
			return frontendZipFixture(t, map[string]string{"assets/app.js": "x"})
		}},
		{name: "path traversal", filename: "dist.zip", build: func() []byte {
			return frontendZipFixture(t, map[string]string{"index.html": "x", "../evil.txt": "x"})
		}},
		{name: "absolute path", filename: "dist.zip", build: func() []byte {
			return frontendZipFixture(t, map[string]string{"/index.html": "x"})
		}},
		{name: "non zip extension", filename: "dist.tar", build: func() []byte {
			return frontendZipFixture(t, map[string]string{"index.html": "x"})
		}},
		{name: "symlink", filename: "dist.zip", build: func() []byte {
			var data bytes.Buffer
			archive := zip.NewWriter(&data)
			part, _ := archive.Create("index.html")
			_, _ = io.WriteString(part, "x")
			header := &zip.FileHeader{Name: "link", Method: zip.Store}
			header.SetMode(os.ModeSymlink | 0o777)
			link, _ := archive.CreateHeader(header)
			_, _ = io.WriteString(link, "/etc/passwd")
			_ = archive.Close()
			return data.Bytes()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, frontendUploadRequest(t, cookie, tc.filename, tc.build()))
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.Code, res.Body.String())
			}
		})
	}
	if data, err := os.ReadFile(filepath.Join(frontDir, "dist", "index.html")); err != nil || string(data) != "old index" {
		t.Fatalf("dist changed after rejected uploads: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(frontDir), "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("path traversal wrote outside front dir: %v", err)
	}
	entries, err := os.ReadDir(frontDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".jarops-frontend") {
			t.Fatalf("temporary entry left behind: %s", entry.Name())
		}
	}
}

func TestFrontendDeployPrunesBackupsBeyondLimit(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)
	for i := 1; i <= 25; i++ {
		name := fmt.Sprintf("dist20260101%06d", i)
		if err := os.MkdirAll(filepath.Join(frontDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	zipData := frontendZipFixture(t, map[string]string{"index.html": "new"})
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendUploadRequest(t, cookie, "dist.zip", zipData))
	if res.Code != http.StatusOK {
		t.Fatalf("deploy status = %d: %s", res.Code, res.Body.String())
	}
	result := decodeFrontendResult(t, res)
	if result.Pruned != 6 {
		t.Fatalf("pruned = %d, want 6", result.Pruned)
	}
	backups := listFrontendBackups(frontDir, "dist")
	if len(backups) != maxFrontendBackups {
		t.Fatalf("backup count = %d, want %d", len(backups), maxFrontendBackups)
	}
	if _, err := os.Stat(filepath.Join(frontDir, "dist20260101000001")); !os.IsNotExist(err) {
		t.Fatalf("oldest backup was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(frontDir, "dist20260101000006")); !os.IsNotExist(err) {
		t.Fatalf("sixth oldest backup was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(frontDir, "dist20260101000007")); err != nil {
		t.Fatalf("kept backup missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(frontDir, result.Backup)); err != nil {
		t.Fatalf("new backup missing: %v", err)
	}
}

func TestFrontendTargetsAndInfoListBuiltinServices(t *testing.T) {
	handler, _, cookie, appDir, _ := frontendTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/frontend/targets", nil)
	req.AddCookie(cookie)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("targets status = %d: %s", res.Code, res.Body.String())
	}
	var payload struct {
		Targets        []frontendTargetSummary `json:"targets"`
		MaxUploadBytes int64                   `json:"maxUploadBytes"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.MaxUploadBytes != 4<<20 {
		t.Fatalf("maxUploadBytes = %d, want %d", payload.MaxUploadBytes, 4<<20)
	}
	if len(payload.Targets) != 1 || payload.Targets[0].ServiceID != "app" || payload.Targets[0].AppDir != appDir ||
		payload.Targets[0].RelativePath != "front/dist" || !payload.Targets[0].DistExists {
		t.Fatalf("unexpected targets: %#v", payload.Targets)
	}
}

func TestFrontendDeployRequiresSession(t *testing.T) {
	handler, _, _, _, _ := frontendTestHandler(t)
	zipData := frontendZipFixture(t, map[string]string{"index.html": "x"})
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendUploadRequest(t, nil, "dist.zip", zipData))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated deploy status = %d, want 401", res.Code)
	}
}

func TestCustomFrontendTargetCreateDeployAndDelete(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	siteRoot := t.TempDir()
	targetDir := filepath.Join(siteRoot, "dist")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "index.html"), []byte("old site"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": "独立前端", "dir": targetDir}))
	if res.Code != http.StatusCreated {
		t.Fatalf("create custom target status = %d: %s", res.Code, res.Body.String())
	}
	var created frontendTargetSummary
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Kind != "custom" || created.CustomID == "" || created.Dir != targetDir || created.Name != "独立前端" {
		t.Fatalf("unexpected created target: %#v", created)
	}
	customID := created.CustomID

	duplicate := httptest.NewRecorder()
	handler.ServeHTTP(duplicate, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": "重复", "dir": targetDir}))
	if duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate custom target status = %d, want 409: %s", duplicate.Code, duplicate.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/frontend/targets", nil)
	listReq.AddCookie(cookie)
	listRes := httptest.NewRecorder()
	handler.ServeHTTP(listRes, listReq)
	var listed struct {
		Targets []frontendTargetSummary `json:"targets"`
	}
	if err := json.Unmarshal(listRes.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, target := range listed.Targets {
		if target.TargetID == customID && target.Kind == "custom" && target.Dir == targetDir {
			found = true
		}
	}
	if !found {
		t.Fatalf("custom target missing from list: %#v", listed.Targets)
	}

	zipData := frontendZipFixture(t, map[string]string{"index.html": "new site", "assets/app.js": "x"})
	deployRes := httptest.NewRecorder()
	handler.ServeHTTP(deployRes, frontendUploadRequestTo(t, cookie, "/api/frontend/custom/"+customID+"/deploy", "dist.zip", zipData))
	if deployRes.Code != http.StatusOK {
		t.Fatalf("custom deploy status = %d: %s", deployRes.Code, deployRes.Body.String())
	}
	result := decodeFrontendResult(t, deployRes)
	if result.Kind != "custom" || result.CustomID != customID || result.Path != targetDir || result.Backup == "" || !isFrontendBackupName("dist", result.Backup) {
		t.Fatalf("unexpected custom deploy result: %#v", result)
	}
	if data, err := os.ReadFile(filepath.Join(targetDir, "index.html")); err != nil || string(data) != "new site" {
		t.Fatalf("custom target index.html = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(siteRoot, result.Backup, "index.html")); err != nil || string(data) != "old site" {
		t.Fatalf("custom backup index.html = %q, %v", data, err)
	}

	infoReq := httptest.NewRequest(http.MethodGet, "/api/frontend/custom/"+customID, nil)
	infoReq.AddCookie(cookie)
	infoRes := httptest.NewRecorder()
	handler.ServeHTTP(infoRes, infoReq)
	if infoRes.Code != http.StatusOK {
		t.Fatalf("custom info status = %d: %s", infoRes.Code, infoRes.Body.String())
	}
	var info frontendTargetInfo
	if err := json.Unmarshal(infoRes.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.CustomID != customID || info.FileCount != 2 || len(info.Backups) != 1 {
		t.Fatalf("unexpected custom info: %#v", info)
	}

	deleteReq := httptest.NewRequest(http.MethodDelete, "/api/frontend/custom/"+customID, nil)
	deleteReq.AddCookie(cookie)
	deleteRes := httptest.NewRecorder()
	handler.ServeHTTP(deleteRes, deleteReq)
	if deleteRes.Code != http.StatusNoContent {
		t.Fatalf("delete custom target status = %d: %s", deleteRes.Code, deleteRes.Body.String())
	}
	if data, err := os.ReadFile(filepath.Join(targetDir, "index.html")); err != nil || string(data) != "new site" {
		t.Fatalf("deleting custom target removed files: %q, %v", data, err)
	}
	missingReq := httptest.NewRequest(http.MethodGet, "/api/frontend/custom/"+customID, nil)
	missingReq.AddCookie(cookie)
	missingRes := httptest.NewRecorder()
	handler.ServeHTTP(missingRes, missingReq)
	if missingRes.Code != http.StatusNotFound {
		t.Fatalf("deleted custom target info status = %d, want 404", missingRes.Code)
	}
}

func TestCustomFrontendTargetRejectsUnsafeDirs(t *testing.T) {
	handler, _, cookie, appDir, _ := frontendTestHandler(t)
	root := filepath.Dir(appDir)
	notDir := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(notDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		dir  string
	}{
		{name: "root", dir: "/"},
		{name: "relative", dir: "data/www/dist"},
		{name: "single level", dir: "/data"},
		{name: "system dir", dir: "/etc/nginx/html"},
		{name: "missing parent", dir: filepath.Join(root, "missing", "dist")},
		{name: "existing file", dir: notDir},
		{name: "app dir", dir: appDir},
		{name: "ancestor of app", dir: root},
		{name: "service front dist", dir: filepath.Join(appDir, "front", "dist")},
		{name: "database dir", dir: filepath.Join(root, "inventory.db", "dist")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": "测试", "dir": tc.dir}))
			if res.Code != http.StatusBadRequest {
				t.Fatalf("dir %q status = %d, want 400: %s", tc.dir, res.Code, res.Body.String())
			}
		})
	}
}
