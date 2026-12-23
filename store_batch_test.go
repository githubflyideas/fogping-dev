package main

import (
	"testing"
	"time"
)

func TestAsyncBatchSignalAndBound(t *testing.T) {
	dir := t.TempDir()
	target := TargetCfg{Name: "batch-target", Host: "127.0.0.1", Type: "icmp"}
	s, err := NewStore(dir, []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Hold flushMu to verify Append never blocks on SQLite I/O even past flushBatchSize.
	s.flushMu.Lock()
	now := time.Now().Unix()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < flushBatchSize+10; i++ {
			_ = s.Append(target.Name, Round{T: now + int64(i), S: 1, R: 1, MS: []float64{1.0}})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		s.flushMu.Unlock()
		t.Fatal("Append blocked waiting for flushMu")
	}
	s.flushMu.Unlock()

	// A non-blocking wakeup signal must be queued.
	select {
	case <-s.flushSig:
	default:
		t.Fatal("expected flushSig wakeup after crossing flushBatchSize")
	}

	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	s.wmu.Lock()
	left := len(s.pending)
	s.wmu.Unlock()
	if left != 0 {
		t.Fatalf("expected 0 pending after Flush, got %d", left)
	}

	// Exceeding maxPendingRounds must cap buffered memory by dropping the
	// oldest entries, and the drop must be counted, never silent.
	for i := 0; i < maxPendingRounds+25; i++ {
		_ = s.Append(target.Name, Round{T: now + int64(10000+i), S: 1, R: 1, MS: []float64{2.0}})
	}
	s.wmu.Lock()
	got := len(s.pending)
	oldest := s.pending[0].r.T
	s.wmu.Unlock()
	if got != maxPendingRounds {
		t.Fatalf("expected pending capped at %d, got %d", maxPendingRounds, got)
	}
	if want := now + 10025; oldest != want {
		t.Fatalf("expected oldest kept round T=%d, got %d", want, oldest)
	}
	if d := s.droppedPending.Load(); d != 25 {
		t.Fatalf("expected 25 dropped rounds counted, got %d", d)
	}
}

func TestFlushLoopWakesOnBatch(t *testing.T) {
	dir := t.TempDir()
	target := TargetCfg{Name: "wake-target", Host: "127.0.0.1", Type: "icmp"}
	s, err := NewStore(dir, []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	stop := make(chan struct{})
	defer close(stop)
	go s.flushLoop(stop)

	now := time.Now().Unix()
	for i := 0; i < flushBatchSize; i++ {
		_ = s.Append(target.Name, Round{T: now + int64(i), S: 1, R: 1, MS: []float64{1.0}})
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.wmu.Lock()
		left := len(s.pending)
		s.wmu.Unlock()
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("flushLoop did not drain pending, %d left", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
