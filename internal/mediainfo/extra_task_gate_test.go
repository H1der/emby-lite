package mediainfo

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/plugin"
)

type extraTaskRecordingRegistration struct {
	handlers map[string]plugin.TaskHandler
}

func (r *extraTaskRecordingRegistration) Register(taskType, _ string, fn plugin.TaskHandler) {
	if r.handlers == nil {
		r.handlers = map[string]plugin.TaskHandler{}
	}
	r.handlers[taskType] = fn
}

// TestExtraTaskActiveContextCancelsImmediatelyAndDoesNotRevive verifies that
// migrated plugin tasks derive their context from the current enabled
// generation: disabling aborts a running handler immediately, a quick
// disable/re-enable cannot revive its side effects, and a fresh invocation runs
// on the new generation.
func TestExtraTaskActiveContextCancelsImmediatelyAndDoesNotRevive(t *testing.T) {
	svc := newPluginTestService(t)
	cfg := svc.GetConfig()
	cfg.Enabled = true
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatalf("enable service: %v", err)
	}

	p := NewPlugin(svc)
	started := make(chan struct{})
	var calls, sideEffects atomic.Int32
	p.SetExtraTasks([]ExtraTask{{
		Type:        "scan_intro",
		Description: "blocking test task",
		Handler: func(ctx context.Context, _ []byte, _ plugin.ProgressReporter) error {
			n := calls.Add(1)
			if n == 1 {
				close(started)
				<-ctx.Done()
				if ctx.Err() == nil {
					sideEffects.Add(1)
				}
				return ctx.Err()
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			sideEffects.Add(1)
			return nil
		},
	}})

	reg := &extraTaskRecordingRegistration{}
	p.RegisterTasks(reg)
	handler := reg.handlers["scan_intro"]
	if handler == nil {
		t.Fatal("scan_intro handler was not registered")
	}

	done := make(chan error, 1)
	go func() {
		done <- handler(context.Background(), nil, nil)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("task handler did not start")
	}

	// Disable and immediately re-enable before the old handler unwinds.
	disableStart := time.Now()
	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("running task should observe context cancellation, got %v", err)
		}
		if time.Since(disableStart) > time.Second {
			t.Fatalf("running task took too long to abort after disable: %v", time.Since(disableStart))
		}
	case <-time.After(time.Second):
		t.Fatal("running task did not abort promptly after disable")
	}
	if sideEffects.Load() != 0 {
		t.Fatalf("retired task generation must not produce side effects, got %d", sideEffects.Load())
	}

	// A fresh invocation after re-enable works on the new generation.
	if err := handler(context.Background(), nil, nil); err != nil {
		t.Fatalf("fresh task invocation after re-enable: %v", err)
	}
	if sideEffects.Load() != 1 {
		t.Fatalf("fresh task side effect count: want 1, got %d", sideEffects.Load())
	}

	// While disabled the wrapper refuses to start a new task at all.
	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("second disable: %v", err)
	}
	if err := handler(context.Background(), nil, nil); err == nil {
		t.Fatal("task handler should refuse to start while plugin is disabled")
	}
}

// TestExtraTaskWrapperReportsCancellationWhenHandlerReturnsNil ensures a
// canceled task whose handler swallows context.Canceled and returns nil is
// still reported as canceled instead of completed, while non-nil business
// errors are preserved unchanged.
func TestExtraTaskWrapperReportsCancellationWhenHandlerReturnsNil(t *testing.T) {
	svc := newPluginTestService(t)
	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("enable service: %v", err)
	}

	sentinel := errors.New("business failure")
	started := make(chan struct{})
	p := NewPlugin(svc)
	p.SetExtraTasks([]ExtraTask{{
		Type:        "scan_intro",
		Description: "cancel-on-disable test task",
		Handler: func(ctx context.Context, _ []byte, _ plugin.ProgressReporter) error {
			close(started)
			<-ctx.Done()
			return nil
		},
	}})
	reg := &extraTaskRecordingRegistration{}
	p.RegisterTasks(reg)
	handler := reg.handlers["scan_intro"]

	done := make(chan error, 1)
	go func() { done <- handler(context.Background(), nil, nil) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start")
	}
	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("handler returning nil after cancellation must surface context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task did not abort after disable")
	}

	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	p2 := NewPlugin(svc)
	p2.SetExtraTasks([]ExtraTask{{
		Type:        "submit_intro_markers",
		Description: "business error test task",
		Handler: func(context.Context, []byte, plugin.ProgressReporter) error {
			return sentinel
		},
	}})
	reg2 := &extraTaskRecordingRegistration{}
	p2.RegisterTasks(reg2)
	if err := reg2.handlers["submit_intro_markers"](context.Background(), nil, nil); !errors.Is(err, sentinel) {
		t.Fatalf("business error should be preserved, got %v", err)
	}
}
