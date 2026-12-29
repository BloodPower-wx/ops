package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type switchTestRunner struct {
	ScriptRunner
	checkStarted chan struct{}
}

func (r *switchTestRunner) CheckBuiltin(ctx context.Context, _ string) error {
	close(r.checkStarted)
	<-ctx.Done()
	return ctx.Err()
}

func (*switchTestRunner) Run(context.Context, Service, string) (string, error) {
	return "", nil
}

func (*switchTestRunner) Status(context.Context, Service) ServiceStatus {
	return ServiceStatus{Status: "stopped"}
}

func TestSwitchReservesServiceAgainstIndividualAndGroupActions(t *testing.T) {
	runner := switchTestRunner{checkStarted: make(chan struct{})}
	dir := t.TempDir()
	manager := NewManager(Config{
		Groups:   []Group{{ID: "g", Services: []string{"svc"}}},
		Services: []Service{{ID: "svc", Script: filepath.Join(dir, "app.sh")}},
	}, &runner)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		finished <- manager.UseBuiltin(ctx, "svc", func(Service, string) error {
			return errors.New("save must not be called after a failed check")
		})
	}()
	select {
	case <-runner.checkStarted:
	case err := <-finished:
		t.Fatalf("switch ended before its check: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("switch did not reach its check")
	}
	if _, err := manager.StartService("svc", "start"); !errors.Is(err, ErrConflict) {
		t.Fatalf("individual action error = %v, want conflict", err)
	}
	if _, err := manager.StartGroup("g", "restart"); !errors.Is(err, ErrConflict) {
		t.Fatalf("group action error = %v, want conflict", err)
	}
	cancel()
	if err := <-finished; !errors.Is(err, ErrConflict) {
		t.Fatalf("failed switch error = %v, want conflict", err)
	}
	if _, err := manager.StartService("svc", "start"); err != nil {
		t.Fatalf("failed switch did not release the reservation: %v", err)
	}
}

func TestSingleServiceRestartUsesScriptRestart(t *testing.T) {
	manager, callsFile := testManager(t, "")
	job, err := manager.StartService("one", "restart")
	if err != nil {
		t.Fatal(err)
	}
	if final := waitJob(t, manager, job.ID); final.Status != "succeeded" {
		t.Fatalf("job status = %q, want succeeded", final.Status)
	}
	if got := readCallLines(t, callsFile); !reflect.DeepEqual(got, []string{"one:restart"}) {
		t.Fatalf("calls = %#v, want only one:restart to preserve the script lock", got)
	}
}

