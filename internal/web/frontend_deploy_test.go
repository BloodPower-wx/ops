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
	manager := ops.NewManager(cfg, nil)
	handler := NewHandler(cfg, manager, nil)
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
	req := httptest.NewRequest(http.MethodPost, "/api/services/app/frontend", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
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
	if result.Path != "front/dist" || result.Files != 2 || result.Backup == "" || !isFrontendBackupName(result.Backup) {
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
	backups := listFrontendBackups(frontDir)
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
		Targets []frontendTargetSummary `json:"targets"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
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
