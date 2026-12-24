package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jarops/internal/ops"
)

func installJarHistoryScript(t *testing.T, appDir, dataDir string) {
	t.Helper()
	builtin := filepath.Join(dataDir, "builtin.sh")
	writeFixture(t, builtin, `#!/bin/bash
root="$2"
case "$3" in
  describe-launch) printf '%s\0' 1 java -jar lib/app.jar ;;
  lock-path) printf 'run/app.lock\0' ;;
  status)
    if [[ -f "$root/stopped" ]]; then printf '{"status":"stopped","pid":null}'
    else printf '{"status":"running","pid":123}'; fi ;;
  stop) [[ ! -f "$root/stopped" ]] && touch "$root/stopped" ;;
  start) rm -f "$root/stopped" ;;
esac
`)
}

func waitJarHistoryJob(t *testing.T, handler http.Handler, cookie *http.Cookie, jobID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/jobs/"+jobID)
		if res.Code != http.StatusOK {
			t.Fatalf("job fetch: %d %s", res.Code, res.Body)
		}
		var job ops.Job
		if err := json.Unmarshal(res.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if job.Status == "succeeded" || job.Status == "failed" {
			if job.Status != "succeeded" {
				t.Fatalf("job failed: %+v", job)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job timed out")
}

func fetchJarHistory(t *testing.T, handler http.Handler, cookie *http.Cookie, url string) ([]jarBackupRecord, string) {
	t.Helper()
	res := authenticatedRequest(t, handler, cookie, http.MethodGet, url)
	if res.Code != http.StatusOK {
		t.Fatalf("list backups: %d %s", res.Code, res.Body)
	}
	var body struct {
		Path    string
		Backups []jarBackupRecord
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Backups, body.Path
}

func TestJarHistoryRetainsAndRestoresSpecificVersion(t *testing.T) {
	handler, _, cookie, appDir, dataDir := jarTestHandler(t)
	installJarHistoryScript(t, appDir, dataDir)
	const relative = "lib/app.jar"
	v1 := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\n\n")
	v2 := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 2.0\n\n")
	v3 := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 3.0\n\n")
	for _, data := range [][]byte{v1, v2, v3} {
		expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, relative, "app.jar", data), 200)
	}

	// Latest backup pointer stays compatible and history lists both replaced JARs newest first.
	legacyLatest, err := os.ReadFile(filepath.Join(dataDir, "jar-backups", jarBackupKey(appDir, relative), jarBackupName))
	if err != nil || !bytes.Equal(legacyLatest, v2) {
		t.Fatalf("latest previous.jar should be v2: %v", err)
	}
	backups, listedPath := fetchJarHistory(t, handler, cookie, jarTestURL+"/backups")
	if listedPath != relative || len(backups) != 2 {
		t.Fatalf("expected path %s with 2 backups, got %q (%d)", relative, listedPath, len(backups))
	}
	if backups[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256(v2)) ||
		backups[1].SHA256 != fmt.Sprintf("%x", sha256.Sum256(v1)) {
		t.Fatalf("unexpected backup order: %+v", backups)
	}
	if !strings.HasPrefix(backups[0].Name, "app.jar") || strings.HasSuffix(backups[0].Name, ".jar") {
		t.Fatalf("expected cnt-auth-api.jarYYYYMMDDHHMMSS-style name, got %q", backups[0].Name)
	}
	if !validJarBackupVersionID(backups[0].ID) || !validJarBackupVersionID(backups[1].ID) || backups[0].ID == backups[1].ID {
		t.Fatalf("expected distinct versioned ids: %+v", backups)
	}

	// Restore the OLDER backup (v1) by its version id, not just the latest.
	payload, _ := json.Marshal(map[string]string{"path": relative, "sha256": backups[1].SHA256, "id": backups[1].ID})
	res := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, jarTestURL+"/restore", string(payload))
	if res.Code != 202 {
		t.Fatalf("restore older: %d %s", res.Code, res.Body)
	}
	var submitted struct{ JobID string }
	if err := json.Unmarshal(res.Body.Bytes(), &submitted); err != nil {
		t.Fatal(err)
	}
	waitJarHistoryJob(t, handler, cookie, submitted.JobID)

	installed, err := os.ReadFile(filepath.Join(appDir, relative))
	if err != nil || !bytes.Equal(installed, v1) {
		t.Fatalf("restored disk jar mismatch: %v", err)
	}
	after, _ := fetchJarHistory(t, handler, cookie, jarTestURL+"/backups")
	if len(after) != 3 {
		t.Fatalf("expected displaced v3 to join history (3 backups), got %d", len(after))
	}
	seen := map[string]bool{}
	for _, record := range after {
		seen[record.SHA256] = true
	}
	for _, data := range [][]byte{v1, v2, v3} {
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		if !seen[digest] {
			t.Fatalf("history missing version digest %s: %+v", digest, after)
		}
	}

	// Validation and permissions.
	badID := `{"path":"lib/app.jar","sha256":"` + fmt.Sprintf("%x", sha256.Sum256(v1)) + `","id":"../escape"}`
	if res := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, jarTestURL+"/restore", badID); res.Code != 400 {
		t.Fatalf("bad id status = %d", res.Code)
	}
	if res := authenticatedRequest(t, handler, nil, http.MethodGet, jarTestURL+"/backups"); res.Code != 401 {
		t.Fatalf("unauthenticated backups status = %d", res.Code)
	}
	if res := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/services/legacy/jar/backups"); res.Code != 409 {
		t.Fatalf("script managed backups status = %d", res.Code)
	}
}