func TestGroupActionsUseDefinedOrder(t *testing.T) {
	for _, tc := range []struct {
		action string
		want   []string
	}{
		{action: "start", want: []string{"one:start", "two:start", "three:start"}},
		{action: "stop", want: []string{"three:stop", "two:stop", "one:stop"}},
		{action: "restart", want: []string{"three:stop", "two:stop", "one:stop", "one:start", "two:start", "three:start"}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			manager, callsFile := testManager(t, "")
			job, err := manager.StartGroup("g", tc.action)
			if err != nil {
				t.Fatalf("StartGroup() error = %v", err)
			}
			waitJob(t, manager, job.ID)
			got := readCallLines(t, callsFile)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("calls = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestGroupActionStopsAfterFirstFailedStep(t *testing.T) {
	manager, callsFile := testManager(t, "two:stop")
	job, err := manager.StartGroup("g", "restart")
	if err != nil {
		t.Fatalf("StartGroup() error = %v", err)
	}
	final := waitJob(t, manager, job.ID)
	if final.Status != "failed" {
		t.Fatalf("job status = %q, want failed", final.Status)
	}
	got := readCallLines(t, callsFile)
	want := []string{"three:stop", "two:stop"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %#v, want %#v", got, want)
	}
	if len(final.Steps) != 6 || final.Steps[0].Status != "succeeded" || final.Steps[1].Status != "failed" {
		t.Fatalf("step results = %#v", final.Steps)
	}
	for _, step := range final.Steps[2:] {
		if step.Status != "skipped" {
			t.Fatalf("step after failure has status %q, want skipped", step.Status)
		}
	}
}

func TestSequentialStartSkipsDependentsAfterStartupFailure(t *testing.T) {
	manager, callsFile := testManager(t, "one:start")
	job, err := manager.StartGroup("g", "start")
	if err != nil {
		t.Fatal(err)
	}
	final := waitJob(t, manager, job.ID)
	if got := readCallLines(t, callsFile); !reflect.DeepEqual(got, []string{"one:start"}) || final.Status != "failed" || final.Steps[1].Status != "skipped" {
		t.Fatalf("calls = %v, job = %#v", got, final)
	}
}

type parallelStartRunner struct {
	ScriptRunner
	calls   chan string
	release <-chan struct{}
}

func (r *parallelStartRunner) Run(_ context.Context, service Service, action string) (string, error) {
	r.calls <- service.ID + ":" + action
	if action == "start" {
		<-r.release
		if service.ID == "one" {
			return "startup probe failed", errors.New("start failed")
		}
	}
	return service.ID + " completed", nil
}

func TestParallelRestartStartsAllServicesAfterReverseStop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	runner := parallelStartRunner{calls: make(chan string, 4), release: release}
	manager := NewManager(Config{
		Groups:   []Group{{ID: "g", StartMode: StartParallel, Services: []string{"one", "two"}}},
		Services: []Service{{ID: "one"}, {ID: "two"}},
	}, &runner)
	job, err := manager.StartGroup("g", "restart")
	if err != nil {
		t.Fatal(err)
	}
	nextCall := func() string {
		t.Helper()
		select {
		case call := <-runner.calls:
			return call
		case <-time.After(time.Second):
			t.Fatal("did not run the next step while both start commands were blocked")
			return ""
		}
	}
	for _, want := range []string{"two:stop", "one:stop"} {
		if got := nextCall(); got != want {
			t.Fatalf("call = %q, want %q", got, want)
		}
	}
	first, second := nextCall(), nextCall()
	if first == second || (first != "one:start" && first != "two:start") || (second != "one:start" && second != "two:start") {
		t.Fatalf("parallel starts = %q, %q", first, second)
	}
	if _, err := manager.StartService("two", "start"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting service action = %v", err)
	}
	release <- struct{}{}
	release <- struct{}{}
	final := waitJob(t, manager, job.ID)
	if final.Status != "failed" || final.Steps[2].Status != "failed" || final.Steps[2].Output != "startup probe failed" || final.Steps[3].Status != "succeeded" {
		t.Fatalf("parallel restart = %#v", final)
	}
}

type unknownStatusRunner struct {
	switchTestRunner
	statusCalls int
}

func (r *unknownStatusRunner) Status(context.Context, Service) ServiceStatus {
	r.statusCalls++
	return ServiceStatus{Status: "unknown", StatusReason: "状态脚本执行失败"}
}

func TestDeleteServiceRegistrationSkipsStatusCheckAndRespectsReservation(t *testing.T) {
	runner := &unknownStatusRunner{}
	manager := NewManager(Config{
		Groups: []Group{{ID: "g", Services: []string{"svc", "busy"}}},
		Services: []Service{
			{ID: "svc", GroupID: "g", Name: "svc", AppDir: "/srv/svc"},
			{ID: "busy", GroupID: "g", Name: "busy", AppDir: "/srv/busy"},
		},
	}, runner)

	_, release, err := manager.reserveService("busy")
	if err != nil {
		t.Fatal(err)
	}
	busyDeleted := false
	err = manager.DeleteServiceRegistration("busy", func() error { busyDeleted = true; return nil })
	if !errors.Is(err, ErrConflict) || busyDeleted {
		t.Fatalf("reserved delete err = %v, deleted = %v, want conflict without deletion", err, busyDeleted)
	}
	release()

	for _, id := range []string{"busy", "svc"} {
		called := false
		if err := manager.DeleteServiceRegistration(id, func() error { called = true; return nil }); err != nil {
			t.Fatalf("delete %s: %v", id, err)
		}
		if !called {
			t.Fatalf("store callback for %s not called", id)
		}
		if _, exists := manager.Service(id); exists {
			t.Fatalf("service %s still present after deletion", id)
		}
	}
	if runner.statusCalls != 0 {
		t.Fatalf("status script called %d times during deletion, want 0", runner.statusCalls)
	}
}

func testManager(t *testing.T, failAt string) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls.log")
	services := make([]Service, 0, 3)
	for _, id := range []string{"one", "two", "three"} {
		script := filepath.Join(dir, id+".sh")
		failLine := ""
		if failAt != "" {
			parts := strings.SplitN(failAt, ":", 2)
			if parts[0] == id {
				failLine = "if [[ \"$1\" == \"" + parts[1] + "\" ]]; then exit 7; fi\n"
			}
		}
		contents := "#!/usr/bin/env bash\nprintf '%s:%s\\n' '" + id + "' \"$1\" >> '" + callsFile + "'\n" + failLine
		if err := os.WriteFile(script, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		services = append(services, Service{ID: id, GroupID: "g", Name: id, Script: script, Log: filepath.Join(dir, id+".log"), RotationMarker: filepath.Join(dir, id+".rotate")})
	}
	cfg := Config{Groups: []Group{{ID: "g", Name: "Group", Services: []string{"one", "two", "three"}}}, Services: services}
	manager := NewManager(cfg, &ScriptRunner{Timeout: time.Second})
	return manager, callsFile
}

func waitJob(t *testing.T, manager *Manager, id string) Job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, ok := manager.Job(id)
		if !ok {
			t.Fatalf("job %q disappeared", id)
		}
		if job.Status == "succeeded" || job.Status == "failed" {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return Job{}
}

func readCallLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestJobsReturnsActiveAndMostRecentCompleted(t *testing.T) {
	m := NewManager(Config{}, nil)
	now := time.Now()
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("done-%02d", i)
		m.jobs[id] = Job{ID: id, Status: "succeeded", CreatedAt: now.Add(time.Duration(i) * time.Second)}
	}
	m.jobs["active"] = Job{ID: "active", Status: "running", CreatedAt: now.Add(-time.Hour)}
	jobs := m.Jobs()
	if len(jobs) != 51 {
		t.Fatalf("got %d jobs, want 51", len(jobs))
	}
	found := false
	for _, job := range jobs {
		if job.ID == "active" {
			found = true
		}
	}
	if !found {
		t.Fatal("active job omitted")
	}
}

func TestPruneJobsKeepsActiveAndRecentHistory(t *testing.T) {
	m := NewManager(Config{}, nil)
	now := time.Now()
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("done-%02d", i)
		m.jobs[id] = Job{ID: id, Status: "succeeded", CreatedAt: now.Add(time.Duration(i) * time.Second)}
	}
	m.jobs["active"] = Job{ID: "active", Status: "running", CreatedAt: now.Add(-time.Hour)}
	m.pruneJobsLocked()
	if len(m.jobs) != 51 {
		t.Fatalf("remaining = %d", len(m.jobs))
	}
	if _, ok := m.jobs["active"]; !ok {
		t.Fatal("active job removed")
	}
	if _, ok := m.jobs["done-00"]; ok {
		t.Fatal("oldest completed job retained")
	}
}
