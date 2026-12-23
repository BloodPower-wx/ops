package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"jarops/internal/ops"
)

// slowStatusRunner reports the service ID as its status so ordering is
// observable, and records how many status calls run at the same time.
type slowStatusRunner struct {
	delay   time.Duration
	current atomic.Int32
	peak    atomic.Int32
}

func (r *slowStatusRunner) Run(context.Context, ops.Service, string) (string, error) {
	return "", nil
}

func (r *slowStatusRunner) Status(_ context.Context, service ops.Service) ops.ServiceStatus {
	running := r.current.Add(1)
	defer r.current.Add(-1)
	for {
		peak := r.peak.Load()
		if running <= peak || r.peak.CompareAndSwap(peak, running) {
			break
		}
	}
	time.Sleep(r.delay)
	return ops.ServiceStatus{Status: service.ID}
}

func (r *slowStatusRunner) CheckBuiltin(context.Context, string) error { return nil }

func (r *slowStatusRunner) BuiltinLogPath(context.Context, string) (string, error) { return "", nil }

func (r *slowStatusRunner) DescribeLaunch(context.Context, ops.Service) (ops.LaunchSettings, error) {
	return ops.LaunchSettings{}, nil
}

func TestServiceStatusesResolveConcurrentlyInOrder(t *testing.T) {
	const count = 20
	inventory := ops.Config{
		Groups:   []ops.Group{{ID: "g", Name: "Group"}},
		Services: make([]ops.Service, 0, count),
	}
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("svc-%02d", index)
		inventory.Services = append(inventory.Services, ops.Service{ID: id, GroupID: "g", Name: id})
		inventory.Groups[0].Services = append(inventory.Groups[0].Services, id)
	}
	const delay = 20 * time.Millisecond
	runner := &slowStatusRunner{delay: delay}
	handler := &handler{manager: ops.NewManager(inventory, runner)}

	start := time.Now()
	statuses := handler.serviceStatuses(context.Background(), inventory.Services)
	elapsed := time.Since(start)

	for index, service := range inventory.Services {
		if statuses[index].Status != service.ID {
			t.Fatalf("status[%d] = %q, want %q", index, statuses[index].Status, service.ID)
		}
	}
	if peak := runner.peak.Load(); peak < 2 {
		t.Errorf("status calls ran serially, peak concurrency = %d", peak)
	} else if peak > statusConcurrency {
		t.Errorf("peak concurrency = %d, want at most %d", peak, statusConcurrency)
	}
	if serial := time.Duration(count) * delay; elapsed >= serial {
		t.Errorf("resolved %d statuses in %s, want less than the %s serial time", count, elapsed, serial)
	}
}

type gatedStatusRunner struct {
	slowStatusRunner
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (r *gatedStatusRunner) Status(ctx context.Context, _ ops.Service) ops.ServiceStatus {
	if r.calls.Add(1) == 1 {
		close(r.started)
	}
	select {
	case <-r.release:
		return ops.ServiceStatus{Status: "running"}
	case <-ctx.Done():
		return ops.ServiceStatus{Status: "unknown"}
	}
}

func TestSharedStatusRefreshSurvivesOneCanceledRequest(t *testing.T) {
	inventory := ops.Config{
		Groups:   []ops.Group{{ID: "g", Name: "Group", Services: []string{"svc"}}},
		Services: []ops.Service{{ID: "svc", GroupID: "g", Name: "Service"}},
	}
	runner := &gatedStatusRunner{started: make(chan struct{}), release: make(chan struct{})}
	h := &handler{manager: ops.NewManager(inventory, runner)}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	first, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	firstResult := make(chan []ops.ServiceStatus, 1)
	secondResult := make(chan []ops.ServiceStatus, 1)
	go func() { firstResult <- h.serviceStatuses(first, inventory.Services) }()
	select {
	case <-runner.started:
	case <-ctx.Done():
		t.Fatal("first refresh did not start")
	}
	go func() { secondResult <- h.serviceStatuses(ctx, inventory.Services) }()
	for {
		h.statusMu.Lock()
		joined := h.statusRefresh != nil && h.statusRefresh.waiters == 2
		h.statusMu.Unlock()
		if joined {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("overlapping request did not join the current refresh")
		}
		time.Sleep(time.Millisecond)
	}
	cancelFirst()
	if statuses := <-firstResult; statuses != nil {
		t.Fatalf("canceled request returned statuses %v", statuses)
	}
	close(runner.release)
	if statuses := <-secondResult; len(statuses) != 1 || statuses[0].Status != "running" || runner.calls.Load() != 1 {
		t.Fatalf("overlapping request returned %v after %d checks", statuses, runner.calls.Load())
	}
	h.serviceStatuses(ctx, inventory.Services)
	if runner.calls.Load() != 2 {
		t.Fatalf("a completed refresh was reused, got %d checks", runner.calls.Load())
	}
}

type lifecycleStatusRunner struct {
	slowStatusRunner
	running     atomic.Bool
	appSampled  chan struct{}
	slowStarted chan struct{}
	slowRelease chan struct{}
	slowCalls   atomic.Int32
	actionError error
}

func (r *lifecycleStatusRunner) Run(context.Context, ops.Service, string) (string, error) {
	r.running.Store(false)
	return "", r.actionError
}

func (r *lifecycleStatusRunner) Status(ctx context.Context, service ops.Service) ops.ServiceStatus {
	if service.ID == "app" && r.running.Load() {
		close(r.appSampled)
		return ops.ServiceStatus{Status: "running"}
	}
	if service.ID == "slow" && r.slowCalls.Add(1) == 1 {
		close(r.slowStarted)
		select {
		case <-r.slowRelease:
		case <-ctx.Done():
		}
	}
	return ops.ServiceStatus{Status: "stopped"}
}

func TestStatusRefreshAfterStopDoesNotSharePreActionSamples(t *testing.T) {
	for _, scenario := range []struct {
		name string
		err  error
	}{
		{name: "succeeded"},
		{name: "failed", err: fmt.Errorf("stop changed the process state before failing")},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			inventory := ops.Config{Services: []ops.Service{{ID: "app"}, {ID: "slow"}}}
			runner := &lifecycleStatusRunner{
				appSampled: make(chan struct{}), slowStarted: make(chan struct{}),
				slowRelease: make(chan struct{}), actionError: scenario.err,
			}
			runner.running.Store(true)
			manager := ops.NewManager(inventory, runner)
			h := &handler{manager: manager}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			before := make(chan []ops.ServiceStatus, 1)
			go func() { before <- h.serviceStatuses(ctx, inventory.Services) }()
			for _, signal := range []<-chan struct{}{runner.appSampled, runner.slowStarted} {
				select {
				case <-signal:
				case <-ctx.Done():
					t.Fatal("pre-action refresh did not start")
				}
			}
			job, err := manager.StartService("app", "stop")
			if err != nil {
				t.Fatal(err)
			}
			for {
				current, _ := manager.Job(job.ID)
				if current.Status == scenario.name {
					break
				}
				if ctx.Err() != nil {
					t.Fatalf("stop job did not complete with %q, got %q", scenario.name, current.Status)
				}
				time.Sleep(time.Millisecond)
			}
			after := h.serviceStatuses(ctx, inventory.Services)
			if len(after) != 2 || after[0].Status != "stopped" {
				t.Fatalf("refresh after completed stop returned %v while pre-action refresh was blocked, want stopped", after)
			}
			close(runner.slowRelease)
			if statuses := <-before; len(statuses) != 2 || statuses[0].Status != "running" {
				t.Fatalf("pre-action refresh returned %v, want original running sample", statuses)
			}
		})
	}
}

