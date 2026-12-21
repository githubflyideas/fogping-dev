package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func loginCookie(t *testing.T, h http.Handler, user, pass string) *http.Cookie {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"user": user, "pass": pass})
	req := httptest.NewRequest("POST", "/api/login", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:12345"
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("login %q failed: status %d body=%s", user, rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == "fogping_session" {
			return c
		}
	}
	t.Fatalf("login %q returned no session cookie", user)
	return nil
}

func apiReq(h http.Handler, method, path string, cookie *http.Cookie, body any, host string) *httptest.ResponseRecorder {
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "127.0.0.1:12345"
	if host != "" {
		req.Host = host
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != "GET" {
		if host != "" {
			req.Header.Set("Origin", "http://"+host)
		} else {
			req.Header.Set("Origin", "http://example.com")
		}
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestUsersRBACAndSelfPasswordChange(t *testing.T) {
	oldDelay := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = oldDelay })

	dir := t.TempDir()
	store, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	us, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.DataDir = dir
	cfg.Users = us
	cfg.Reg = &Registration{lic: &License{Licensee: "test", Nodes: 10}} // read-only role needs registration
	run := NewRunner(cfg.Probe, store, NewDetector(store))
	cliUsers := map[string]string{"rootadmin": "RootPass123"}
	h := newMux(cfg, store, run, cliUsers)

	adminCookie := loginCookie(t, h, "rootadmin", "RootPass123")

	// Short password (< 8 chars) rejected.
	rr := apiReq(h, "POST", "/api/users", adminCookie, map[string]string{
		"username": "viewer", "password": "short77", "role": "readonly",
	}, "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("short password: got %d, want 400", rr.Code)
	}

	// Create a readonly user as a signed-in admin.
	rr = apiReq(h, "POST", "/api/users", adminCookie, map[string]string{
		"username": "viewer", "password": "ViewerPass123", "role": "readonly",
	}, "")
	if rr.Code != http.StatusCreated {
		t.Fatalf("create viewer: got %d body=%s", rr.Code, rr.Body.String())
	}
	var created apiUserItem
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID <= 0 || created.Role != roleReadonly || created.UpdatedAt == 0 {
		t.Fatalf("unexpected created user: %+v", created)
	}

	// Duplicate against CLI user returns 409.
	rr = apiReq(h, "POST", "/api/users", adminCookie, map[string]string{
		"username": "rootadmin", "password": "AnotherPass123", "role": "admin",
	}, "")
	if rr.Code != http.StatusConflict {
		t.Fatalf("cli collision: got %d, want 409", rr.Code)
	}

	// GET /api/users returns {"users": [...]}.
	rr = apiReq(h, "GET", "/api/users", adminCookie, nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("list users: got %d", rr.Code)
	}
	var listResp struct {
		Users []apiUserItem `json:"users"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Users) != 2 {
		t.Fatalf("want 2 users (cli+local), got %d", len(listResp.Users))
	}

	// Viewer signs in on two sessions; verify readonly restrictions even when Editable=true.
	sessA := loginCookie(t, h, "viewer", "ViewerPass123")
	sessB := loginCookie(t, h, "viewer", "ViewerPass123")

	rr = apiReq(h, "GET", "/api/version", sessA, nil, "")
	var ver map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &ver)
	if ver["editable"] != false || ver["role"] != "readonly" || ver["user_source"] != "local" {
		t.Fatalf("unexpected viewer /api/version: %v", ver)
	}

	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/targets"},
		{"POST", "/api/cluster/leader"},
		{"GET", "/api/users"},
		{"POST", "/api/users"},
	} {
		rr = apiReq(h, tc.method, tc.path, sessA, map[string]string{}, "")
		if rr.Code != http.StatusForbidden {
			t.Fatalf("viewer %s %s: got %d, want 403", tc.method, tc.path, rr.Code)
		}
	}

	// Viewer changes own password via sessA -> sessA stays valid, sessB is revoked!
	rr = apiReq(h, "POST", "/api/me/password", sessA, map[string]string{
		"current_password": "ViewerPass123",
		"new_password":     "ViewerNewPass456",
	}, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("change own password: got %d body=%s", rr.Code, rr.Body.String())
	}
	if rr := apiReq(h, "GET", "/api/targets", sessA, nil, ""); rr.Code != http.StatusOK {
		t.Fatalf("current session should remain valid after self password change, got %d", rr.Code)
	}
	if rr := apiReq(h, "GET", "/api/targets", sessB, nil, ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("other session should be revoked after self password change, got %d", rr.Code)
	}

	// Admin deletes viewer -> sessA immediately revoked.
	rr = apiReq(h, "DELETE", "/api/users/1", adminCookie, nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("delete viewer: got %d body=%s", rr.Code, rr.Body.String())
	}
	if rr := apiReq(h, "GET", "/api/targets", sessA, nil, ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("deleted user session should be 401, got %d", rr.Code)
	}
}

func TestUsersLastAdminConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	us, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	a1, err := us.Create("admin1", "AdminPass111", roleAdmin, nil)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := us.Create("admin2", "AdminPass222", roleAdmin, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Two admins concurrently try to demote each other; exactly one must win.
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, errs[0] = us.Update(a2.ID, roleReadonly, "", 0)
	}()
	go func() {
		defer wg.Done()
		<-start
		_, errs[1] = us.Update(a1.ID, roleReadonly, "", 0)
	}()
	close(start)
	wg.Wait()

	okCount, conflictCount := 0, 0
	for _, e := range errs {
		if e == nil {
			okCount++
		} else if e == errLastAdmin {
			conflictCount++
		} else {
			t.Fatalf("unexpected error: %v", e)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent demotion: ok=%d conflict=%d, want 1 and 1", okCount, conflictCount)
	}

	// Remaining admin cannot be deleted either.
	admins := 0
	var lastAdmin LocalUser
	for _, u := range us.List() {
		if u.Role == roleAdmin {
			admins++
			lastAdmin = u
		}
	}
	if admins != 1 {
		t.Fatalf("want exactly 1 admin remaining, got %d", admins)
	}
	if _, err := us.Delete(lastAdmin.ID, lastAdmin.Username, 0); err != errCannotDeleteSelf {
		t.Fatalf("self-delete: got %v, want errCannotDeleteSelf", err)
	}
	if _, err := us.Delete(lastAdmin.ID, "other", 0); err != errLastAdmin {
		t.Fatalf("delete last admin: got %v, want errLastAdmin", err)
	}
}

func TestUsersLocalhostBootstrapAndStartupCheck(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	usersPath := filepath.Join(dir, "users.json")
	us, err := openUserStore(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.DataDir = dir
	cfg.Users = us
	run := NewRunner(cfg.Probe, store, NewDetector(store))
	h := newMux(cfg, store, run, nil)

	// Non-localhost bootstrap is refused.
	rr := apiReq(h, "POST", "/api/users", nil, map[string]string{
		"username": "firstadmin", "password": "FirstAdmin123", "role": "admin",
	}, "evil.example.com:8518")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-localhost bootstrap: got %d, want 403", rr.Code)
	}

	// First user cannot be readonly (unregistered, the role itself is locked).
	rr = apiReq(h, "POST", "/api/users", nil, map[string]string{
		"username": "firstviewer", "password": "FirstAdmin123", "role": "readonly",
	}, "127.0.0.1:8518")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("first user readonly: got %d, want 403", rr.Code)
	}

	// Localhost bootstrap succeeds (loopback RemoteAddr and Host).
	rr = apiReq(h, "POST", "/api/users", nil, map[string]string{
		"username": "firstadmin", "password": "FirstAdmin123", "role": "admin",
	}, "127.0.0.1:8518")
	if rr.Code != http.StatusCreated {
		t.Fatalf("localhost bootstrap: got %d body=%s", rr.Code, rr.Body.String())
	}

	// File written with 0600 permissions.
	info, err := os.Stat(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("users.json perm = %o, want 0600", perm)
	}

	// Immediately after bootstrap, unauthenticated access is blocked.
	rr = apiReq(h, "GET", "/api/targets", nil, nil, "127.0.0.1:8518")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated after bootstrap: got %d, want 401", rr.Code)
	}

	// Reload from disk: local users alone are a login, so admins may edit.
	reloaded, err := openUserStore(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.HasUsers() {
		t.Fatal("reloaded UserStore should have users")
	}
	if !canEdit(reloaded.HasUsers(), false) {
		t.Fatal("canEdit with local users should be true")
	}
}

func TestUsersFailClosedOnCorruptFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "users.json")
	if err := os.WriteFile(bad, []byte("{corrupt json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openUserStore(bad); err == nil {
		t.Fatal("expected error for corrupt users.json, got nil (fail-open!)")
	}
}

// The read-only role comes with registration: unregistered, creating or
// demoting to read-only is refused by the API, an existing read-only
// account cannot sign in (its data stays), and registering restores it.
func TestReadonlyRoleNeedsRegistration(t *testing.T) {
	oldDelay := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = oldDelay })
	dir := t.TempDir()
	store, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	us, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Create("boss", "BossPass123", roleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	viewer, err := us.Create("viewer", "ViewerPass123", roleReadonly, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.DataDir = dir
	cfg.Users = us
	run := NewRunner(cfg.Probe, store, NewDetector(store))
	h := newMux(cfg, store, run, nil)
	admin := loginCookie(t, h, "boss", "BossPass123")

	rr := apiReq(h, "POST", "/api/users", admin, map[string]string{
		"username": "v2", "password": "ViewerPass123", "role": "readonly",
	}, "")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("create readonly unregistered: got %d body=%s, want 403", rr.Code, rr.Body.String())
	}
	rr = apiReq(h, "POST", "/api/users", admin, map[string]string{
		"username": "admin2", "password": "AdminPass123",
	}, "")
	if rr.Code != http.StatusCreated {
		t.Fatalf("create admin (default role) unregistered: got %d body=%s", rr.Code, rr.Body.String())
	}
	var admin2 apiUserItem
	if err := json.Unmarshal(rr.Body.Bytes(), &admin2); err != nil || admin2.Role != roleAdmin {
		t.Fatalf("default role = %+v err=%v, want admin", admin2, err)
	}
	rr = apiReq(h, "PUT", "/api/users/"+itoa64(admin2.ID), admin, map[string]string{"role": "readonly"}, "")
	_ = viewer
	if rr.Code != http.StatusForbidden {
		t.Fatalf("demote to readonly unregistered: got %d, want 403", rr.Code)
	}
	// Existing read-only account: data kept, sign-in refused.
	b, _ := json.Marshal(map[string]string{"user": "viewer", "pass": "ViewerPass123"})
	req := httptest.NewRequest("POST", "/api/login", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:12345"
	lrr := httptest.NewRecorder()
	h.ServeHTTP(lrr, req)
	if lrr.Code != http.StatusUnauthorized {
		t.Fatalf("readonly login unregistered: got %d, want 401", lrr.Code)
	}
	if _, ok := us.Get("viewer"); !ok {
		t.Fatal("readonly account data must be kept while unregistered")
	}
	// Registering restores sign-in and creation.
	cfg.Reg = &Registration{lic: &License{Licensee: "test", Nodes: 10}}
	_ = loginCookie(t, h, "viewer", "ViewerPass123")
	rr = apiReq(h, "POST", "/api/users", admin, map[string]string{
		"username": "v2", "password": "ViewerPass123", "role": "readonly",
	}, "")
	if rr.Code != http.StatusCreated {
		t.Fatalf("create readonly registered: got %d body=%s", rr.Code, rr.Body.String())
	}
}
