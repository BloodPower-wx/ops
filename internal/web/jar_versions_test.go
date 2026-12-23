package web

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"jarops/internal/ops"
)

func TestJarHistoryAndLaunchVersionSurvivePanelRestart(t *testing.T) {
	dir := t.TempDir()
	appDir, script := filepath.Join(dir, "app"), filepath.Join(dir, "app.sh")
	if err := os.Mkdir(appDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, script, `#!/bin/bash
root="$2"
case "$3" in
  describe-launch) printf '%s\0' 1 java -jar app.jar ;;
  lock-path) printf 'run/app.lock\0' ;;
  status)
    if [[ -f "$root/pid" ]]; then printf '{"status":"running","pid":%s}' "$(cat "$root/pid")"
    else printf '{"status":"stopped","pid":null}'; fi ;;
  start)
    if [[ -f "$root/fail-start" ]]; then exit 1; fi
    if [[ ! -f "$root/pid" ]]; then cp "$root/next-pid" "$root/pid"; fi ;;
esac
`)
	startProcess := func() int {
		t.Helper()
		process := exec.Command("sleep", "120")
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = process.Process.Kill()
			_ = process.Wait()
		})
		return process.Process.Pid
	}
	initialPID := startProcess()
	writeFixture(t, filepath.Join(appDir, "next-pid"), strconv.Itoa(initialPID))
	dbPath := filepath.Join(dir, "ops.db")
	config, err := ops.LoadConfig(strings.NewReader("server:\n  password: correct horse\n  db_path: " + dbPath + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := ops.OpenRepository(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })
	if err := repo.CreateGroup(ops.GroupInput{ID: "group", Name: "Orders"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateService(ops.ServiceInput{ID: "app", GroupID: "group", Name: "Orders API", AppDir: appDir, Log: filepath.Join(appDir, "app.log")}); err != nil {
		t.Fatal(err)
	}
	openHandler := func() (http.Handler, *ops.Manager) {
		t.Helper()
		inventory, err := repo.Inventory()
		if err != nil {
			t.Fatal(err)
		}
		manager, err := ops.NewPersistentManager(inventory, &ops.ScriptRunner{BuiltinScript: script}, repo)
		if err != nil {
			t.Fatal(err)
		}
		return NewHandler(config, manager, repo), manager
	}
	handler, manager := openHandler()
	cookie := loginForStream(t, handler)
	upload := func(version string) (string, string, int64) {
		t.Helper()
		data := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: "+version+"\n\n")
		response := expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, "app.jar", "app.jar", data), 200)
		var result struct{ JobID string }
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.JobID == "" {
			t.Fatalf("upload job ID: %s (%v)", response.Body, err)
		}
		return result.JobID, fmt.Sprintf("%x", sha256.Sum256(data)), int64(len(data))
	}
	check := func(state, launched, disk string) {
		t.Helper()
		result := authenticatedRequest(t, handler, cookie, http.MethodGet, jarTestURL)
		var metadata struct {
			Activation       string
			Disk, LastLaunch struct{ SHA256 string }
		}
		if err := json.Unmarshal(result.Body.Bytes(), &metadata); result.Code != 200 || err != nil ||
			metadata.Activation != state || metadata.LastLaunch.SHA256 != launched || metadata.Disk.SHA256 != disk {
			t.Fatalf("want state %s, launched %s, disk %s: %d %s (%v)", state, launched, disk, result.Code, result.Body, err)
		}
	}
	start := func(want string) {
		t.Helper()
		job, err := manager.StartGroup("group", "start")
		if err != nil {
			t.Fatal(err)
		}
		for range 200 {
			current, _ := manager.Job(job.ID)
			if current.Status == "succeeded" || current.Status == "failed" {
				if current.Status != want {
					t.Fatalf("launch job: %+v", current)
				}
				data, _ := json.Marshal(current)
				if !strings.Contains(string(data), `"groupId":"group"`) || !strings.Contains(string(data), `"targetName":"Orders"`) {
					t.Fatalf("group job metadata: %s", data)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("launch job did not finish")
	}

	_, first, _ := upload("1.0")
	check("stopped", "", first)
	start("succeeded")
	check("current", first, first)
	uploadID, second, size := upload("2.0")
	check("pending", first, second)
	start("succeeded") // The script accepts an already-running process.
	check("pending", first, second)

	repo.Close()
	repo, err = ops.OpenRepository(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	handler, manager = openHandler()
	cookie = loginForStream(t, handler)
	check("pending", first, second)
	response := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/jobs/"+uploadID)
	var job struct {
		ID, Status, Action, TargetName string
		Steps                          []struct {
			Action string
			Jar    struct {
				Path, SHA256 string
				Size         int64
				Backup       bool
			}
		}
	}
	if err := json.Unmarshal(response.Body.Bytes(), &job); response.Code != 200 || err != nil ||
		job.ID != uploadID || job.Status != "succeeded" || job.Action != "upload-jar" || job.TargetName != "Orders API" ||
		len(job.Steps) != 1 || job.Steps[0].Action != "upload-jar" || job.Steps[0].Jar.Path != "app.jar" ||
		job.Steps[0].Jar.SHA256 != second || job.Steps[0].Jar.Size != size || !job.Steps[0].Jar.Backup {
		t.Fatalf("reopened upload job: %d %s (%v)", response.Code, response.Body, err)
	}
	writeFixture(t, filepath.Join(appDir, "fail-start"), "")
	writeFixture(t, filepath.Join(appDir, "pid"), strconv.Itoa(startProcess()))
	start("failed")
	check("unknown", first, second)
}
