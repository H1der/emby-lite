package mediainfo

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestStateLockOrderConcurrentEnableAndActiveContext guards against lock-order
// deadlocks between genMu and mu (R1): ActiveContext, generationContext, active
// and config/enable updates must all complete promptly under concurrency.
func TestStateLockOrderConcurrentEnableAndActiveContext(t *testing.T) {
	svc := newPluginTestService(t)
	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}

	stop := make(chan struct{})
	errCh := make(chan error, 8)
	var wg sync.WaitGroup

	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := fn(); err != nil {
					select {
					case errCh <- err:
					default:
					}
					return
				}
			}
		}()
	}

	for i := 0; i < 3; i++ {
		run(func() error {
			ctx, cancel, err := svc.ActiveContext(context.Background())
			if err != nil {
				if errors.Is(err, ErrPluginDisabled) || errors.Is(err, context.Canceled) {
					return nil
				}
				return err
			}
			_ = ctx.Err()
			cancel()
			return nil
		})
	}
	run(func() error {
		_ = svc.Enabled()
		_ = svc.active()
		gen := svc.generation.Load()
		_, _ = svc.generationContext(gen)
		return nil
	})
	run(func() error {
		if err := svc.SetEnabled(false); err != nil {
			return err
		}
		if err := svc.SetEnabled(true); err != nil {
			return err
		}
		return nil
	})
	run(func() error {
		_, err := svc.UpdateConfig(func(cfg *Config) error {
			cfg.MaxConcurrentCount++
			if cfg.MaxConcurrentCount > 16 {
				cfg.MaxConcurrentCount = 1
			}
			return nil
		})
		return err
	})
	run(func() error {
		ctx, cancel, err := svc.ActiveContext(context.Background())
		if err != nil {
			if errors.Is(err, ErrPluginDisabled) || errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Millisecond):
		}
		cancel()
		return nil
	})

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	time.Sleep(100 * time.Millisecond)
	close(stop)
	deadline := time.After(5 * time.Second)
	select {
	case <-deadline:
		t.Fatal("concurrent state operations deadlocked (exceeded 5s)")
	case err := <-errCh:
		t.Fatalf("concurrent state operation failed: %v", err)
	case <-done:
	}
	_ = fmt.Sprint(svc.Enabled())
}
