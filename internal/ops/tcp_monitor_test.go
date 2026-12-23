package ops

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestTCPMonitorBoundsProbesAndSchedulesFromCompletion(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	monitor, err := NewTCPMonitor(repo)
	if err != nil {
		t.Fatal(err)
	}
	type call struct {
		address string
		finish  chan error
	}
	calls := make(chan call, 8)
	monitor.probe = func(ctx context.Context, address string) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 3*time.Second {
			t.Error("probe needs a deadline of at most three seconds")
		}
		finish := make(chan error, 1)
		calls <- call{address, finish}
		select {
		case err := <-finish:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for _, address := range []string{"one.test:1234", "two.test:1234", "three.test:1234"} {
		if _, err := monitor.Create(TCPMonitorInput{Name: address, Address: address, IntervalSeconds: 15}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer monitor.workers.Wait()
	defer cancel()
	monitor.schedule(ctx, time.Now())
	next := func() call {
		t.Helper()
		select {
		case called := <-calls:
			return called
		case <-time.After(time.Second):
			t.Fatal("probe did not start")
			return call{}
		}
	}
	first, second := next(), next()
	if first.address == second.address || !monitor.schedule(ctx, time.Now().Add(time.Minute)).IsZero() {
		t.Fatal("scheduler should wait for an active slot and never overlap probes")
	}
	first.finish <- errors.New("test connection refused")
	statuses := waitForTCPMonitorResult(t, monitor, first.address, "down")
	var failed TCPMonitorStatus
	for _, status := range statuses {
		if status.Address == first.address {
			failed = status
		}
	}
	monitor.schedule(ctx, failed.CheckedAt.Add(time.Second))
	third := next()
	if third.address == first.address || third.address == second.address {
		t.Fatal("next slot should go to the untested target")
	}
	third.finish <- nil
	waitForTCPMonitorResult(t, monitor, third.address, "up")
	if due := monitor.schedule(ctx, failed.CheckedAt.Add(14*time.Second)); !due.Equal(failed.CheckedAt.Add(15 * time.Second)) {
		t.Fatalf("next scheduled time = %v, want 15s after failure", due)
	}
	monitor.schedule(ctx, failed.CheckedAt.Add(15*time.Second))
	if retry := next(); retry.address != first.address {
		t.Fatalf("due probe = %s, want %s", retry.address, first.address)
	}
}

func TestTCPMonitorConnectsAndClosesWithoutSendingData(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := probeTCP(ctx, listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("read %d bytes, err = %v, want immediate EOF", n, err)
	}
}

func TestTCPMonitorPausingAndDeletingCancelActiveProbes(t *testing.T) {
	repo, err := OpenRepository(filepath.Join(t.TempDir(), "ops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	monitor, err := NewTCPMonitor(repo)
	if err != nil {
		t.Fatal(err)
	}
	started, canceled := make(chan struct{}, 2), make(chan struct{}, 2)
	monitor.probe = func(ctx context.Context, _ string) error {
		started <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		monitor.Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	await := func(signal <-chan struct{}, message string) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal(message)
		}
	}
	created, err := monitor.Create(TCPMonitorInput{Name: "Cache", Address: "cache.test:6379", IntervalSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	await(started, "new monitor did not start probing")
	paused, err := monitor.SetEnabled(created.ID, false)
	if err != nil || paused.State != "paused" {
		t.Fatalf("pause = %+v, err = %v", paused, err)
	}
	await(canceled, "pausing did not cancel the active probe")
	if _, err := monitor.SetEnabled(created.ID, true); err != nil {
		t.Fatal(err)
	}
	await(started, "resumed monitor did not start probing")
	if status := monitor.List()[0]; status.State != "pending" || status.CheckedAt != nil {
		t.Fatalf("canceled probe overwrote the resumed state: %+v", status)
	}
	if err := monitor.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	await(canceled, "deleting did not cancel the active probe")
	if statuses := monitor.List(); len(statuses) != 0 {
		t.Fatalf("deleted monitor reappeared: %+v", statuses)
	}
}

func waitForTCPMonitorResult(t *testing.T, monitor *TCPMonitor, address, state string) []TCPMonitorStatus {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		statuses := monitor.List()
		for _, status := range statuses {
			if status.Address == address && status.State == state && status.CheckedAt != nil {
				return statuses
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no %s result for %s", state, address)
	return nil
}
