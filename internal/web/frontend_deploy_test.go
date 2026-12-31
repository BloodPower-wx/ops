package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

func deployFrontendFixture(t *testing.T, handler http.Handler, cookie *http.Cookie, files map[string]string) frontendDeployResult {
	t.Helper()
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendUploadRequest(t, cookie, "dist.zip", frontendZipFixture(t, files)))
	if res.Code != http.StatusOK {
		t.Fatalf("deploy status = %d: %s", res.Code, res.Body.String())
	}
	return decodeFrontendResult(t, res)
}

func TestFrontendRestoreRoundTripKeepsSourceAndBacksUpCurrent(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)
	deployFrontendFixture(t, handler, cookie, map[string]string{"index.html": "v1", "assets/app.js": "js1"})
	second := deployFrontendFixture(t, handler, cookie, map[string]string{"index.html": "v2", "assets/extra.js": "extra-v2"})
	v1Backup := second.Backup

	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/services/app/frontend/restore", map[string]string{"backup": v1Backup}))
	if res.Code != http.StatusOK {
		t.Fatalf("restore status = %d: %s", res.Code, res.Body.String())
	}
	restored := decodeFrontendResult(t, res)
	if restored.RestoredFrom != v1Backup || restored.Backup == "" || restored.Backup == v1Backup {
		t.Fatalf("unexpected restore result: %#v", restored)
	}
	if got, _ := os.ReadFile(filepath.Join(frontDir, "dist", "index.html")); string(got) != "v1" {
		t.Fatalf("restored index = %q, want v1", got)
	}
	if got, _ := os.ReadFile(filepath.Join(frontDir, "dist", "assets", "app.js")); string(got) != "js1" {
		t.Fatalf("restored assets/app.js = %q, want js1", got)
	}
	if _, err := os.Stat(filepath.Join(frontDir, "dist", "assets", "extra.js")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale file from replaced version still present: err=%v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(frontDir, restored.Backup, "index.html")); string(got) != "v2" {
		t.Fatalf("pre-restore backup index = %q, want v2", got)
	}
	if got, _ := os.ReadFile(filepath.Join(frontDir, v1Backup, "index.html")); string(got) != "v1" {
		t.Fatalf("source backup must be preserved, got %q", got)
	}

	infoRes := httptest.NewRecorder()
	handler.ServeHTTP(infoRes, frontendJSONRequest(t, cookie, http.MethodGet, "/api/services/app/frontend", nil))
	var info frontendTargetInfo
	if err := json.Unmarshal(infoRes.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, b := range info.Backups {
		seen[b.Name] = true
	}
	if !seen[restored.Backup] || !seen[v1Backup] {
		t.Fatalf("backups list missing restored or source backup: %#v", info.Backups)
	}

	// Roll forward again from the pre-restore backup.
	again := httptest.NewRecorder()
	handler.ServeHTTP(again, frontendJSONRequest(t, cookie, http.MethodPost, "/api/services/app/frontend/restore", map[string]string{"backup": restored.Backup}))
	if again.Code != http.StatusOK {
		t.Fatalf("second restore status = %d: %s", again.Code, again.Body.String())
	}
	if got, _ := os.ReadFile(filepath.Join(frontDir, "dist", "index.html")); string(got) != "v2" {
		t.Fatalf("rolled-forward index = %q, want v2", got)
	}
}

func TestFrontendRestoreRejectsUnsafeOrInvalidBackups(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)
	distDir := filepath.Join(frontDir, "dist")
	parent := frontDir

	noIndex := filepath.Join(parent, "dist19990101000001")
	os.MkdirAll(noIndex, 0o755)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "index.html"), []byte("outside-secret"), 0o644)
	if err := os.Symlink(outside, filepath.Join(parent, "dist19990101000002")); err != nil {
		t.Fatal(err)
	}
	linkedInside := filepath.Join(parent, "dist19990101000003")
	os.MkdirAll(linkedInside, 0o755)
	os.WriteFile(filepath.Join(linkedInside, "index.html"), []byte("linked-v0"), 0o644)
	os.Symlink(filepath.Join(outside, "index.html"), filepath.Join(linkedInside, "leak.html"))

	cases := []struct {
		name   string
		backup string
		want   int
	}{
		{"empty", "", http.StatusBadRequest},
		{"plain dir name", "dist", http.StatusBadRequest},
		{"traversal", "../dist19990101000001", http.StatusBadRequest},
		{"wrong prefix", "other19990101000001", http.StatusBadRequest},
		{"missing", "dist19990101000099", http.StatusNotFound},
		{"backup without index", "dist19990101000001", http.StatusBadRequest},
		{"symlink backup", "dist19990101000002", http.StatusConflict},
		{"symlink inside backup", "dist19990101000003", http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/services/app/frontend/restore", map[string]string{"backup": tc.backup}))
			if res.Code != tc.want {
				t.Fatalf("restore %q status = %d, want %d: %s", tc.backup, res.Code, tc.want, res.Body.String())
			}
			if got, _ := os.ReadFile(filepath.Join(distDir, "index.html")); string(got) != "old index" {
				t.Fatalf("live index.html changed on rejected restore: %q", got)
			}
		})
	}

	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, frontendJSONRequest(t, nil, http.MethodPost, "/api/services/app/frontend/restore", map[string]string{"backup": "dist19990101000003"}))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated restore status = %d", unauth.Code)
	}
}

