package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"gstop/internal/config"
	"gstop/internal/logging"
	"gstop/internal/monitor"
)

func TestAnalysisRunsOncePerCadenceWithoutWaitingForSlowMonitors(t *testing.T) {
	mons := []*controlledMonitor{newControlledMonitor("one"), newControlledMonitor("two"), newControlledMonitor("three")}
	cfg := config.FromMap(map[string]any{"main": map[string]any{"interval": 60, "collect_timeout": 2}})
	r := NewRefresher([]monitor.Monitor{mons[0], mons[1], mons[2]}, nil, cfg, logging.New("test", ""))
	defer r.Stop()
	var calls atomic.Int32
	started := make(chan struct{}, 8)
	r.SetAfterRefresh(func() { calls.Add(1); started <- struct{}{} })
	r.RefreshOnce()
	select {
	case <-started:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("analysis is waiting for a monitor completion")
	}
	for _, mon := range mons {
		waitStarted(t, mon.started)
		mon.release <- nil
		waitForPhase(t, mon, monitor.RefreshFresh)
	}
	r.workWG.Wait()
	r.afterWG.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("staggered monitor completions caused %d analysis calls, want 1", got)
	}
	r.RefreshOnce()
	r.RequestStop()
	r.Stop()
	if got := calls.Load(); got != 1 {
		t.Fatalf("an early manual trigger bypassed analysis cadence: %d", got)
	}
}

type panickingMonitor struct{ *controlledMonitor }

func (m *panickingMonitor) RefreshWithContext(context.Context) error { panic("probe failure") }

func TestPanickingCollectionIsNotPublishedAsFresh(t *testing.T) {
	mon := &panickingMonitor{newControlledMonitor("panic")}
	r := NewRefresher([]monitor.Monitor{mon}, nil, config.FromMap(nil), logging.New("test", ""))
	defer r.Stop()
	r.RefreshOnce()
	r.workWG.Wait()
	state := mon.RefreshState()
	if state.Phase != monitor.RefreshError || !state.LastSuccess.IsZero() {
		t.Fatalf("panicked collection reported success: %+v", state)
	}
}