func TestGroupsReturnsProcessStateWhileReadinessIsPending(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("app.sh", `
cd "$2"
IFS= read -r key < probe-key
case "$5" in
    --readiness-state)
        printf '{"status":"running","pid":42,"probe":"pending","probeKey":"%s"}\n' "$key"
        ;;
    --readiness)
        printf '%s\n' "$6" >> probe-starts
        while [[ ! -f "finished-$6" ]]; do sleep 0.05; done
        printf '{"status":"running","pid":42,"probe":"ready","probeKey":"%s"}\n' "$key"
        ;;
    *) exit 1 ;;
esac`)
	write("legacy.sh", "echo private-script-error >&2\nexit 1\n")
	write("probe-key", "first\n")
	t.Cleanup(func() {
		write("finished-first", "")
		write("finished-next", "")
	})
	inventory := ops.Config{
		Groups: []ops.Group{
			{ID: "empty", Name: "Empty"},
			{ID: "g", Name: "Group", Services: []string{"builtin", "legacy"}},
		},
		Services: []ops.Service{
			{ID: "builtin", GroupID: "g", Name: "Builtin", AppDir: dir},
			{ID: "legacy", GroupID: "g", Name: "Legacy", Script: filepath.Join(dir, "legacy.sh")},
		},
	}
	h := &handler{manager: ops.NewManager(inventory, &ops.ScriptRunner{
		BuiltinScript: filepath.Join(dir, "app.sh"),
		StatusTimeout: 5 * time.Second,
	})}
	read := func() ops.ServiceStatus {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		rec := httptest.NewRecorder()
		h.groups(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/groups", nil))
		var response struct {
			Groups []struct {
				ID       string              `json:"id"`
				Services []ops.ServiceStatus `json:"services"`
			} `json:"groups"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatalf("groups failed to return while probe was pending: %v", err)
		}
		if len(response.Groups) != 2 || response.Groups[0].ID != "empty" || len(response.Groups[0].Services) != 0 || len(response.Groups[1].Services) != 2 {
			t.Fatalf("unexpected groups response %s", rec.Body)
		}
		builtin, legacy := response.Groups[1].Services[0], response.Groups[1].Services[1]
		if builtin.Status != "running" || builtin.PID == nil || *builtin.PID != 42 || builtin.Readiness == nil {
			t.Fatalf("incorrect built-in status %#v", builtin)
		}
		if legacy.Status != "unknown" || legacy.Readiness != nil || legacy.StatusReason != "状态脚本执行失败，请检查脚本及应用配置" {
			t.Fatalf("incorrect legacy status %#v", legacy)
		}
		return builtin
	}
	for range 4 {
		if got := read().Readiness; got.Status != "unknown" || got.CheckedAt != nil {
			t.Fatalf("first probe has not completed, got %#v", got)
		}
	}
	write("finished-first", "")
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := read().Readiness
		if got.Status == "ready" && got.CheckedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe did not finish, got %#v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if starts, err := os.ReadFile(filepath.Join(dir, "probe-starts")); err != nil || string(starts) != "first\n" {
		t.Fatalf("expected exactly one probe, got %q, %v", starts, err)
	}
	write("probe-key", "next\n")
	if got := read().Readiness; got.Status != "unknown" || got.CheckedAt != nil {
		t.Fatalf("new configuration should invalidate the old sample, got %#v", got)
	}
}