func TestJarHistoryBoundsRetainedVersions(t *testing.T) {
	handler, _, cookie, _, _ := jarTestHandler(t)
	digests := make([]string, 0, maxJarBackupVersions+2)
	for i := 0; i < maxJarBackupVersions+2; i++ {
		data := jarFixture(t, "META-INF/MANIFEST.MF", fmt.Sprintf("Manifest-Version: %d\n\n", i+1))
		digests = append(digests, fmt.Sprintf("%x", sha256.Sum256(data)))
		expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "lib/app.jar", "app.jar", data), 200)
	}
	backups, _ := fetchJarHistory(t, handler, cookie, jarTestURL+"/backups")
	if len(backups) != maxJarBackupVersions {
		t.Fatalf("expected %d retained versions, got %d", maxJarBackupVersions, len(backups))
	}
	// The newest uploaded file is the current disk JAR, so the 22 backups are versions 1..21
	// displaced across 21 replacements (first fixture was v1, last replacement displaced v21).
	seen := map[string]bool{}
	for _, record := range backups {
		seen[record.SHA256] = true
	}
	if seen[digests[0]] {
		t.Fatalf("oldest backup should have been pruned")
	}
	if !seen[digests[maxJarBackupVersions]] {
		t.Fatalf("latest displaced version must be retained")
	}
}

func TestJarHistorySkipsCorruptVersionMetadata(t *testing.T) {
	handler, _, cookie, appDir, dataDir := jarTestHandler(t)
	installJarHistoryScript(t, appDir, dataDir)
	const relative = "lib/app.jar"
	for i := 1; i <= 3; i++ {
		data := jarFixture(t, "META-INF/MANIFEST.MF", fmt.Sprintf("Manifest-Version: %d\n\n", i))
		expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, relative, "app.jar", data), 200)
	}
	backups, _ := fetchJarHistory(t, handler, cookie, jarTestURL+"/backups")
	if len(backups) != 2 {
		t.Fatalf("expected 2 backups before corruption, got %d", len(backups))
	}
	// 破坏其中一个历史版本的 previous.json，后续上传与正常版本还原都不应被阻塞。
	corruptMeta := filepath.Join(dataDir, "jar-backups", jarBackupKey(appDir, relative), jarBackupDirName, backups[1].ID, jarBackupMetadata)
	if err := os.WriteFile(corruptMeta, []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	nextJar := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 4\n\n")
	expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, relative, "app.jar", nextJar), 200)

	after, _ := fetchJarHistory(t, handler, cookie, jarTestURL+"/backups")
	if len(after) != 2 {
		t.Fatalf("expected 2 valid backups after skipping corrupt one, got %d", len(after))
	}
	// 还原剩余的正常历史版本。
	valid := after[len(after)-1]
	payload, _ := json.Marshal(map[string]string{"path": relative, "sha256": valid.SHA256, "id": valid.ID})
	res := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, jarTestURL+"/restore", string(payload))
	if res.Code != 202 {
		t.Fatalf("restore valid backup after corruption: %d %s", res.Code, res.Body)
	}
}

func TestJarBackupsReportsProblemWhenLaunchJarUnresolved(t *testing.T) {
	handler, _, cookie, _, dataDir := jarTestHandler(t)
	installJarHistoryScript(t, "", dataDir)
	// 让 describe-launch 直接失败，模拟 APP_JAR 配置异常导致无法确认启动路径。
	builtin := filepath.Join(dataDir, "builtin.sh")
	writeFixture(t, builtin, `#!/bin/bash
case "$3" in
  describe-launch) exit 1 ;;
  lock-path) printf 'run/app.lock\0' ;;
  status) printf '{"status":"stopped","pid":null}' ;;
esac
`)
	res := authenticatedRequest(t, handler, cookie, http.MethodGet, jarTestURL+"/backups")
	if res.Code != http.StatusOK {
		t.Fatalf("backups status = %d %s", res.Code, res.Body)
	}
	var body struct {
		Problem string            `json:"problem"`
		Backups []jarBackupRecord `json:"backups"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Problem == "" || len(body.Backups) != 0 {
		t.Fatalf("expected problem hint with empty backups, got %+v", body)
	}
}