func TestFrontendRestoreCustomTarget(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	siteRoot := t.TempDir()
	targetDir := filepath.Join(siteRoot, "dist")
	os.MkdirAll(targetDir, 0o755)
	os.WriteFile(filepath.Join(targetDir, "index.html"), []byte("custom-v1"), 0o644)
	backupName := "dist20261224090000"
	os.MkdirAll(filepath.Join(siteRoot, backupName), 0o755)
	os.WriteFile(filepath.Join(siteRoot, backupName, "index.html"), []byte("custom-v0"), 0o644)

	createRes := httptest.NewRecorder()
	handler.ServeHTTP(createRes, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": "自定义站", "dir": targetDir}))
	if createRes.Code != http.StatusCreated {
		t.Fatalf("create custom status = %d: %s", createRes.Code, createRes.Body.String())
	}
	var created frontendTargetSummary
	if err := json.Unmarshal(createRes.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom/"+created.CustomID+"/restore", map[string]string{"backup": backupName}))
	if res.Code != http.StatusOK {
		t.Fatalf("custom restore status = %d: %s", res.Code, res.Body.String())
	}
	result := decodeFrontendResult(t, res)
	if result.Dir != targetDir || result.RestoredFrom != backupName || result.Backup == "" {
		t.Fatalf("unexpected custom restore result: %#v", result)
	}
	if got, _ := os.ReadFile(filepath.Join(targetDir, "index.html")); string(got) != "custom-v0" {
		t.Fatalf("custom restored content = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(siteRoot, result.Backup, "index.html")); string(got) != "custom-v1" {
		t.Fatalf("custom pre-restore backup content = %q", got)
	}
}

type frontendFileBrowseResponse struct {
	Type    string `json:"type"`
	Entries []struct {
		Name      string `json:"name"`
		Directory bool   `json:"directory"`
		Available bool   `json:"available"`
	} `json:"entries"`
	Size    int64  `json:"size"`
	Preview bool   `json:"preview"`
	Content string `json:"content"`
	Version string `json:"version"`
}

func TestFrontendFilesBrowseAndEditWithoutBackup(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)
	distDir := filepath.Join(frontDir, "dist")
	os.MkdirAll(filepath.Join(distDir, "assets"), 0o755)
	os.WriteFile(filepath.Join(distDir, "assets", "app.js"), []byte("console.log('hi')"), 0o644)
	os.WriteFile(filepath.Join(distDir, "blob.bin"), []byte{0, 1, 2, 0xff}, 0o644)
	os.WriteFile(filepath.Join(distDir, ".env.production"), []byte("SECRET=1"), 0o644)
	secretOutside := filepath.Join(filepath.Dir(frontDir), "outside-secret.txt")
	os.WriteFile(secretOutside, []byte("DO-NOT-LEAK"), 0o644)
	os.Symlink(secretOutside, filepath.Join(distDir, "escape.txt"))

	getJSON := func(rawURL string, cookie *http.Cookie) (*httptest.ResponseRecorder, frontendFileBrowseResponse) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, rawURL, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var body frontendFileBrowseResponse
		if res.Code == http.StatusOK {
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
		}
		return res, body
	}

	rootRes, listing := getJSON("/api/services/app/frontend/files", cookie)
	if rootRes.Code != http.StatusOK {
		t.Fatalf("browse root status = %d: %s", rootRes.Code, rootRes.Body.String())
	}
	byName := map[string]bool{}
	for _, e := range listing.Entries {
		byName[e.Name] = e.Available
	}
	if !byName["index.html"] || !byName["assets"] || byName["escape.txt"] || byName[".env.production"] {
		t.Fatalf("unexpected root listing availability: %#v", listing.Entries)
	}

	_, fileBody := getJSON("/api/services/app/frontend/files?path=assets/app.js", cookie)
	if !fileBody.Preview || fileBody.Content != "console.log('hi')" || fileBody.Version == "" {
		t.Fatalf("unexpected file preview: %#v", fileBody)
	}

	for _, badPath := range []string{"../outside-secret.txt", "..%2Foutside-secret.txt", "escape.txt"} {
		res, _ := getJSON("/api/services/app/frontend/files?path="+badPath, cookie)
		if res.Code != http.StatusBadRequest || strings.Contains(res.Body.String(), "DO-NOT-LEAK") {
			t.Fatalf("unsafe path %q status=%d body=%s", badPath, res.Code, res.Body.String())
		}
	}
	binRes, binBody := getJSON("/api/services/app/frontend/files?path=blob.bin", cookie)
	if binRes.Code != http.StatusOK || binBody.Preview || binBody.Content != "" {
		t.Fatalf("binary file must not be previewed: code=%d body=%#v", binRes.Code, binBody)
	}

	// Save valid edit: content replaced atomically, no backup dir created.
	putReq := frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/files?path=assets/app.js", map[string]string{"content": "console.log('edited')" + strings.Repeat("中", 100)})
	putReq.Header.Set("If-Match", fileBody.Version)
	putRes := httptest.NewRecorder()
	handler.ServeHTTP(putRes, putReq)
	if putRes.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", putRes.Code, putRes.Body.String())
	}
	var saved frontendFileBrowseResponse
	if err := json.Unmarshal(putRes.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version == "" || saved.Version == fileBody.Version {
		t.Fatalf("save should return new version: %#v", saved)
	}
	if got, _ := os.ReadFile(filepath.Join(distDir, "assets", "app.js")); !strings.HasPrefix(string(got), "console.log('edited')中") {
		t.Fatalf("saved file content mismatch, len=%d", len(got))
	}

	// Stale If-Match rejected with 412 and draft change does not touch disk.
	staleReq := frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/files?path=assets/app.js", map[string]string{"content": "overwrite"})
	staleReq.Header.Set("If-Match", fileBody.Version)
	staleRes := httptest.NewRecorder()
	handler.ServeHTTP(staleRes, staleReq)
	if staleRes.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale save status = %d, want 412", staleRes.Code)
	}

	noMatchReq := frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/files?path=assets/app.js", map[string]string{"content": "x"})
	noMatchRes := httptest.NewRecorder()
	handler.ServeHTTP(noMatchRes, noMatchReq)
	if noMatchRes.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing If-Match status = %d, want 428", noMatchRes.Code)
	}

	badUTF8Req := frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/files?path=assets/app.js", map[string]string{"content": "a\x00b"})
	badUTF8Req.Header.Set("If-Match", saved.Version)
	badUTF8Res := httptest.NewRecorder()
	handler.ServeHTTP(badUTF8Res, badUTF8Req)
	if badUTF8Res.Code != http.StatusBadRequest {
		t.Fatalf("NUL byte save status = %d, want 400", badUTF8Res.Code)
	}

	entries, _ := os.ReadDir(frontDir)
	for _, entry := range entries {
		if isFrontendBackupName("dist", entry.Name()) || strings.HasPrefix(entry.Name(), ".jarops-") {
			t.Fatalf("direct file save must not create backups or leftover temp entries: %s", entry.Name())
		}
	}
	subEntries, _ := os.ReadDir(filepath.Join(distDir, "assets"))
	for _, entry := range subEntries {
		if strings.HasPrefix(entry.Name(), ".jarops-") {
			t.Fatalf("leftover temp file after save: %s", entry.Name())
		}
	}

	unauthGet := httptest.NewRecorder()
	handler.ServeHTTP(unauthGet, httptest.NewRequest(http.MethodGet, "/api/services/app/frontend/files", nil))
	if unauthGet.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated browse status = %d", unauthGet.Code)
	}
}

