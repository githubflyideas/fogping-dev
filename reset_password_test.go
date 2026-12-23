package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetPasswordCmd(t *testing.T) {
	dir := t.TempDir()
	us, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Create("boss", "old-password", roleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := resetPasswordCmd(dir, "boss", strings.NewReader("new-password\n"), &out); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	usr, ok := reloaded.Get("boss")
	if !ok || !verifyPassword("new-password", usr.PasswordHash) || verifyPassword("old-password", usr.PasswordHash) {
		t.Fatalf("password not reset: ok=%v", ok)
	}
	if reloaded.AccountsVersion() != us.AccountsVersion()+1 {
		t.Fatalf("accounts version %d, want %d", reloaded.AccountsVersion(), us.AccountsVersion()+1)
	}
}

func TestResetPasswordCmdRefusals(t *testing.T) {
	// No users.json yet.
	if err := resetPasswordCmd(t.TempDir(), "boss", strings.NewReader("new-password\n"), &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "no web accounts yet") {
		t.Fatalf("missing file: %v", err)
	}
	dir := t.TempDir()
	us, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Create("boss", "old-password", roleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	// Unknown account: refused before reading a password.
	if err := resetPasswordCmd(dir, "nobody", strings.NewReader(""), &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown account: %v", err)
	}
	// Too-short password: refused, old password still works.
	if err := resetPasswordCmd(dir, "boss", strings.NewReader("short\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("short password accepted")
	}
	reloaded, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	usr, _ := reloaded.Get("boss")
	if !verifyPassword("old-password", usr.PasswordHash) {
		t.Fatal("old password lost after refused reset")
	}
	// A follower's synced replica is refused: the leader owns the table.
	synced := newMemoryUserStore()
	synced.synced = true
	if err := synced.ResetPasswordByName("boss", "new-password"); err != errAccountsSynced {
		t.Fatalf("synced reset: %v", err)
	}
}
