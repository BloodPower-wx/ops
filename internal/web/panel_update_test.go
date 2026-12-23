package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jarops/internal/ops"
)

func fakePanelELF(goarch string, fill byte) []byte {
	machine := uint16(62)
	if goarch == "arm64" {
		machine = 183
	}
	data := make([]byte, 4096)
	copy(data, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0})
	binary.LittleEndian.PutUint16(data[16:], 2)
	binary.LittleEndian.PutUint16(data[18:], machine)
	for index := 64; index < len(data); index++ {
		data[index] = fill
	}
	return data
}

func panelPackageBytes(t *testing.T, entries map[string][]byte, order ...string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(archive)
	for _, name := range order {
		data := entries[name]
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func releasePackage(t *testing.T, binary []byte) []byte {
	t.Helper()
	return panelPackageBytes(t, map[string][]byte{
		"jar-ops-linux-amd64/config.example.yaml": []byte("server: {}\n"),
		"jar-ops-linux-amd64/ops.sh":              []byte("#!/usr/bin/env bash\n"),
		"jar-ops-linux-amd64/jar-ops":             binary,
	}, "jar-ops-linux-amd64/config.example.yaml", "jar-ops-linux-amd64/ops.sh", "jar-ops-linux-amd64/jar-ops")
}

func testPanelUpdater(t *testing.T) (*panelUpdater, string, []byte) {
	t.Helper()
	dir := t.TempDir()
	old := fakePanelELF("amd64", 1)
	binary := filepath.Join(dir, "jar-ops")
	if err := os.WriteFile(binary, old, 0755); err != nil {
		t.Fatal(err)
	}
	u := &panelUpdater{
		goos:           "linux",
		goarch:         "amd64",
		dir:            dir,
		binary:         binary,
		previous:       filepath.Join(dir, "jar-ops.previous"),
		opsScript:      filepath.Join(dir, "ops.sh"),
		pidFile:        filepath.Join(dir, "jar-ops.pid"),
		selfPID:        os.Getpid(),
		maxUploadBytes: ops.DefaultMaxUploadBytes,
	}
	return u, dir, old
}

func TestPanelUpdateInstallsBinaryAndKeepsBackup(t *testing.T) {
	u, dir, old := testPanelUpdater(t)
	newest := fakePanelELF("amd64", 2)
	staged, err := u.stagePackage(bytes.NewReader(releasePackage(t, newest)))
	if err != nil {
		t.Fatal(err)
	}
	result, err := u.commitStaged(staged)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Installed || !result.PreviousSaved || !result.RestartRequired || result.CanRestart {
		t.Fatalf("unexpected result: %+v", result)
	}
	if want := fmt.Sprintf("%x", sha256.Sum256(newest)); result.SHA256 != want || result.Size != int64(len(newest)) {
		t.Fatalf("result digest = %s size = %d", result.SHA256, result.Size)
	}
	installed, err := os.ReadFile(u.binary)
	if err != nil || !bytes.Equal(installed, newest) {
		t.Fatalf("installed binary mismatch: %v", err)
	}
	previous, err := os.ReadFile(u.previous)
	if err != nil || !bytes.Equal(previous, old) {
		t.Fatalf("previous binary mismatch: %v", err)
	}
	info, err := os.Stat(u.binary)
	if err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("installed binary is not executable: %v %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".jarops-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
}

func TestPanelUpdateRejectsWrongArchAndBrokenPackages(t *testing.T) {
	u, _, old := testPanelUpdater(t)
	cases := []struct {
		name    string
		pkg     []byte
		message string
	}{
		{name: "wrong arch", pkg: releasePackage(t, fakePanelELF("arm64", 2)), message: "linux/amd64"},
		{name: "not gzip", pkg: []byte("not a package"), message: "tar.gz"},
		{name: "missing binary", pkg: panelPackageBytes(t, map[string][]byte{
			"jar-ops-linux-amd64/ops.sh": []byte("#!/usr/bin/env bash\n"),
		}, "jar-ops-linux-amd64/ops.sh"), message: "没有找到 jar-ops"},
		{name: "not elf", pkg: releasePackage(t, []byte("#!/bin/sh\necho hi\n")), message: "Linux 程序"},
		{name: "duplicate binary", pkg: panelPackageBytes(t, map[string][]byte{
			"a/jar-ops": fakePanelELF("amd64", 2),
			"b/jar-ops": fakePanelELF("amd64", 3),
		}, "a/jar-ops", "b/jar-ops"), message: "多个 jar-ops"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			staged, err := u.stagePackage(bytes.NewReader(tc.pkg))
			if staged != nil {
				staged.discard()
			}
			var failure panelUpdateError
			if !errors.As(err, &failure) || failure.status != http.StatusBadRequest || !strings.Contains(failure.message, tc.message) {
				t.Fatalf("err = %v, want 400 containing %q", err, tc.message)
			}
			installed, readErr := os.ReadFile(u.binary)
			if readErr != nil || !bytes.Equal(installed, old) {
				t.Fatal("rejected package changed the installed binary")
			}
			if _, statErr := os.Stat(u.previous); !os.IsNotExist(statErr) {
				t.Fatalf("rejected package created a backup: %v", statErr)
			}
		})
	}
}

func TestPanelRollbackRestoresPreviousAndSwapsBackup(t *testing.T) {
	u, _, old := testPanelUpdater(t)
	newest := fakePanelELF("amd64", 2)
	staged, err := u.stagePackage(bytes.NewReader(releasePackage(t, newest)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.commitStaged(staged); err != nil {
		t.Fatal(err)
	}
	previous, err := u.stagePrevious()
	if err != nil {
		t.Fatal(err)
	}
	result, err := u.commitStaged(previous)
	if err != nil || !result.Installed {
		t.Fatalf("rollback result: %+v %v", result, err)
	}
	installed, _ := os.ReadFile(u.binary)
	if !bytes.Equal(installed, old) {
		t.Fatal("rollback did not restore the previous binary")
	}
	backup, _ := os.ReadFile(u.previous)
	if !bytes.Equal(backup, newest) {
		t.Fatal("rollback did not keep the replaced binary as previous")
	}
	if _, err := os.Stat(u.previous); err != nil {
		t.Fatal(err)
	}
	// 再恢复一次应回到刚替换的版本，形成可往返的交换。
	previous, err = u.stagePrevious()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.commitStaged(previous); err != nil {
		t.Fatal(err)
	}
	installed, _ = os.ReadFile(u.binary)
	if !bytes.Equal(installed, newest) {
		t.Fatal("second rollback did not restore the newer binary")
	}
}

func TestPanelRollbackWithoutBackup(t *testing.T) {
	u, _, _ := testPanelUpdater(t)
	_, err := u.stagePrevious()
	var failure panelUpdateError
	if !errors.As(err, &failure) || failure.status != http.StatusConflict {
		t.Fatalf("err = %v, want 409", err)
	}
	if failure := panelUpdateFailure(err); failure.status != http.StatusConflict {
		t.Fatalf("failure = %+v", failure)
	}
}

func panelUpdateTestHandler(t *testing.T) (http.Handler, *panelUpdater) {
	t.Helper()
	config, err := ops.LoadConfig(strings.NewReader("server:\n  password: 'correct horse'\n  db_path: ./data/jar-ops.db\n"))
	if err != nil {
		t.Fatal(err)
	}
	u, _, _ := testPanelUpdater(t)
	_, handler := buildHandler(config, nil, nil, nil, u)
	return handler, u
}

func panelUpdateMultipartRequest(t *testing.T, cookie *http.Cookie, filename string, data []byte) *http.Request {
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
	request := httptest.NewRequest(http.MethodPost, "/api/panel/update", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if cookie != nil {
		request.AddCookie(cookie)
	}
	return request
}

func TestPanelUpdateEndpointsRequireSessionAndInstall(t *testing.T) {
	handler, u := panelUpdateTestHandler(t)
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/panel/update", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated info status = %d", unauthorized.Code)
	}
	cookie := loginForStream(t, handler)

	infoResponse := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/panel/update")
	if infoResponse.Code != http.StatusOK {
		t.Fatalf("info status = %d %s", infoResponse.Code, infoResponse.Body)
	}
	var info panelUpdateInfo
	if err := json.Unmarshal(infoResponse.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Supported || !info.Writable || info.CanRestart || info.HasPrevious || info.Arch != "amd64" || info.InstallDir != u.dir {
		t.Fatalf("unexpected info: %+v", info)
	}
	if !strings.Contains(info.RestartHint, "ops.sh") {
		t.Fatalf("restart hint = %q", info.RestartHint)
	}

	newest := fakePanelELF("amd64", 2)
	packageData := releasePackage(t, newest)
	upload := panelUpdateMultipartRequest(t, cookie, "jar-ops-linux-amd64.tar.gz", packageData)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, upload)
	if response.Code != http.StatusOK {
		t.Fatalf("upload status = %d %s", response.Code, response.Body)
	}
	var result panelUpdateResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Installed || !result.PreviousSaved || result.CanRestart || !strings.Contains(result.RestartHint, "ops.sh") {
		t.Fatalf("unexpected upload result: %+v", result)
	}
	installed, _ := os.ReadFile(u.binary)
	if !bytes.Equal(installed, newest) {
		t.Fatal("upload did not install the new binary")
	}

	infoResponse = authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/panel/update")
	if err := json.Unmarshal(infoResponse.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.HasPrevious || info.PreviousSize != int64(len(fakePanelELF("amd64", 1))) {
		t.Fatalf("info after update: %+v", info)
	}

	rollback := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/panel/update/rollback")
	if rollback.Code != http.StatusOK {
		t.Fatalf("rollback status = %d %s", rollback.Code, rollback.Body)
	}
	installed, _ = os.ReadFile(u.binary)
	if !bytes.Equal(installed, fakePanelELF("amd64", 1)) {
		t.Fatal("rollback endpoint did not restore the previous binary")
	}

	wrongName := panelUpdateMultipartRequest(t, cookie, "jar-ops-linux-amd64.zip", packageData)
	wrongNameResponse := httptest.NewRecorder()
	handler.ServeHTTP(wrongNameResponse, wrongName)
	if wrongNameResponse.Code != http.StatusBadRequest {
		t.Fatalf("zip upload status = %d %s", wrongNameResponse.Code, wrongNameResponse.Body)
	}
	wrongCookie := panelUpdateMultipartRequest(t, nil, "jar-ops-linux-amd64.tar.gz", packageData)
	wrongResponse := httptest.NewRecorder()
	handler.ServeHTTP(wrongResponse, wrongCookie)
	if wrongResponse.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated upload status = %d", wrongResponse.Code)
	}
}

func TestPanelUpdateRestartUsesOpsScriptWhenManaged(t *testing.T) {
	handler, u := panelUpdateTestHandler(t)
	cookie := loginForStream(t, handler)
	unmanaged := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/panel/update/restart")
	if unmanaged.Code != http.StatusConflict {
		t.Fatalf("unmanaged restart status = %d %s", unmanaged.Code, unmanaged.Body)
	}
	if err := os.WriteFile(u.opsScript, []byte("#!/usr/bin/env bash\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.pidFile, []byte(fmt.Sprintf("%d 1 test\n", os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{}, 1)
	u.restartHook = func() error { restarted <- struct{}{}; return nil }
	response := authenticatedRequest(t, handler, cookie, http.MethodPost, "/api/panel/update/restart")
	if response.Code != http.StatusAccepted {
		t.Fatalf("managed restart status = %d %s", response.Code, response.Body)
	}
	select {
	case <-restarted:
	default:
		t.Fatal("restart hook was not called")
	}
	info := u.info()
	if !info.CanRestart || info.RestartHint != "" {
		t.Fatalf("managed info: %+v", info)
	}
}

func TestPanelUpdateUnsupportedPlatformRejectsUpload(t *testing.T) {
	u, _, _ := testPanelUpdater(t)
	u.goos = "darwin"
	handler, _ := func() (http.Handler, *panelUpdater) {
		config, err := ops.LoadConfig(strings.NewReader("server:\n  password: 'correct horse'\n  db_path: ./data/jar-ops.db\n"))
		if err != nil {
			t.Fatal(err)
		}
		_, h := buildHandler(config, nil, nil, nil, u)
		return h, u
	}()
	cookie := loginForStream(t, handler)
	infoResponse := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/panel/update")
	var info panelUpdateInfo
	if err := json.Unmarshal(infoResponse.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.Supported || info.Reason == "" {
		t.Fatalf("unexpected unsupported info: %+v", info)
	}
	request := panelUpdateMultipartRequest(t, cookie, "jar-ops-linux-amd64.tar.gz", releasePackage(t, fakePanelELF("amd64", 2)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("unsupported upload status = %d %s", response.Code, response.Body)
	}
}
