package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileBrowserRejectsEscapeAndSymlink(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	if err := os.Symlink("/etc", filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	h := testHandlerWithPaths(t, script, filepath.Join(dir, "log"), "")
	cookie := loginForStream(t, h)
	for _, path := range []string{"/api/services/svc/files?path=../etc", "/api/services/svc/files?path=outside/passwd", "/api/services/svc/files?path=.env"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code == http.StatusOK {
			t.Fatalf("unsafe path %s returned %s", path, strings.TrimSpace(res.Body.String()))
		}
	}
}

func TestFileBrowserReadsRegisteredTextFile(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	if err := os.Mkdir(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "config", "application.yml"), "server:\n  port: 8080\n")
	h := testHandlerWithPaths(t, script, filepath.Join(dir, "log"), "")
	cookie := loginForStream(t, h)
	listing := httptest.NewRequest(http.MethodGet, "/api/services/svc/files?path=", nil)
	listing.AddCookie(cookie)
	listingRes := httptest.NewRecorder()
	h.ServeHTTP(listingRes, listing)
	if listingRes.Code != http.StatusOK || !strings.Contains(listingRes.Body.String(), `"name":"config"`) {
		t.Fatalf("listing = %d %s", listingRes.Code, listingRes.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/services/svc/files?path=config/application.yml", nil)
	req.AddCookie(cookie)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "8080") {
		t.Fatalf("read = %d %s", res.Code, res.Body.String())
	}
}

func TestConfigSaveRejectsChangedFile(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	if err := os.Mkdir(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config", "application.yml")
	writeFixture(t, path, "port: 8080\n")
	h := testHandlerWithPaths(t, script, filepath.Join(dir, "log"), "")
	cookie := loginForStream(t, h)
	req := httptest.NewRequest(http.MethodPut, "/api/services/svc/files?path=config/application.yml", strings.NewReader(`{"content":"port: 8081\n"}`))
	req.AddCookie(cookie)
	req.Header.Set("If-Match", "stale")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusPreconditionFailed {
		t.Fatalf("status = %d %s", res.Code, res.Body.String())
	}
	data, _ := os.ReadFile(path)
	if string(data) != "port: 8080\n" {
		t.Fatal("file was changed")
	}
}

func TestConfigSaveCreatesRecoverablePreviousVersion(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	if err := os.Mkdir(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config", "application.yml")
	writeFixture(t, path, "port: 8080\n")
	h := testHandlerWithPaths(t, script, filepath.Join(dir, "log"), "")
	cookie := loginForStream(t, h)
	sum := sha256.Sum256([]byte("port: 8080\n"))
	req := httptest.NewRequest(http.MethodPut, "/api/services/svc/files?path=config/application.yml", strings.NewReader(`{"content":"port: 8081\n"}`))
	req.AddCookie(cookie)
	req.Header.Set("If-Match", hex.EncodeToString(sum[:]))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", res.Code, res.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/services/svc/files/previous?path=config/application.yml", nil)
	req.AddCookie(cookie)
	res = httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "8080") {
		t.Fatalf("previous = %d %s", res.Code, res.Body.String())
	}
}

func TestValidateConfigRejectsMultipleXMLRoots(t *testing.T) {
	if err := validateConfig("config/logback.xml", []byte("<one/><two/>")); err == nil {
		t.Fatal("multiple roots accepted")
	}
}

func TestConfigSaveRejectsInvalidYAMLAndSymlink(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "app.sh")
	writeStatusScript(t, script, "stopped")
	if err := os.Mkdir(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "config", "application.yml")
	writeFixture(t, target, "port: 8080\n")
	if err := os.Symlink(target, filepath.Join(dir, "config", "linked.yml")); err != nil {
		t.Fatal(err)
	}
	h := testHandlerWithPaths(t, script, filepath.Join(dir, "log"), "")
	cookie := loginForStream(t, h)
	sum := sha256.Sum256([]byte("port: 8080\n"))
	version := hex.EncodeToString(sum[:])
	for _, tc := range []struct {
		path, body string
		want       int
	}{{"config/application.yml", `{"content":"x: [\n"}`, 422}, {"config/linked.yml", `{"content":"port: 8\n"}`, 400}} {
		req := httptest.NewRequest(http.MethodPut, "/api/services/svc/files?path="+tc.path, strings.NewReader(tc.body))
		req.AddCookie(cookie)
		req.Header.Set("If-Match", version)
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.want {
			t.Errorf("%s = %d %s", tc.path, res.Code, res.Body.String())
		}
	}
	data, _ := os.ReadFile(target)
	if string(data) != "port: 8080\n" {
		t.Fatal("original changed")
	}
}