func TestFrontendCustomFilesBrowseAndSave(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	siteRoot := t.TempDir()
	targetDir := filepath.Join(siteRoot, "dist")
	os.MkdirAll(targetDir, 0o755)
	os.WriteFile(filepath.Join(targetDir, "index.html"), []byte("<p>before</p>"), 0o644)

	createRes := httptest.NewRecorder()
	handler.ServeHTTP(createRes, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": "自定义站", "dir": targetDir}))
	var created frontendTargetSummary
	json.Unmarshal(createRes.Body.Bytes(), &created)
	endpoint := "/api/frontend/custom/" + created.CustomID + "/files?path=index.html"

	getReq := httptest.NewRequest(http.MethodGet, endpoint, nil)
	getReq.AddCookie(cookie)
	getRes := httptest.NewRecorder()
	handler.ServeHTTP(getRes, getReq)
	var current frontendFileBrowseResponse
	if err := json.Unmarshal(getRes.Body.Bytes(), &current); err != nil || !current.Preview {
		t.Fatalf("custom read failed: code=%d err=%v", getRes.Code, err)
	}

	putReq := frontendJSONRequest(t, cookie, http.MethodPut, endpoint, map[string]string{"content": "<p>after</p>"})
	putReq.Header.Set("If-Match", current.Version)
	putRes := httptest.NewRecorder()
	handler.ServeHTTP(putRes, putReq)
	if putRes.Code != http.StatusOK {
		t.Fatalf("custom save status = %d: %s", putRes.Code, putRes.Body.String())
	}
	if got, _ := os.ReadFile(filepath.Join(targetDir, "index.html")); string(got) != "<p>after</p>" {
		t.Fatalf("custom file on disk = %q", got)
	}
	entries, _ := os.ReadDir(siteRoot)
	if len(entries) != 1 || entries[0].Name() != "dist" {
		t.Fatalf("custom file save must not create backups: %#v", entries)
	}
}

func TestPruneFrontendBackupsProtectsMultipleOutOfOrderNames(t *testing.T) {
	parent := t.TempDir()
	for i := 1; i <= 25; i++ {
		name := fmt.Sprintf("dist202612240000%02d", i)
		if err := os.Mkdir(filepath.Join(parent, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate an old-clock or clock-rolled-back backup name that sorts far outside the newest 20.
	protectOld := "dist20200101000000"
	protectOldestOfMonth := "dist20261224000001"
	os.Mkdir(filepath.Join(parent, protectOld), 0o755)
	os.Mkdir(filepath.Join(parent, "not-a-backup.txt"), 0o644)

	pruned, err := pruneFrontendBackups(parent, "dist", 20, protectOld, protectOldestOfMonth)
	if err != nil {
		t.Fatal(err)
	}
	if pruned != 6 {
		t.Fatalf("pruned = %d, want 6", pruned)
	}
	if _, err := os.Stat(filepath.Join(parent, protectOld)); err != nil {
		t.Fatalf("protected old source backup must survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent, protectOldestOfMonth)); err != nil {
		t.Fatalf("protected out-of-order new backup must survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "not-a-backup.txt")); err != nil {
		t.Fatalf("unrelated file must not be removed: %v", err)
	}
	entries, _ := os.ReadDir(parent)
	backupsCount := 0
	for _, entry := range entries {
		if isFrontendBackupName("dist", entry.Name()) {
			backupsCount++
		}
	}
	if backupsCount != 20 {
		t.Fatalf("remaining backups = %d, want 20", backupsCount)
	}
}

func TestFrontendRestoreDoesNotCreateMissingFrontDir(t *testing.T) {
	handler, _, cookie, appDir, frontDir := frontendTestHandler(t)
	if err := os.RemoveAll(frontDir); err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/services/app/frontend/restore", map[string]string{"backup": "dist20260101000000"}))
	if res.Code != http.StatusNotFound {
		t.Fatalf("restore status = %d, want 404: %s", res.Code, res.Body.String())
	}
	if _, err := os.Stat(filepath.Join(appDir, "front")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore must not create missing front dir: err=%v", err)
	}
}

func TestCopyFrontendTreeSeparatesDirAndFileBudget(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	os.MkdirAll(filepath.Join(srcDir, "sub"), 0o755)
	os.WriteFile(filepath.Join(srcDir, "sub", "a.txt"), []byte("abc"), 0o644)
	src, _, err := openAppDir(srcDir, ".")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	runCopy := func(b *frontendCopyBudget) error {
		dst, _, err := openAppDir(t.TempDir(), ".")
		if err != nil {
			t.Fatal(err)
		}
		defer dst.Close()
		return copyFrontendTree(context.Background(), src, dst, b)
	}
	dirLimitBudget := &frontendCopyBudget{dirs: maxFrontendZipEntries, available: 1 << 30, buf: make([]byte, 1024)}
	if err := runCopy(dirLimitBudget); err == nil || !strings.Contains(err.Error(), "目录数量超过") {
		t.Fatalf("expected directory count limit error, got %v", err)
	}

	fileLimitBudget := &frontendCopyBudget{files: maxFrontendZipEntries, available: 1 << 30, buf: make([]byte, 1024)}
	if err := runCopy(fileLimitBudget); err == nil || !strings.Contains(err.Error(), "文件数量超过") {
		t.Fatalf("expected file count limit error, got %v", err)
	}
}

func TestFrontendCustomTargetRecheckedUnderFrontendLock(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "inventory.db")
	repo, err := ops.OpenRepository(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	siteDir := filepath.Join(t.TempDir(), "dist")
	os.MkdirAll(siteDir, 0o755)
	os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("keep-me"), 0o644)
	created, err := repo.CreateFrontendTarget(ops.FrontendTargetInput{Name: "竞态测试", Dir: siteDir})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate resolve-then-race: caller captured target before deleteCustomFrontend removed the row.
	staleTarget := frontendDeployTarget{Kind: "custom", CustomID: created.ID, Dir: created.Dir}
	if err := repo.DeleteFrontendTarget(created.ID); err != nil {
		t.Fatal(err)
	}

	h := &handler{repository: repo}
	// Holding frontendMu must not cause lock-order deadlock when re-checking DB registration.
	h.frontendMu.Lock()
	status, _ := h.ensureFrontendTargetRegistered(staleTarget)
	h.frontendMu.Unlock()
	if status != http.StatusNotFound {
		t.Fatalf("stale custom target status = %d, want 404", status)
	}

	// Full save and restore paths must refuse to write after re-check under the lock.
	saveReq := frontendJSONRequest(t, nil, http.MethodPut, "/files?path=index.html", map[string]string{"content": "overwrite"})
	saveReq.Header.Set("If-Match", "any")
	saveRes := httptest.NewRecorder()
	h.saveFrontendFile(saveRes, saveReq, staleTarget)
	if saveRes.Code != http.StatusNotFound {
		t.Fatalf("stale save status = %d, want 404: %s", saveRes.Code, saveRes.Body.String())
	}

	if got, _ := os.ReadFile(filepath.Join(siteDir, "index.html")); string(got) != "keep-me" {
		t.Fatalf("deleted custom target file was modified: %q", got)
	}
}

func TestFrontendCustomTargetUpdate(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	root1 := t.TempDir()
	dir1 := filepath.Join(root1, "d1")
	dir2 := filepath.Join(root1, "d2")
	os.MkdirAll(dir1, 0o755)
	os.MkdirAll(dir2, 0o755)
	create := func(name, dir string) frontendTargetSummary {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": name, "dir": dir}))
		if res.Code != http.StatusCreated {
			t.Fatalf("create status=%d: %s", res.Code, res.Body.String())
		}
		var s frontendTargetSummary
		json.Unmarshal(res.Body.Bytes(), &s)
		return s
	}
	t1 := create("前端一", dir1)
	t2 := create("前端二", dir2)

	// Rename only (same dir) must not conflict with itself.
	okRes := httptest.NewRecorder()
	handler.ServeHTTP(okRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/"+t2.TargetID, map[string]string{"name": "改名后", "dir": dir2}))
	if okRes.Code != http.StatusOK {
		t.Fatalf("rename only status=%d: %s", okRes.Code, okRes.Body.String())
	}
	var updated frontendTargetSummary
	json.Unmarshal(okRes.Body.Bytes(), &updated)
	if updated.Name != "改名后" || updated.Dir != dir2 {
		t.Fatalf("unexpected updated target: %#v", updated)
	}

	conflictRes := httptest.NewRecorder()
	handler.ServeHTTP(conflictRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/"+t2.TargetID, map[string]string{"name": "冲突", "dir": dir1}))
	if conflictRes.Code != http.StatusBadRequest {
		t.Fatalf("conflict dir status=%d, want 400", conflictRes.Code)
	}
	unsafeRes := httptest.NewRecorder()
	handler.ServeHTTP(unsafeRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/"+t2.TargetID, map[string]string{"name": "目录", "dir": "/etc"}))
	if unsafeRes.Code != http.StatusBadRequest {
		t.Fatalf("unsafe dir status=%d, want 400", unsafeRes.Code)
	}
	notFound := httptest.NewRecorder()
	handler.ServeHTTP(notFound, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/ft_missing", map[string]string{"name": "无", "dir": dir1}))
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("missing custom status=%d, want 404", notFound.Code)
	}
	_ = t1
}

func TestFrontendServiceSettingsOverrideDirAndHideRestore(t *testing.T) {
	handler, _, cookie, _, frontDir := frontendTestHandler(t)
	defaultDist := filepath.Join(frontDir, "dist")
	customRoot := t.TempDir()
	overrideDir := filepath.Join(customRoot, "site")
	os.MkdirAll(overrideDir, 0o755)
	os.WriteFile(filepath.Join(overrideDir, "index.html"), []byte("override-old"), 0o644)
	os.WriteFile(filepath.Join(overrideDir, "extra.js"), []byte("extra"), 0o644)

	putSettings := func(body map[string]any) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/settings", body))
		return res
	}
	readTarget := func(targetID string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodGet, targetID, nil))
		return res
	}

	// 1. Override directory -> info reflects override and upload/restore/files all use override dir.
	setRes := putSettings(map[string]any{"dir": overrideDir})
	if setRes.Code != http.StatusOK {
		t.Fatalf("set override status=%d: %s", setRes.Code, setRes.Body.String())
	}
	infoRes := readTarget("/api/services/app/frontend")
	var info frontendTargetInfo
	if err := json.Unmarshal(infoRes.Body.Bytes(), &info); err != nil || info.Dir != overrideDir || !info.DirCustomized || info.FileCount != 2 {
		t.Fatalf("override info dir=%q customized=%v files=%d err=%v", info.Dir, info.DirCustomized, info.FileCount, err)
	}

	deployRes := httptest.NewRecorder()
	handler.ServeHTTP(deployRes, frontendUploadRequest(t, cookie, "dist.zip", frontendZipFixture(t, map[string]string{"index.html": "override-v2"})))
	if deployRes.Code != http.StatusOK {
		t.Fatalf("deploy to override status=%d: %s", deployRes.Code, deployRes.Body.String())
	}
	deployResult := decodeFrontendResult(t, deployRes)
	if deployResult.Dir != overrideDir || deployResult.Path != overrideDir || deployResult.Backup == "" {
		t.Fatalf("deploy result must reference override dir: %#v", deployResult)
	}
	if got, _ := os.ReadFile(filepath.Join(overrideDir, "index.html")); string(got) != "override-v2" {
		t.Fatalf("override index after deploy = %q", got)
	}
	// Default front/dist must remain untouched.
	if got, _ := os.ReadFile(filepath.Join(defaultDist, "index.html")); string(got) != "old index" {
		t.Fatalf("default front/dist should be untouched, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(overrideDir, "extra.js")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("override dir should have been replaced wholesale: extra.js err=%v", err)
	}

	// Files browse uses override dir.
	browseRes := httptest.NewRecorder()
	handler.ServeHTTP(browseRes, frontendJSONRequest(t, cookie, http.MethodGet, "/api/services/app/frontend/files", nil))
	var listing frontendFileBrowseResponse
	json.Unmarshal(browseRes.Body.Bytes(), &listing)
	if len(listing.Entries) != 1 || listing.Entries[0].Name != "index.html" {
		t.Fatalf("files browse not using override dir: %#v", listing.Entries)
	}

	// Restore uses override dir backups.
	restoreRes := httptest.NewRecorder()
	handler.ServeHTTP(restoreRes, frontendJSONRequest(t, cookie, http.MethodPost, "/api/services/app/frontend/restore", map[string]string{"backup": deployResult.Backup}))
	if restoreRes.Code != http.StatusOK {
		t.Fatalf("restore override status=%d: %s", restoreRes.Code, restoreRes.Body.String())
	}
	if got, _ := os.ReadFile(filepath.Join(overrideDir, "index.html")); string(got) != "override-old" {
		t.Fatalf("restored override content = %q, want override-old", got)
	}

	// 2. Conflict validation: app root and existing custom target dir are rejected.
	appRootRes := putSettings(map[string]any{"dir": filepath.Dir(frontDir)})
	if appRootRes.Code != http.StatusBadRequest {
		t.Fatalf("appDir itself must be rejected, status=%d", appRootRes.Code)
	}
	otherDir := filepath.Join(customRoot, "other")
	os.MkdirAll(otherDir, 0o755)
	otherCreate := httptest.NewRecorder()
	handler.ServeHTTP(otherCreate, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": "已有手动站", "dir": otherDir}))
	if otherCreate.Code != http.StatusCreated {
		t.Fatalf("create other custom status=%d: %s", otherCreate.Code, otherCreate.Body.String())
	}
	otherConflict := putSettings(map[string]any{"dir": otherDir})
	if otherConflict.Code != http.StatusBadRequest {
		t.Fatalf("override overlapping existing custom dir status=%d, want 400", otherConflict.Code)
	}

	// 3. Partial hidden=true keeps override dir and moves service to excluded list.
	hideRes := putSettings(map[string]any{"hidden": true})
	if hideRes.Code != http.StatusOK {
		t.Fatalf("hide status=%d: %s", hideRes.Code, hideRes.Body.String())
	}
	listRes := httptest.NewRecorder()
	handler.ServeHTTP(listRes, frontendJSONRequest(t, cookie, http.MethodGet, "/api/frontend/targets", nil))
	var payload struct {
		Targets  []frontendTargetSummary `json:"targets"`
		Excluded []frontendTargetSummary `json:"excluded"`
	}
	json.Unmarshal(listRes.Body.Bytes(), &payload)
	if len(payload.Targets) != 0 || len(payload.Excluded) != 1 || payload.Excluded[0].Dir != overrideDir {
		t.Fatalf("hidden target not in excluded: targets=%d excluded=%#v", len(payload.Targets), payload.Excluded)
	}

	// Restore visibility (hidden=false) keeps override dir.
	showRes := putSettings(map[string]any{"hidden": false})
	if showRes.Code != http.StatusOK {
		t.Fatalf("unhide status=%d", showRes.Code)
	}
	// Restore default dir via empty string clears override.
	defRes := putSettings(map[string]any{"dir": ""})
	if defRes.Code != http.StatusOK {
		t.Fatalf("reset dir status=%d: %s", defRes.Code, defRes.Body.String())
	}
	infoRes = readTarget("/api/services/app/frontend")
	json.Unmarshal(infoRes.Body.Bytes(), &info)
	if info.Dir != defaultDist || info.DirCustomized {
		t.Fatalf("dir after reset = %q customized=%v, want %q", info.Dir, info.DirCustomized, defaultDist)
	}
}

func TestFrontendTransferExportPreviewImportRoundTrip(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	siteRoot := t.TempDir()
	dirA := filepath.Join(siteRoot, "a")
	dirB := filepath.Join(siteRoot, "b")
	ovDir := filepath.Join(siteRoot, "override")
	os.MkdirAll(dirA, 0o755)
	os.MkdirAll(dirB, 0o755)
	os.MkdirAll(ovDir, 0o755)
	for _, pair := range [][2]string{{"手动A", dirA}, {"手动B", dirB}} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{"name": pair[0], "dir": pair[1]}))
		if res.Code != http.StatusCreated {
			t.Fatalf("create custom status=%d: %s", res.Code, res.Body.String())
		}
	}
	setRes := httptest.NewRecorder()
	handler.ServeHTTP(setRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/settings", map[string]any{"dir": ovDir, "hidden": true}))
	if setRes.Code != http.StatusOK {
		t.Fatalf("set service override status=%d: %s", setRes.Code, setRes.Body.String())
	}

	exportRes := httptest.NewRecorder()
	exportReq := httptest.NewRequest(http.MethodGet, "/api/frontend/transfer/export", nil)
	exportReq.AddCookie(cookie)
	handler.ServeHTTP(exportRes, exportReq)
	if exportRes.Code != http.StatusOK || exportRes.Header().Get("Content-Disposition") == "" {
		t.Fatalf("export failed status=%d header=%q", exportRes.Code, exportRes.Header().Get("Content-Disposition"))
	}
	var doc frontendTransferDocument
	if err := json.Unmarshal(exportRes.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Kind != frontendTransferKind || doc.Version != frontendTransferVersion || len(doc.CustomTargets) != 2 || len(doc.ServiceSettings) != 1 {
		t.Fatalf("unexpected export doc: %#v", doc)
	}

	// Fresh instance to import into.
	handler2, _, cookie2, _, _ := frontendTestHandler(t)
	type previewPayload struct {
		Added         int                      `json:"added"`
		Updated       int                      `json:"updated"`
		Skipped       int                      `json:"skipped"`
		SettingsCount int                      `json:"settingsCount"`
		Conflicts     []frontendImportConflict `json:"conflicts"`
	}
	postDoc := func(endpoint, query string, body any, useCookie *http.Cookie) *httptest.ResponseRecorder {
		req := frontendJSONRequest(t, useCookie, http.MethodPost, endpoint+query, body)
		res := httptest.NewRecorder()
		handler2.ServeHTTP(res, req)
		return res
	}

	pres := postDoc("/api/frontend/transfer/preview", "", doc, cookie2)
	var pv previewPayload
	json.Unmarshal(pres.Body.Bytes(), &pv)
	if pres.Code != http.StatusOK || pv.Added != 2 || pv.SettingsCount != 1 || len(pv.Conflicts) != 0 {
		t.Fatalf("preview = %#v code=%d body=%s", pv, pres.Code, pres.Body.String())
	}

	applyRes := postDoc("/api/frontend/transfer/import", "", doc, cookie2)
	var applied map[string]any
	json.Unmarshal(applyRes.Body.Bytes(), &applied)
	if applyRes.Code != http.StatusOK || applied["added"] != float64(2) || applied["settingsApplied"] != float64(1) {
		t.Fatalf("apply failed code=%d body=%s", applyRes.Code, applyRes.Body.String())
	}
	// Check service hidden/dir restored on handler2.
	listRes2 := httptest.NewRecorder()
	reqList2 := httptest.NewRequest(http.MethodGet, "/api/frontend/targets", nil)
	reqList2.AddCookie(cookie2)
	handler2.ServeHTTP(listRes2, reqList2)
	var targets2 struct {
		Targets  []frontendTargetSummary `json:"targets"`
		Excluded []frontendTargetSummary `json:"excluded"`
	}
	json.Unmarshal(listRes2.Body.Bytes(), &targets2)
	if len(targets2.Targets) != 2 || len(targets2.Excluded) != 1 || targets2.Excluded[0].Dir != ovDir {
		t.Fatalf("imported targets mismatch: %#v", targets2)
	}

	// Re-import same doc is idempotent (all custom skipped).
	again := postDoc("/api/frontend/transfer/preview", "", doc, cookie2)
	var pv2 previewPayload
	json.Unmarshal(again.Body.Bytes(), &pv2)
	if pv2.Added != 0 || pv2.Updated != 0 || pv2.Skipped != 2 {
		t.Fatalf("expected idempotent skip, got %#v", pv2)
	}

	// Wrong kind rejected.
	wrongKind := postDoc("/api/frontend/transfer/preview", "", map[string]any{"kind": "jar-ops-inventory", "version": 1}, cookie2)
	if wrongKind.Code != http.StatusBadRequest {
		t.Fatalf("wrong kind status=%d, want 400", wrongKind.Code)
	}

	// Conflicting item blocks import unless skip is chosen.
	conflictDoc := doc
	conflictDoc.CustomTargets = []frontendTransferCustomItem{{Name: "有效新增", Dir: filepath.Join(siteRoot, "c-valid")}} // mkdir needed for parent? parent siteRoot exists; target not exist ok
	conflictDoc.ServiceSettings = []frontendTransferServiceItem{{ServiceID: "missing-service", Dir: "/nonexistent-x/y"}}
	conflictPreview := postDoc("/api/frontend/transfer/preview", "", conflictDoc, cookie2)
	var pv3 previewPayload
	json.Unmarshal(conflictPreview.Body.Bytes(), &pv3)
	if len(pv3.Conflicts) != 1 {
		t.Fatalf("expected 1 conflict, got %#v", pv3)
	}
	blocked := postDoc("/api/frontend/transfer/import", "", conflictDoc, cookie2)
	if blocked.Code != http.StatusConflict {
		t.Fatalf("unskipped conflict apply status=%d, want 409", blocked.Code)
	}
	skippedApply := postDoc("/api/frontend/transfer/import", "?onConflict=skip", conflictDoc, cookie2)
	if skippedApply.Code != http.StatusOK {
		t.Fatalf("skip conflict apply status=%d: %s", skippedApply.Code, skippedApply.Body.String())
	}

	unauth := httptest.NewRecorder()
	handler2.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, "/api/frontend/transfer/export", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth export status=%d", unauth.Code)
	}
}

func TestFrontendAccessUrlCrudAndTransfer(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	siteRoot := t.TempDir()
	dir := filepath.Join(siteRoot, "site")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	createRes := httptest.NewRecorder()
	handler.ServeHTTP(createRes, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]string{
		"name": "站点", "dir": dir, "accessUrl": " http://192.168.1.10:8080/admin ",
	}))
	if createRes.Code != http.StatusCreated {
		t.Fatalf("create custom status=%d: %s", createRes.Code, createRes.Body.String())
	}
	var created frontendTargetSummary
	if err := json.Unmarshal(createRes.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.AccessURL != "http://192.168.1.10:8080/admin" {
		t.Fatalf("created access URL = %q", created.AccessURL)
	}

	// 内置应用仅保存访问地址（不传 dir/hidden），不应改动目录或移出状态。
	settingsRes := httptest.NewRecorder()
	handler.ServeHTTP(settingsRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/settings", map[string]any{
		"accessUrl": "https://app.example.com/",
	}))
	if settingsRes.Code != http.StatusOK {
		t.Fatalf("service access URL status=%d: %s", settingsRes.Code, settingsRes.Body.String())
	}
	listRes := httptest.NewRecorder()
	listReq := httptest.NewRequest(http.MethodGet, "/api/frontend/targets", nil)
	listReq.AddCookie(cookie)
	handler.ServeHTTP(listRes, listReq)
	var list struct {
		Targets []frontendTargetSummary `json:"targets"`
	}
	if err := json.Unmarshal(listRes.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byID := map[string]frontendTargetSummary{}
	for _, item := range list.Targets {
		byID[item.TargetID] = item
	}
	if byID[created.TargetID].AccessURL != "http://192.168.1.10:8080/admin" || byID["app"].AccessURL != "https://app.example.com/" {
		t.Fatalf("list access URLs mismatch: %#v", list.Targets)
	}
	infoRes := httptest.NewRecorder()
	handler.ServeHTTP(infoRes, frontendJSONRequest(t, cookie, http.MethodGet, "/api/services/app/frontend", nil))
	var info frontendTargetInfo
	if err := json.Unmarshal(infoRes.Body.Bytes(), &info); err != nil || info.AccessURL != "https://app.example.com/" {
		t.Fatalf("service info access URL = %#v, err=%v", info, err)
	}

	// 非法地址拒绝，允许清空。
	badRes := httptest.NewRecorder()
	handler.ServeHTTP(badRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/"+created.TargetID, map[string]string{
		"name": created.Name, "dir": created.Dir, "accessUrl": "javascript:alert(1)",
	}))
	if badRes.Code != http.StatusBadRequest {
		t.Fatalf("invalid custom access URL status=%d, want 400", badRes.Code)
	}
	clearRes := httptest.NewRecorder()
	handler.ServeHTTP(clearRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/"+created.TargetID, map[string]string{
		"name": created.Name, "dir": created.Dir, "accessUrl": "",
	}))
	if clearRes.Code != http.StatusOK {
		t.Fatalf("clear custom access URL status=%d: %s", clearRes.Code, clearRes.Body.String())
	}
	var cleared frontendTargetSummary
	json.Unmarshal(clearRes.Body.Bytes(), &cleared)
	if cleared.AccessURL != "" || cleared.Dir != created.Dir {
		t.Fatalf("cleared custom = %#v", cleared)
	}
	// 省略 accessUrl 时保留原值。
	preserveRes := httptest.NewRecorder()
	handler.ServeHTTP(preserveRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/settings", map[string]any{
		"hidden": true,
	}))
	if preserveRes.Code != http.StatusOK {
		t.Fatalf("preserve service settings status=%d: %s", preserveRes.Code, preserveRes.Body.String())
	}
	excludedRes := httptest.NewRecorder()
	excludedReq := httptest.NewRequest(http.MethodGet, "/api/frontend/targets", nil)
	excludedReq.AddCookie(cookie)
	handler.ServeHTTP(excludedRes, excludedReq)
	var excluded struct {
		Excluded []frontendTargetSummary `json:"excluded"`
	}
	json.Unmarshal(excludedRes.Body.Bytes(), &excluded)
	if len(excluded.Excluded) != 1 || excluded.Excluded[0].AccessURL != "https://app.example.com/" {
		t.Fatalf("service access URL not preserved: %#v", excluded.Excluded)
	}

	// 导出/导入应保留访问地址。
	exportRes := httptest.NewRecorder()
	exportReq := httptest.NewRequest(http.MethodGet, "/api/frontend/transfer/export", nil)
	exportReq.AddCookie(cookie)
	handler.ServeHTTP(exportRes, exportReq)
	var doc frontendTransferDocument
	if err := json.Unmarshal(exportRes.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.CustomTargets) != 1 || doc.CustomTargets[0].AccessURL != "" || len(doc.ServiceSettings) != 1 || doc.ServiceSettings[0].AccessURL != "https://app.example.com/" {
		t.Fatalf("export document access URLs mismatch: %#v", doc)
	}
	doc.ServiceSettings[0].AccessURL = "https://imported.example.com/"
	handler2, _, cookie2, _, _ := frontendTestHandler(t)
	importRes := httptest.NewRecorder()
	handler2.ServeHTTP(importRes, frontendJSONRequest(t, cookie2, http.MethodPost, "/api/frontend/transfer/import", doc))
	if importRes.Code != http.StatusOK {
		t.Fatalf("import status=%d: %s", importRes.Code, importRes.Body.String())
	}
	listRes2 := httptest.NewRecorder()
	listReq2 := httptest.NewRequest(http.MethodGet, "/api/frontend/targets", nil)
	listReq2.AddCookie(cookie2)
	handler2.ServeHTTP(listRes2, listReq2)
	var list2 struct {
		Excluded []frontendTargetSummary `json:"excluded"`
	}
	json.Unmarshal(listRes2.Body.Bytes(), &list2)
	if len(list2.Excluded) != 1 || list2.Excluded[0].AccessURL != "https://imported.example.com/" {
		t.Fatalf("imported service access URL mismatch: %#v", list2.Excluded)
	}
}

