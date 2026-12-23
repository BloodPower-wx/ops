package web

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jarops/internal/ops"

	"golang.org/x/sys/unix"
)

const jarTestURL = "/api/services/app/jar"

func jarFixture(t *testing.T, entry, content string) []byte {
	t.Helper()
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	part, err := archive.Create(entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, content); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func jarTestHandler(t *testing.T) (http.Handler, *ops.Manager, *http.Cookie, string, string) {
	t.Helper()
	root := t.TempDir()
	script := filepath.Join(root, "builtin.sh")
	writeFixture(t, script, `#!/bin/bash
case "$3" in
  describe-launch)
    [[ -f "$2/lib/app.jar" ]] && printf '%s\0' 1 java -jar lib/app.jar ;;
  lock-path) printf 'run/app.lock\0' ;;
  *) exit 1 ;;
esac
`)
	appDir := filepath.Join(root, "app")
	for _, dir := range []string{filepath.Join(appDir, "lib"), filepath.Join(root, "other"), filepath.Join(root, "third")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := ops.LoadConfig(strings.NewReader("server:\n  password: correct horse\n  db_path: " + filepath.Join(root, "inventory.db") + "\n  max_upload_bytes: 1048576\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Services = []ops.Service{
		{ID: "app", AppDir: appDir},
		{ID: "other", AppDir: filepath.Join(root, "other")},
		{ID: "third", AppDir: filepath.Join(root, "third")},
		{ID: "legacy", Script: script},
	}
	manager := ops.NewManager(cfg, &ops.ScriptRunner{BuiltinScript: script})
	handler := NewHandler(cfg, manager, nil)
	return handler, manager, loginForStream(t, handler), appDir, root
}

func jarUploadRequest(t *testing.T, cookie *http.Cookie, endpoint, path, filename string, files ...[]byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, data := range files {
		part, err := writer.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, endpoint+"?path="+url.QueryEscape(path), &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func expectJarResponse(t *testing.T, handler http.Handler, req *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", req.Method, req.URL, res.Code, status, res.Body.String())
	}
	return res
}

func TestJarUploadCreatesReplacesAndBacksUpPrevious(t *testing.T) {
	handler, _, cookie, appDir, dataDir := jarTestHandler(t)
	if response := authenticatedRequest(t, handler, cookie, http.MethodGet, jarTestURL); response.Code != 404 {
		t.Fatalf("missing JAR metadata: %d %s", response.Code, response.Body)
	}
	const relative = "lib/app.jar"
	fixtures := [][]byte{
		jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n\r\n"),
		jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 2.0\r\n\r\n"),
		jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 3.0\r\n\r\n"),
	}
	expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "", "app.jar", fixtures[0]), 400)
	path := filepath.Join(appDir, relative)
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(appDir+"\x00"+relative)))
	backupDir := filepath.Join(dataDir, "jar-backups", key)
	var original unix.Stat_t
	for i, data := range fixtures {
		target := relative
		if i > 0 {
			target = "" // Resolve the same path as the built-in launch script.
		}
		response := expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, target, "app.JAR", data), 200)
		var result struct {
			Path             string
			Size             int64
			SHA256           string
			Replaced, Backup bool
			RestartRequired  bool
			CanRestart       bool
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Path != relative || result.Size != int64(len(data)) || result.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) ||
			result.Replaced != (i > 0) || result.Backup != (i > 0) || !result.RestartRequired || result.CanRestart != (i > 0) {
			t.Fatalf("unexpected result: %s", response.Body)
		}
		installed, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(installed, data) {
			t.Fatalf("installed bytes: %v", err)
		}
		var stat unix.Stat_t
		if err := unix.Stat(path, &stat); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if stat.Mode&0777 != 0640 || stat.Uid != uint32(os.Geteuid()) || int(stat.Gid) != directoryGroup(t, filepath.Dir(path)) {
				t.Fatalf("new JAR ownership or mode: %+v", stat)
			}
			if err := os.Chmod(path, 0750); err != nil {
				t.Fatal(err)
			}
			original = stat
		} else {
			if stat.Mode&0777 != 0750 || stat.Uid != original.Uid || stat.Gid != original.Gid {
				t.Fatalf("replacement ownership or mode: %+v", stat)
			}
			previous, err := os.ReadFile(filepath.Join(backupDir, "previous.jar"))
			if err != nil || !bytes.Equal(previous, fixtures[i-1]) {
				t.Fatalf("previous JAR: %v", err)
			}
			metadata, err := os.ReadFile(filepath.Join(backupDir, "previous.json"))
			if err != nil || !strings.Contains(string(metadata), fmt.Sprintf("%x", sha256.Sum256(previous))) || !strings.Contains(string(metadata), relative) {
				t.Fatalf("backup metadata: %s (%v)", metadata, err)
			}
			for _, name := range []string{"previous.jar", "previous.json"} {
				info, err := os.Stat(filepath.Join(backupDir, name))
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("%s backup permissions: %v (%v)", name, info, err)
				}
			}
		}
		response = authenticatedRequest(t, handler, cookie, http.MethodGet, jarTestURL)
		if response.Code != 200 || !strings.Contains(response.Body.String(), relative) ||
			strings.Contains(response.Body.String(), `"backup":null`) != (i == 0) {
			t.Fatalf("metadata: %d %s", response.Code, response.Body)
		}
		assertNoJarTemps(t, filepath.Dir(path))
	}
}

