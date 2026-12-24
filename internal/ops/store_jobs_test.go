package ops

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJobHistorySurvivesRepositoryReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")
	repo, err := OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	job := Job{ID: "saved", Status: "succeeded", CreatedAt: time.Now().UTC(), Steps: []Step{{ServiceID: "svc", Action: "start", Status: "succeeded", Output: "ready"}}}
	if err := repo.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	repo.Close()
	repo, err = OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	manager, err := NewPersistentManager(Config{}, nil, repo)
	if err != nil {
		t.Fatal(err)
	}
	restored, ok := manager.Job("saved")
	if !ok || restored.Steps[0].Output != "ready" {
		t.Fatalf("restored = %#v", restored)
	}
}

func TestJarUploadRecordsCommittedWarning(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	inventory := Config{Services: []Service{{ID: "svc"}}}
	manager, err := NewPersistentManager(inventory, nil, repo)
	if err != nil {
		t.Fatal(err)
	}
	warning := errors.New("JAR 已替换，但目录同步未确认")
	change := JarChange{Path: "lib/app.jar", SHA256: "candidate-digest", Size: 371, Backup: true}
	job, err := manager.WithJarUpload("svc", func(_ Service, record func(JarChange) error) (bool, error) {
		if err := record(change); err != nil {
			return false, err
		}
		return true, warning
	})
	if err != nil || job.ID == "" || job.Status != "succeeded" || job.Warning != warning.Error() {
		t.Fatalf("upload completion: %+v (%v)", job, err)
	}
	manager, err = NewPersistentManager(inventory, nil, repo)
	if err != nil {
		t.Fatal(err)
	}
	reopened, ok := manager.Job(job.ID)
	if !ok || reopened.Warning != warning.Error() || len(reopened.Steps) != 1 || reopened.Steps[0].Jar == nil || *reopened.Steps[0].Jar != change {
		t.Fatalf("stored upload completion: %+v", reopened)
	}
}

func TestPersistentManagerRecoversInterruptedJobs(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	if err := repo.SaveJob(Job{ID: "interrupted", Status: "running", CreatedAt: time.Now(), Steps: []Step{{Status: "running", Output: "starting"}, {Status: "pending"}}}); err != nil {
		t.Fatal(err)
	}
	manager, err := NewPersistentManager(Config{}, nil, repo)
	if err != nil {
		t.Fatal(err)
	}
	job, _ := manager.Job("interrupted")
	if job.Status != "failed" || job.Error == "" || job.FinishedAt == nil || job.Steps[0].Status != "failed" || job.Steps[1].Status != "skipped" {
		t.Fatalf("job = %#v", job)
	}
	if job.Steps[0].Output != "starting" {
		t.Fatal("lost output")
	}
	saved, err := repo.LoadJobs()
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved jobs = %v, err = %v", saved, err)
	}
	data, err := json.Marshal(saved[0])
	if err != nil || !strings.Contains(string(data), `"resultUnconfirmed":true`) {
		t.Fatalf("saved interrupted job = %s, err = %v", data, err)
	}
}

func TestJobHistoryRetainsActiveJobsAndFiftyCompleted(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	for index := 0; index < 55; index++ {
		if err := repo.SaveJob(Job{ID: time.Unix(int64(index), 0).String(), Status: "succeeded", CreatedAt: time.Unix(int64(index), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	repo.SaveJob(Job{ID: "active", Status: "queued", CreatedAt: time.Unix(0, 0)})
	jobs, err := repo.LoadJobs()
	if err != nil || len(jobs) != 51 {
		t.Fatalf("jobs %d err %v", len(jobs), err)
	}
}

type progressTestRunner struct {
	switchTestRunner
	started chan struct{}
	release chan struct{}
}

func (r *progressTestRunner) Run(ctx context.Context, _ Service, _ string) (string, error) {
	report := ctx.Value(outputReporterKey{}).(func(string))
	report("starting now")
	close(r.started)
	<-r.release
	return "starting now\nready", nil
}
func TestPersistentJobReportsOutputBeforeCompletion(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	runner := &progressTestRunner{started: make(chan struct{}), release: make(chan struct{})}
	manager, err := NewPersistentManager(Config{Services: []Service{{ID: "svc"}}}, runner, repo)
	if err != nil {
		t.Fatal(err)
	}
	job, err := manager.StartService("svc", "start")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(3 * time.Second):
		t.Fatal("did not start")
	}
	active, _ := manager.Job(job.ID)
	close(runner.release)
	if active.Steps[0].Output != "starting now" || active.StartedAt == nil {
		t.Fatalf("active %#v", active)
	}
	final := waitJob(t, manager, job.ID)
	if final.FinishedAt == nil || final.Steps[0].FinishedAt == nil {
		t.Fatal("missing timing")
	}
	restored, _ := repo.LoadJobs()
	if len(restored) != 1 || restored[0].Status != "succeeded" {
		t.Fatalf("restored %#v", restored)
	}
}

func TestFailedJobPersistencePreventsExecution(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewPersistentManager(Config{Services: []Service{{ID: "svc"}}}, &switchTestRunner{}, repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.Close()
	_, err = manager.StartService("svc", "start")
	if err == nil || errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v", err)
	}
	if len(manager.Jobs()) != 0 {
		t.Fatal("failed submission left a job")
	}
}

func TestMigrationFromV3KeepsExistingInventory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")
	repo, err := OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateGroup(GroupInput{ID: "old", Name: "Old group"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.db.Exec("ALTER TABLE services DROP COLUMN access_url; ALTER TABLE services DROP COLUMN port; DROP TABLE jar_launches; DROP TABLE tcp_monitors; DROP TABLE jobs; DROP TABLE frontend_targets; DROP TABLE frontend_service_settings; PRAGMA user_version=3"); err != nil {
		t.Fatal(err)
	}
	repo.Close()
	repo, err = OpenRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	inventory, err := repo.Inventory()
	if err != nil || len(inventory.Groups) != 1 || inventory.Groups[0].ID != "old" {
		t.Fatalf("inventory %#v err %v", inventory, err)
	}
	if _, err := repo.LoadJobs(); err != nil {
		t.Fatal(err)
	}
}
