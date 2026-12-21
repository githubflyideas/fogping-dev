package main

import "testing"

// Configuration writes are allowed only when a login is configured or bound to localhost.
func TestCanEditRule(t *testing.T) {
	for _, c := range []struct {
		login, local bool
		want         bool
	}{
		{false, false, false}, // bare public start stays read-only
		{true, false, true},   // login configured: admins may edit
		{false, true, true},   // localhost only: editable without login
		{true, true, true},
	} {
		if got := canEdit(c.login, c.local); got != c.want {
			t.Errorf("login=%v localhost=%v: canEdit=%v, want %v", c.login, c.local, got, c.want)
		}
	}
}