func TestJarUploadProtectsActiveLaunchSelection(t *testing.T) {
	handler, _, cookie, appDir, _ := jarTestHandler(t)
	writeFixture(t, filepath.Join(appDir, "lib/app.jar"), "original")
	valid := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n")
	for _, path := range []string{"other.jar", "lib/other.jar"} {
		expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, path, "app.jar", valid), 409)
		if _, err := os.Stat(filepath.Join(appDir, path)); !os.IsNotExist(err) {
			t.Fatalf("alternative launch target created: %s (%v)", path, err)
		}
	}
	if err := os.Mkdir(filepath.Join(appDir, "artifacts"), 0700); err != nil {
		t.Fatal(err)
	}
	res := expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "artifacts/other.jar", "app.jar", valid), 200)
	var result jarUploadResult
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result.RestartRequired || result.CanRestart {
		t.Fatalf("unexpected restart result: %s (%v)", res.Body, err)
	}
}

func TestJarUploadRechecksLaunchSelectionDuringPublication(t *testing.T) {
	for _, change := range []string{"started", "lifecycle locked", "started without resolved JAR"} {
		t.Run(change, func(t *testing.T) {
			handler, manager, cookie, appDir, dataDir := jarTestHandler(t)
			writeFixture(t, filepath.Join(dataDir, "builtin.sh"), `#!/bin/bash
root="$2"
case "$3" in
  describe-launch) [[ ! -f "$root/unresolved" ]] && printf '%s\0' 1 java -jar lib/app.jar ;;
  lock-path) printf 'run/app.lock\0' ;;
  status)
    if [[ -f "$root/running" ]]; then printf '{"status":"running","pid":123}'
    else printf '{"status":"stopped","pid":null}'; fi ;;
esac
`)
			writeFixture(t, filepath.Join(appDir, "lib/app.jar"), "current")
			if change == "started without resolved JAR" {
				writeFixture(t, filepath.Join(appDir, "unresolved"), "")
			}
			valid := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n")
			const candidate = "lib/another.jar"
			req := jarUploadRequest(t, cookie, jarTestURL, candidate, "another.jar", valid)
			req.Body = &jarReadHook{ReadCloser: req.Body, beforeRead: func() {
				if change != "lifecycle locked" {
					writeFixture(t, filepath.Join(appDir, "running"), "")
					return
				}
				lockJarTestLifecycle(t, appDir)
			}}
			expectJarResponse(t, handler, req, http.StatusConflict)
			if _, err := os.Stat(filepath.Join(appDir, candidate)); !os.IsNotExist(err) {
				t.Fatalf("launch candidate was published: %v", err)
			}
			if len(manager.Jobs()) != 0 {
				t.Fatalf("blocked upload created an operation: %+v", manager.Jobs())
			}
			assertNoJarTemps(t, filepath.Join(appDir, "lib"))
		})
	}
}