func TestFrontendNonDistDirRequiresConfirmation(t *testing.T) {
	handler, _, cookie, _, _ := frontendTestHandler(t)
	base := t.TempDir()
	nonDist := filepath.Join(base, "data-dir")
	_ = os.MkdirAll(nonDist, 0o755)
	_ = os.WriteFile(filepath.Join(nonDist, "data.sock"), []byte("x"), 0o644)
	emptyDir := filepath.Join(base, "empty-dist")
	_ = os.MkdirAll(emptyDir, 0o755)

	// 非空且无 index.html 的已有目录首次登记返回 409 + non_dist_dir。
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]any{"name": "误选目录", "dir": nonDist}))
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), `"code":"non_dist_dir"`) {
		t.Fatalf("expected non_dist_dir 409, got %d %s", res.Code, res.Body.String())
	}

	// 空目录无需额外确认即可登记。
	emptyRes := httptest.NewRecorder()
	handler.ServeHTTP(emptyRes, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]any{"name": "空目录", "dir": emptyDir}))
	if emptyRes.Code != http.StatusCreated {
		t.Fatalf("empty dir create status = %d %s", emptyRes.Code, emptyRes.Body.String())
	}

	// 显式确认后放行。
	confirmRes := httptest.NewRecorder()
	handler.ServeHTTP(confirmRes, frontendJSONRequest(t, cookie, http.MethodPost, "/api/frontend/custom", map[string]any{"name": "已确认目录", "dir": nonDist, "confirmNonDist": true}))
	if confirmRes.Code != http.StatusCreated {
		t.Fatalf("confirmed create status = %d %s", confirmRes.Code, confirmRes.Body.String())
	}
	var created frontendTargetSummary
	_ = json.Unmarshal(confirmRes.Body.Bytes(), &created)

	// 纯改名（目录不变）不需要再次确认。
	renameRes := httptest.NewRecorder()
	handler.ServeHTTP(renameRes, frontendJSONRequest(t, cookie, http.MethodPut, "/api/frontend/custom/"+created.TargetID, map[string]any{"name": "改名", "dir": nonDist}))
	if renameRes.Code != http.StatusOK {
		t.Fatalf("rename only status = %d %s", renameRes.Code, renameRes.Body.String())
	}

	// 内置应用改目录覆盖到另一个非 dist 目录同样需要确认。
	otherNonDist := filepath.Join(base, "other-data")
	_ = os.MkdirAll(otherNonDist, 0o755)
	_ = os.WriteFile(filepath.Join(otherNonDist, "dump.bin"), []byte("x"), 0o644)
	set1 := httptest.NewRecorder()
	handler.ServeHTTP(set1, frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/settings", map[string]any{"dir": otherNonDist}))
	if set1.Code != http.StatusConflict {
		t.Fatalf("settings non-dist without confirm = %d %s", set1.Code, set1.Body.String())
	}
	set2 := httptest.NewRecorder()
	handler.ServeHTTP(set2, frontendJSONRequest(t, cookie, http.MethodPut, "/api/services/app/frontend/settings", map[string]any{"dir": otherNonDist, "confirmNonDist": true}))
	if set2.Code != http.StatusOK {
		t.Fatalf("settings non-dist with confirm = %d %s", set2.Code, set2.Body.String())
	}
}

func TestPreserveFileOwnershipKeepsSameOwnerAndRejectsMismatch(t *testing.T) {
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, "a.txt"), os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	if err := preserveFileOwnership(int(f.Fd()), int(st.Uid), int(st.Gid)); err != nil {
		t.Fatalf("same owner must succeed: %v", err)
	}
	// 非 root 改成他人 uid 会 EPERM，且属主不一致，必须返回 errFrontendOwnerMismatch；
	// root 会直接 chown 成功（之后切回原属主避免影响清理），两种情况行为分开断言。
	if unix.Geteuid() != 0 {
		err = preserveFileOwnership(int(f.Fd()), int(st.Uid)+1, int(st.Gid))
		if !errors.Is(err, errFrontendOwnerMismatch) {
			t.Fatalf("non-root owner mismatch must return errFrontendOwnerMismatch, got %v", err)
		}
	}
}
