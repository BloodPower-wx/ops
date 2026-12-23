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

	"golang.org/x/sys/unix"
)

func TestJarRestoreJob(t *testing.T) {
	for _, tc := range []struct {
		name, fault  string
		eventLog     string
		failedStep   int
		installedOld bool
	}{
		{name: "success", eventLog: "stop\nstart\n", failedStep: -1, installedOld: true},
		{name: "already stopped", fault: "stopped", eventLog: "start\n", failedStep: -1, installedOld: true},
		{name: "tampered backup", fault: "tampered", failedStep: 0},
		{name: "stale confirmation", fault: "stale", failedStep: 0},
		{name: "stop fails", fault: "stop", eventLog: "stop\n", failedStep: 1},
		{name: "external lifecycle lock", fault: "lock", failedStep: 1},
		{name: "start fails", fault: "start", eventLog: "stop\nstart\n", failedStep: 3, installedOld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, cookie, appDir, dataDir := jarTestHandler(t)
			const relative = "lib/app.jar"
			original := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 1.0\n\n")
			newest := jarFixture(t, "META-INF/MANIFEST.MF", "Manifest-Version: 2.0\n\n")
			target := filepath.Join(appDir, relative)
			for _, data := range [][]byte{original, newest} {
				expectJarResponse(t, handler, jarUploadRequest(t, cookie, jarTestURL, relative, "app.jar", data), 200)
			}
			if err := os.Chmod(target, 0750); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, filepath.Join(dataDir, "builtin.sh"), `#!/bin/bash
root="$2"
case "$3" in
  describe-launch) printf '%s\0' 1 java -jar lib/app.jar ;;
  lock-path) printf 'run/app.lock\0' ;;
  status)
    if [[ -f "$root/stopped" ]]; then printf '{"status":"stopped","pid":null}'
    else printf '{"status":"running","pid":123}'; fi ;;
  stop) echo stop >> "$root/events"; [[ ! -f "$root/fail-stop" ]] && touch "$root/stopped" ;;
  start) echo start >> "$root/events"; cmp "$root/expected" "$root/lib/app.jar" &&
         [[ ! -f "$root/fail-start" ]] && rm "$root/stopped" ;;
esac
`)
			if err := os.WriteFile(filepath.Join(appDir, "expected"), original, 0600); err != nil {
				t.Fatal(err)
			}
			backupPath := filepath.Join(dataDir, "jar-backups", jarBackupKey(appDir, relative), "previous.jar")
			digest := fmt.Sprintf("%x", sha256.Sum256(original))
			metadata := authenticatedRequest(t, handler, cookie, http.MethodGet, jarTestURL)
			if metadata.Code != 200 || !strings.Contains(metadata.Body.String(), digest) {
				t.Fatalf("expected backup digest for confirmation: %d %s", metadata.Code, metadata.Body)
			}
			switch tc.fault {
			case "tampered":
				writeFixture(t, backupPath, strings.Repeat("X", len(original)))
			case "stale":
				digest = strings.Repeat("0", 64)
			case "stopped":
				writeFixture(t, filepath.Join(appDir, "stopped"), "")
			case "stop", "start":
				writeFixture(t, filepath.Join(appDir, "fail-"+tc.fault), "")
			case "lock":
				runDir := filepath.Join(appDir, "run")
				if err := os.MkdirAll(runDir, 0700); err != nil {
					t.Fatal(err)
				}
				lock, err := os.OpenFile(filepath.Join(runDir, "app.lock"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			result := authenticatedJSONRequest(t, handler, cookie, http.MethodPost, jarTestURL+"/restore", fmt.Sprintf(`{"path":%q,"sha256":%q}`, relative, digest))
			if result.Code != 202 {
				t.Fatalf("restore response: %d %s", result.Code, result.Body)
			}
			var submitted struct{ JobID string }
			if err := json.Unmarshal(result.Body.Bytes(), &submitted); err != nil || submitted.JobID == "" {
				t.Fatalf("restore job ID: %s (%v)", result.Body, err)
			}
			var job ops.Job
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				result := authenticatedRequest(t, handler, cookie, http.MethodGet, "/api/jobs/"+submitted.JobID)
				if result.Code != 200 {
					t.Fatalf("restore job: %d %s", result.Code, result.Body)
				}
				if err := json.Unmarshal(result.Body.Bytes(), &job); err != nil {
					t.Fatal(err)
				}
				if job.Status == "succeeded" || job.Status == "failed" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			wantStatus := "succeeded"
			if tc.failedStep >= 0 {
				wantStatus = "failed"
			}
			actions := []string{"verify-jar", "stop", "restore-jar", "start"}
			if job.Status != wantStatus || len(job.Steps) != len(actions) {
				t.Fatalf("unexpected job: %+v", job)
			}
			for i, step := range job.Steps {
				wantStep := "succeeded"
				if tc.failedStep == i {
					wantStep = "failed"
				} else if tc.failedStep >= 0 && tc.failedStep < i {
					wantStep = "skipped"
				}
				if step.Action != actions[i] || step.Status != wantStep {
					t.Fatalf("step %d: %+v", i, step)
				}
			}
			events, err := os.ReadFile(filepath.Join(appDir, "events"))
			if err != nil && !os.IsNotExist(err) || string(events) != tc.eventLog {
				t.Fatalf("lifecycle actions: %q (%v)", events, err)
			}
			wantInstalled, wantBackup := newest, original
			if tc.installedOld {
				wantInstalled, wantBackup = original, newest
			}
			installed, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(installed, wantInstalled) {
				t.Fatalf("incorrect installed bytes: %v", err)
			}
			backup, err := os.ReadFile(backupPath)
			if err != nil || tc.fault != "tampered" && !bytes.Equal(backup, wantBackup) {
				t.Fatalf("incorrect retained backup: %v", err)
			}
			stat, err := os.Stat(target)
			if err != nil || stat.Mode().Perm() != 0750 {
				t.Fatalf("incorrect installed permission: %v (%v)", stat, err)
			}
			assertNoJarTemps(t, filepath.Dir(target))
		})
	}
}