func lockJarTestLifecycle(t *testing.T, appDir string) func() {
	t.Helper()
	dir := filepath.Join(appDir, "run")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "app.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return func() { lock.Close() }
}

func TestJarZipDirectoryAcceptsZip64AndBoundsItsRecordCount(t *testing.T) {
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for i := range 1 << 16 {
		if _, err := writer.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%05d", i), Method: zip.Store}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	payload := data.Bytes()
	if err := checkJarDirectory(t.Context(), bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("valid ZIP64 directory: %v", err)
	}
	end := bytes.LastIndex(payload, []byte("PK\x06\x06"))
	if end < 0 {
		t.Fatal("missing ZIP64 end record")
	}
	binary.LittleEndian.PutUint64(payload[end+32:], maxJarEntries+1)
	if err := checkJarDirectory(t.Context(), bytes.NewReader(payload), int64(len(payload))); !errors.Is(err, errJarZipBudget) {
		t.Fatalf("unbounded ZIP64 record count: %v", err)
	}
}

func directoryGroup(t *testing.T, path string) int {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return int(stat.Gid)
}

func assertNoJarTemps(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".jarops-upload-*.tmp"))
	if err != nil || len(matches) > 0 {
		t.Fatalf("upload residue: %v (%v)", matches, err)
	}
}

