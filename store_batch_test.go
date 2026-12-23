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

}

// fill buffers rounds up to the cap while the database is held, so the next Append has to wait.
func fill(t *testing.T, s *Store, name string, from int64) {
	t.Helper()
	for i := 0; i < maxPendingRounds; i++ {
		if err := s.Append(name, Round{T: from + int64(i), S: 1, R: 1, MS: []float64{2.0}}); err != nil {
			t.Fatal(err)
		}
	}
}

// waiting reports an Append started against a full buffer and returns a channel closed when it gets through.
func waiting(t *testing.T, s *Store, name string, at int64) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Append(name, Round{T: at, S: 1, R: 1, MS: []float64{2.0}})
	}()
	select {
	case <-done:
		t.Fatal("Append returned although the buffer is full")
	case <-time.After(200 * time.Millisecond):
	}
	return done
}

func stored(t *testing.T, s *Store) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM rounds`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFullBufferAppliesBackpressureAndDropsNothing(t *testing.T) {
	target := TargetCfg{Name: "stall-target", Host: "127.0.0.1", Type: "icmp"}
	s, err := NewStore(t.TempDir(), []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().Unix()
	fill(t, s, target.Name, now)
	done := waiting(t, s, target.Name, now+maxPendingRounds)
	if got := s.backpressureWaits.Load(); got != 1 {
		t.Fatalf("expected the wait to be counted once, got %d", got)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Append still waiting after the buffer drained")
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := stored(t, s); got != maxPendingRounds+1 {
		t.Fatalf("expected every round stored (%d), got %d", maxPendingRounds+1, got)
	}
}

func TestFailedFlushKeepsEveryRound(t *testing.T) {
	target := TargetCfg{Name: "failing-target", Host: "127.0.0.1", Type: "icmp"}
	s, err := NewStore(t.TempDir(), []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	fill(t, s, target.Name, now)
	s.db.Close()
	if err := s.Flush(); err == nil {
		t.Fatal("expected Flush to fail on a closed database")
	}
	s.wmu.Lock()
	n, oldest := len(s.pending), s.pending[0].r.T
	s.wmu.Unlock()
	if n != maxPendingRounds || oldest != now {
		t.Fatalf("expected all %d rounds kept from T=%d, got %d from T=%d", maxPendingRounds, now, n, oldest)
	}
}

// A waiter on a full buffer must stay waiting while a flush fails and its
// batch goes back whole; only a committed flush frees space for it, and its
// round is then stored, not lost.
func TestFailedFlushKeepsWaiterWaitingUntilCommit(t *testing.T) {
	target := TargetCfg{Name: "retry-target", Host: "127.0.0.1", Type: "icmp"}
	s, err := NewStore(t.TempDir(), []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().Unix()
	fill(t, s, target.Name, now)
	done := waiting(t, s, target.Name, now+maxPendingRounds)

	// Fail the flush on its last row, so it spends real time inserting
	// before the batch goes back; dropping the trigger lets it succeed.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_last_round BEFORE INSERT ON rounds
		WHEN NEW.t = ` + itoa64(now+maxPendingRounds-1) + `
		BEGIN SELECT RAISE(ABORT, 'flush held'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err == nil {
		t.Fatal("expected Flush to fail on the held round")
	}
	select {
	case <-done:
		t.Fatal("Append woke although the flush failed and the buffer is still full")
	case <-time.After(300 * time.Millisecond):
	}
	s.wmu.Lock()
	n, waiters := len(s.pending), s.waiters
	s.wmu.Unlock()
	if n != maxPendingRounds || waiters != 1 {
		t.Fatalf("expected %d rounds requeued with 1 waiter, got %d rounds and %d waiters", maxPendingRounds, n, waiters)
	}

	if _, err := s.db.Exec(`DROP TRIGGER fail_last_round`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Append still waiting after the flush committed")
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := stored(t, s); got != maxPendingRounds+1 {
		t.Fatalf("expected every round stored (%d), got %d", maxPendingRounds+1, got)
	}
}

func TestCloseReleasesWaitingAppend(t *testing.T) {
	dir := t.TempDir()
	target := TargetCfg{Name: "closing-target", Host: "127.0.0.1", Type: "icmp"}
	s, err := NewStore(dir, []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	fill(t, s, target.Name, now)
	done := waiting(t, s, target.Name, now+maxPendingRounds)
	done2 := waiting(t, s, target.Name, now+maxPendingRounds+1)
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close hung with Append callers waiting on a full buffer")
	}
	<-done
	<-done2
	again, err := NewStore(dir, []TargetCfg{target})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got := stored(t, again); got != maxPendingRounds+2 {
		t.Fatalf("expected every round on disk after Close (%d), got %d", maxPendingRounds+2, got)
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
