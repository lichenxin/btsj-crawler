package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestNextDailyRun(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	// 08:30 -> 当天 09:00
	before := time.Date(2026, 12, 22, 8, 30, 0, 0, loc)
	got1 := nextDailyRun(before, 9, 0)
	want1 := time.Date(2026, 12, 22, 9, 0, 0, 0, loc)
	if !got1.Equal(want1) {
		t.Errorf("before 9am: got %v, want %v", got1, want1)
	}

	// 09:00:00 整点 -> 次日 09:00
	exact := time.Date(2026, 12, 22, 9, 0, 0, 0, loc)
	got2 := nextDailyRun(exact, 9, 0)
	want2 := time.Date(2026, 12, 23, 9, 0, 0, 0, loc)
	if !got2.Equal(want2) {
		t.Errorf("exact 9am: got %v, want %v", got2, want2)
	}

	// 21:15 -> 次日 09:00
	after := time.Date(2026, 12, 22, 21, 15, 0, 0, loc)
	got3 := nextDailyRun(after, 9, 0)
	want3 := time.Date(2026, 12, 23, 9, 0, 0, 0, loc)
	if !got3.Equal(want3) {
		t.Errorf("after 9am: got %v, want %v", got3, want3)
	}
}

func TestStartDailyNewScheduler_RunsOnceImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32

	done := make(chan struct{})
	go func() {
		defer close(done)
		startDailyNewScheduler(ctx, 9, 0, time.Now, func(_ context.Context, cycle int) {
			runs.Add(1)
			if cycle == 1 {
				cancel()
			}
		})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not exit on cancel")
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
}

func TestResolveTaskMode(t *testing.T) {
	if _, _, err := resolveTaskMode(false, false, false, false, false, ""); err == nil {
		t.Errorf("expected error when no mode specified")
	}
	if _, _, err := resolveTaskMode(true, true, false, false, false, ""); err == nil {
		t.Errorf("expected error when --all and --new both set")
	}
	if _, _, err := resolveTaskMode(false, false, true, false, false, ""); err == nil {
		t.Errorf("expected error when --list missing --url")
	}
	if _, _, err := resolveTaskMode(false, false, true, false, false, "https://evil.com/category/zainan"); err == nil {
		t.Errorf("expected error for disallowed host")
	}
	if _, _, err := resolveTaskMode(false, true, false, false, false, "https://www.btsj6.com/category/zainan"); err == nil {
		t.Errorf("expected error when --url passed without --list")
	}

	mode, u, err := resolveTaskMode(false, false, true, false, false, "https://www.btsj6.com/category/zainan/page/3")
	if err != nil {
		t.Fatalf("valid --list failed: %v", err)
	}
	if mode != modeList || u != "https://www.btsj6.com/category/zainan" {
		t.Errorf("got mode=%q url=%q", mode, u)
	}
}
