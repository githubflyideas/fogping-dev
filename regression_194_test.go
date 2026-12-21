package main

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Rounds collected before a target is paused still reach the leader.
func TestPausedTargetRoundsStillReported(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.applyLeaderConfig(leaderConfig{Revision: 1, Targets: []wireTarget{wireT(uidA, "alpha", "1.1.1.1")}}); err != nil {
		t.Fatal(err)
	}
	id := activeByUID(t, s)[uidA].ID
	s.EnsureTarget(activeByUID(t, s)[uidA])
	s.Append("alpha", Round{T: time.Now().Unix() - 10, S: 1, R: 1, MS: []float64{1}})
	s.Flush()
	if err := s.StopTarget(id); err != nil {
		t.Fatal(err)
	}
	p, _, err := s.collectReportBatch(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rounds) != 1 {
		t.Fatalf("paused rounds in report = %d, want 1", len(p.Rounds))
	}
}

// A same-second replacement committed while a report is in flight must
// not be marked reported: it was never sent.
func TestSameSecondReplacementNotMarkedReported(t *testing.T) {
	s := newTestStore(t)
	tgt, _ := s.CreateTarget(tcpTarget("alpha"))
	s.EnsureTarget(tgt)
	ts := time.Now().Unix() - 10
	s.Append(tgt.Name, Round{T: ts, S: 1, R: 1, MS: []float64{1}})
	s.Flush()
	_, keys, err := s.collectReportBatch(0, 100)
	if err != nil || len(keys) != 1 {
		t.Fatalf("collect: %v keys=%d", err, len(keys))
	}
	if _, err := s.db.Exec(`UPDATE rounds SET sent=9, recv=9 WHERE target_id=? AND t=?`, tgt.ID, ts); err != nil {
		t.Fatal(err)
	}
	if err := s.markReported(keys); err != nil {
		t.Fatal(err)
	}
	var reported int
	if err := s.db.QueryRow(`SELECT reported FROM rounds WHERE target_id=? AND t=?`, tgt.ID, ts).Scan(&reported); err != nil {
		t.Fatal(err)
	}
	if reported != 0 {
		t.Fatal("replacement round marked reported without being sent")
	}
}

// Two concurrent password changes with the same current password:
// exactly one wins, the other is told the current password is wrong.
func TestConcurrentPasswordChangeExactlyOneWins(t *testing.T) {
	dir := t.TempDir()
	u, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Create("boss", "BossPass123", roleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	hashes := make([]string, 2)
	for i, pw := range []string{"NewPass12345", "OtherPass123"} {
		wg.Add(1)
		go func(i int, pw string) {
			defer wg.Done()
			hashes[i], errs[i] = u.UpdatePasswordByName("boss", "BossPass123", pw)
		}(i, pw)
	}
	wg.Wait()
	wins := 0
	for i, err := range errs {
		if err == nil {
			wins++
			if hashes[i] == "" {
				t.Fatal("winner returned empty hash")
			}
		} else if !errors.Is(err, errWrongCurrentPassword) {
			t.Fatalf("loser error = %v, want errWrongCurrentPassword", err)
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent password changes succeeded %d times, want exactly 1", wins)
	}
}