func TestJarUploadRejectsInvalidRequestsWithoutChangingTarget(t *testing.T) {
	handler, manager, cookie, appDir, _ := jarTestHandler(t)
	valid := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n")
	target := filepath.Join(appDir, "lib/app.jar")
	writeFixture(t, target, "keep me")
	if err := os.Symlink(target, filepath.Join(appDir, "symlink.jar")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(target), filepath.Join(appDir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(appDir, "hard1.jar")
	writeFixture(t, linked, "linked")
	if err := os.Link(linked, filepath.Join(appDir, "hard2.jar")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(appDir, "directory.jar"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(appDir, "pipe.jar"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../x.jar", "/etc/x.jar", ".env-local/x.jar", "lib/./app.jar", "lib//app.jar",
		"linkdir/app.jar", "missing/app.jar", "symlink.jar", "hard1.jar", "directory.jar", "pipe.jar", "app.zip"} {
		t.Run(path, func(t *testing.T) {
			expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, path, "app.jar", valid), 400)
		})
	}
	for _, tc := range []struct {
		name, endpoint, filename string
		chunked                  bool
		data                     [][]byte
		status                   int
	}{
		{"missing service", "/api/services/nope/jar", "app.jar", false, [][]byte{valid}, 404},
		{"script managed", "/api/services/legacy/jar", "app.jar", false, [][]byte{valid}, 409},
		{"wrong extension", jarTestURL, "app.zip", false, [][]byte{valid}, 400},
		{"not zip", jarTestURL, "app.jar", false, [][]byte{[]byte("not a zip")}, 422},
		{"no manifest", jarTestURL, "app.jar", false, [][]byte{jarFixture(t, "main.class", "content")}, 422},
		{"exact limit", jarTestURL, "app.jar", true, [][]byte{make([]byte, 1<<20+1)}, 413},
		{"request limit", jarTestURL, "app.jar", false, [][]byte{make([]byte, 2<<20+1)}, 413},
		{"multiple files", jarTestURL, "app.jar", false, [][]byte{valid, valid}, 400},
		{"no file", jarTestURL, "app.jar", false, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := jarUploadRequest(t, cookie, tc.endpoint, "lib/app.jar", tc.filename, tc.data...)
			if tc.chunked {
				req.ContentLength = -1
			}
			expectJarResponse(t, handler, req, tc.status)
		})
	}
	expectJarResponse(t, handler, jarUploadRequest(t, nil, jarTestURL, "lib/app.jar", "app.jar", valid), 401)
	crossOrigin := jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", valid)
	crossOrigin.Header.Set("Origin", "https://example.net")
	expectJarResponse(t, handler, crossOrigin, 403)
	wrongMediaType := jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", valid)
	wrongMediaType.Header.Set("Content-Type", strings.Replace(wrongMediaType.Header.Get("Content-Type"), "form-data", "mixed", 1))
	expectJarResponse(t, handler, wrongMediaType, 400)
	if err := manager.WithReservedService("app", func(ops.Service) error {
		expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", valid), 409)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(target)
	if err != nil || string(kept) != "keep me" {
		t.Fatalf("original was changed: %q (%v)", kept, err)
	}
	assertNoJarTemps(t, filepath.Dir(target))
}

func TestJarUploadRejectsChangedTargetAndBackupFailure(t *testing.T) {
	handler, _, cookie, appDir, dataDir := jarTestHandler(t)
	valid := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n")
	target := filepath.Join(appDir, "lib/app.jar")
	writeFixture(t, target, "original")
	req := jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", valid)
	req.Body = &jarReadHook{ReadCloser: req.Body, beforeRead: func() {
		other := filepath.Join(appDir, "external.jar")
		writeFixture(t, other, "external")
		if err := os.Rename(other, target); err != nil {
			t.Fatal(err)
		}
	}}
	expectJarResponse(t, handler, req, 412)
	if err := os.Mkdir(filepath.Join(dataDir, "jar-backups"), 0755); err != nil {
		t.Fatal(err)
	}
	expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", valid), 500)
	kept, err := os.ReadFile(target)
	if err != nil || string(kept) != "external" {
		t.Fatalf("original was changed: %q (%v)", kept, err)
	}
	assertNoJarTemps(t, filepath.Dir(target))
}

func TestJarUploadLimitsConcurrentTransfersAndReleasesOnCancel(t *testing.T) {
	handler, _, cookie, appDir, dataDir := jarTestHandler(t)
	valid := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\r\n")
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	transfers := make([]<-chan int, 0, 2)
	cancels := make([]context.CancelFunc, 0, 2)
	for _, id := range []string{"app", "other"} {
		entered := make(chan struct{})
		done := make(chan int, 1)
		req := jarUploadRequest(t, cookie, "/api/services/"+id+"/jar", "new.jar", "app.jar", valid)
		ctx, cancel := context.WithCancel(req.Context())
		defer cancel()
		cancels = append(cancels, cancel)
		req = req.WithContext(ctx)
		req.Body = &jarReadHook{ReadCloser: req.Body, beforeRead: func() {
			close(entered)
			<-release
		}}
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			done <- response.Code
		}()
		select {
		case <-entered:
		case status := <-done:
			t.Fatalf("transfer failed before streaming: %d", status)
		case <-time.After(5 * time.Second):
			t.Fatal("transfer did not start")
		}
		transfers = append(transfers, done)
	}
	const third = "/api/services/third/jar"
	expectJarResponse(t, handler, jarUploadRequest(t, cookie, third, "new.jar", "app.jar", valid), 409)
	action := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, "/api/services/app/actions", `{"action":"restart"}`)
	if action.Code != 409 {
		t.Fatalf("lifecycle action was accepted during upload: %d %s", action.Code, action.Body)
	}
	for _, cancel := range cancels {
		cancel()
	}
	unblock()
	for _, done := range transfers {
		select {
		case code := <-done:
			if code == 200 {
				t.Fatal("canceled upload was installed")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("canceled upload did not release its reservation")
		}
	}
	for _, dir := range []string{appDir, filepath.Join(dataDir, "other")} {
		if _, err := os.Stat(filepath.Join(dir, "new.jar")); !os.IsNotExist(err) {
			t.Fatalf("canceled upload left a JAR: %v", err)
		}
		assertNoJarTemps(t, dir)
	}
	expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "new.jar", "app.jar", valid), 200)
	expectJarResponse(t, handler, jarUploadRequest(t, cookie, third, "new.jar", "app.jar", valid), 200)
}

type jarReadHook struct {
	io.ReadCloser
	beforeRead func()
}

func (r *jarReadHook) Read(p []byte) (int, error) {
	if r.beforeRead != nil {
		f := r.beforeRead
		r.beforeRead = nil
		f()
	}
	return r.ReadCloser.Read(p)
}
