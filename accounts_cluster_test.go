package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The leader's account table replaces a follower's whole, the replica is
// read-only, and leaving/promotion keeps the table and its version going.
func TestAccountsSyncReplaceAndPromote(t *testing.T) {
	dir := t.TempDir()
	leader, err := openUserStore(filepath.Join(dir, "leader-users.json"))
	if err != nil {
		t.Fatal(err)
	}
	admin, err := leader.Create("boss", "BossPass123", roleAdmin, nil)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := leader.Create("viewer", "ViewerPass123", roleReadonly, nil)
	if err != nil {
		t.Fatal(err)
	}
	if leader.AccountsVersion() != 2 {
		t.Fatalf("leader accounts version %d, want 2", leader.AccountsVersion())
	}

	follower, err := openUserStore(filepath.Join(dir, "follower-users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := follower.Create("localonly", "LocalPass123", roleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	changed, err := follower.applySynced(leader.snapshot())
	if err != nil || !changed {
		t.Fatalf("applySynced: changed=%v err=%v", changed, err)
	}
	if _, ok := follower.Get("localonly"); ok {
		t.Fatal("rejoin/sync must overwrite the whole table: localonly survived")
	}
	if !follower.IsSynced() || follower.AccountsVersion() != 2 || follower.Count() != 2 {
		t.Fatalf("replica: synced=%v version=%d count=%d", follower.IsSynced(), follower.AccountsVersion(), follower.Count())
	}
	// The same table again is a no-op.
	if changed, err := follower.applySynced(leader.snapshot()); err != nil || changed {
		t.Fatalf("re-apply identical: changed=%v err=%v", changed, err)
	}
	// A replica refuses every local change.
	if _, err := follower.Create("x1", "XPass12345", roleReadonly, nil); !errors.Is(err, errAccountsSynced) {
		t.Fatalf("create on replica: %v", err)
	}
	if _, err := follower.Update(viewer.ID, roleAdmin, "", 0); !errors.Is(err, errAccountsSynced) {
		t.Fatalf("update on replica: %v", err)
	}
	if _, err := follower.Delete(viewer.ID, "boss", 0); !errors.Is(err, errAccountsSynced) {
		t.Fatalf("delete on replica: %v", err)
	}
	if _, err := follower.UpdatePasswordByName("viewer", "ViewerPass123", "NewPass12345"); !errors.Is(err, errAccountsSynced) {
		t.Fatalf("password change on replica: %v", err)
	}
	// A damaged table from a leader is refused whole.
	bad := leader.snapshot()
	bad.Users = append([]LocalUser{}, bad.Users...)
	bad.Users[0].PasswordHash = "not-a-hash"
	if _, err := follower.applySynced(bad); err == nil {
		t.Fatal("invalid leader table accepted")
	}
	if u, ok := follower.Get("boss"); !ok || u.ID != admin.ID {
		t.Fatal("refused table still changed the replica")
	}

	// Leader deletes the viewer; the next sync removes it here too.
	if _, err := leader.Delete(viewer.ID, "boss", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := follower.applySynced(leader.snapshot()); err != nil {
		t.Fatal(err)
	}
	if _, ok := follower.Get("viewer"); ok {
		t.Fatal("deleted-on-leader account still on follower after sync")
	}
	if follower.AccountsVersion() != 3 {
		t.Fatalf("replica version %d, want 3", follower.AccountsVersion())
	}

	// Leaving / promotion: the replica becomes this host's own table and
	// the version continues from where the leader left it.
	if err := follower.makeAuthoritative(); err != nil {
		t.Fatal(err)
	}
	if follower.IsSynced() {
		t.Fatal("still marked synced after makeAuthoritative")
	}
	if _, err := follower.Create("after", "AfterPass123", roleReadonly, nil); err != nil {
		t.Fatal(err)
	}
	if follower.AccountsVersion() != 4 {
		t.Fatalf("version after promotion+create %d, want 4 (continued, not restarted)", follower.AccountsVersion())
	}
	reloaded, err := openUserStore(filepath.Join(dir, "follower-users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.IsSynced() || reloaded.AccountsVersion() != 4 || reloaded.Count() != 2 {
		t.Fatalf("reloaded: synced=%v version=%d count=%d", reloaded.IsSynced(), reloaded.AccountsVersion(), reloaded.Count())
	}
}

// A follower signs synced accounts in, refuses account management with a
// pointer to the leader, and a leader password change or deletion ends
// the follower session once synced.
func TestFollowerAccountsGateAndSessionInvalidation(t *testing.T) {
	old := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = old })
	dir := t.TempDir()
	leader, err := openUserStore(filepath.Join(dir, "leader-users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leader.Create("boss", "BossPass123", roleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	viewer, err := leader.Create("viewer", "ViewerPass123", roleReadonly, nil)
	if err != nil {
		t.Fatal(err)
	}
	followerUsers, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := followerUsers.applySynced(leader.snapshot()); err != nil {
		t.Fatal(err)
	}
	store := newTestStore(t)
	cfg := defaultConfig()
	cfg.DataDir = dir
	cfg.Users = followerUsers
	cfg.Cluster = newFollower(clusterFile{Leader: "http://leader.example.com:8518", NodeName: "edge-1"})
	cfg.Reg = &Registration{lic: &License{Licensee: "test", Nodes: 10}} // read-only sign-in needs the key here too
	run := NewRunner(cfg.Probe, store, NewDetector(store))
	h := newMux(cfg, store, run, nil)

	adminCookie := loginCookie(t, h, "boss", "BossPass123")
	rr := apiReq(h, "GET", "/api/version", adminCookie, nil, "")
	var ver map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &ver); err != nil {
		t.Fatal(err)
	}
	if ver["managed_on_leader"] != true || ver["user_source"] != userSourceSynced || ver["cluster_role"] != roleFollower {
		t.Fatalf("follower /api/version: %v", ver)
	}
	rr = apiReq(h, "GET", "/api/users", adminCookie, nil, "")
	var list struct {
		Users           []apiUserItem `json:"users"`
		Synced          bool          `json:"synced"`
		ManagedOnLeader bool          `json:"managed_on_leader"`
		Leader          string        `json:"leader"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if !list.Synced || !list.ManagedOnLeader || list.Leader == "" || len(list.Users) != 2 || list.Users[0].Source != userSourceSynced {
		t.Fatalf("follower /api/users: %+v", list)
	}
	for _, tc := range []struct {
		method, path string
		body         map[string]string
	}{
		{"POST", "/api/users", map[string]string{"username": "newbie", "password": "NewbiePass123", "role": "readonly"}},
		{"PUT", "/api/users/2", map[string]string{"role": "admin"}},
		{"DELETE", "/api/users/2", nil},
		{"POST", "/api/me/password", map[string]string{"current_password": "BossPass123", "new_password": "BossNewPass123"}},
	} {
		rr := apiReq(h, tc.method, tc.path, adminCookie, tc.body, "")
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "leader") {
			t.Fatalf("follower %s %s: %d %s, want 403 naming the leader", tc.method, tc.path, rr.Code, rr.Body.String())
		}
	}

	// Leader changes the viewer's password; after the sync the old
	// follower session is dead and the old password no longer signs in.
	viewerCookie := loginCookie(t, h, "viewer", "ViewerPass123")
	if _, err := leader.Update(viewer.ID, "", "ViewerNewPass456", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := followerUsers.applySynced(leader.snapshot()); err != nil {
		t.Fatal(err)
	}
	if rr := apiReq(h, "GET", "/api/targets", viewerCookie, nil, ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("session after synced password change: %d, want 401", rr.Code)
	}
	viewerCookie = loginCookie(t, h, "viewer", "ViewerNewPass456")
	// Leader deletes the viewer; after the sync the session dies too.
	if _, err := leader.Delete(viewer.ID, "boss", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := followerUsers.applySynced(leader.snapshot()); err != nil {
		t.Fatal(err)
	}
	if rr := apiReq(h, "GET", "/api/targets", viewerCookie, nil, ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("session after synced deletion: %d, want 401", rr.Code)
	}
}

// The configuration pull carries the account table, and an account-only
// change busts the ETag so a follower is never told 304 past it.
func TestLeaderConfigCarriesAccountsAndETag(t *testing.T) {
	old := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = old })
	dir := t.TempDir()
	leaderUsers, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	store := newTestStore(t)
	cfg := defaultConfig()
	cfg.DataDir = dir
	cfg.Users = leaderUsers
	leader := newLeader()
	leader.users = leaderUsers
	cfg.Cluster = leader
	run := NewRunner(cfg.Probe, store, NewDetector(store))
	h := newMux(cfg, store, run, map[string]string{"rootadmin": "RootPass123"})
	if _, err := store.addNode("edge-1", sha256Hex("node-token"), time.Now(), 3); err != nil {
		t.Fatal(err)
	}
	pull := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/cluster/config", nil)
		req.Header.Set("Authorization", "Bearer node-token")
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	rr := pull("")
	if rr.Code != http.StatusOK {
		t.Fatalf("config pull: %d %s", rr.Code, rr.Body.String())
	}
	etag := rr.Header().Get("ETag")
	var cfg1 leaderConfig
	if err := json.Unmarshal(rr.Body.Bytes(), &cfg1); err != nil {
		t.Fatal(err)
	}
	if cfg1.Accounts == nil || len(cfg1.Accounts.Users) != 0 {
		t.Fatalf("config accounts: %+v", cfg1.Accounts)
	}
	if rr := pull(etag); rr.Code != http.StatusNotModified {
		t.Fatalf("unchanged pull: %d, want 304", rr.Code)
	}
	// Account-only change on the leader.
	adminCookie := loginCookie(t, h, "rootadmin", "RootPass123")
	rr = apiReq(h, "POST", "/api/users", adminCookie, map[string]string{
		"username": "boss", "password": "BossPass123", "role": "admin",
	}, "")
	if rr.Code != http.StatusCreated {
		t.Fatalf("create boss: %d %s", rr.Code, rr.Body.String())
	}
	rr = pull(etag)
	if rr.Code != http.StatusOK {
		t.Fatalf("pull after account change with old ETag: %d, want 200", rr.Code)
	}
	var cfg2 leaderConfig
	if err := json.Unmarshal(rr.Body.Bytes(), &cfg2); err != nil {
		t.Fatal(err)
	}
	if cfg2.Accounts == nil || cfg2.Accounts.Version != 1 || len(cfg2.Accounts.Users) != 1 ||
		cfg2.Accounts.Users[0].Username != "boss" || cfg2.Accounts.Users[0].PasswordHash == "" {
		t.Fatalf("config accounts after create: %+v", cfg2.Accounts)
	}
	if rr.Header().Get("ETag") == etag {
		t.Fatal("ETag did not change with the accounts version")
	}
}

// Bootstrap needs a loopback RemoteAddr, not just a local-looking Host.
func TestBootstrapRefusesRemoteWithLocalHost(t *testing.T) {
	dir := t.TempDir()
	store := newTestStore(t)
	us, err := openUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.DataDir = dir
	cfg.Users = us
	run := NewRunner(cfg.Probe, store, NewDetector(store))
	h := newMux(cfg, store, run, nil)

	body, _ := json.Marshal(map[string]string{"username": "firstadmin", "password": "FirstAdmin123", "role": "admin"})
	req := httptest.NewRequest("POST", "/api/users", bytes.NewReader(body))
	req.Host = "127.0.0.1:8518"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:8518")
	req.RemoteAddr = "203.0.113.9:54321" // remote caller, local-looking Host
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("remote bootstrap with Host 127.0.0.1: %d %s, want 403", rr.Code, rr.Body.String())
	}
	if us.HasUsers() {
		t.Fatal("remote bootstrap created an account")
	}
	// The account list is not for remote callers either, before any login.
	req = httptest.NewRequest("GET", "/api/users", nil)
	req.Host = "127.0.0.1:8518"
	req.RemoteAddr = "203.0.113.9:54321"
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("remote account list before bootstrap: %d, want 403", rr.Code)
	}
}

// A wrong command-line password pays the PBKDF2 cost, like a wrong
// users.json password, instead of answering at once.
func TestCLIWrongPasswordPaysPBKDF2(t *testing.T) {
	a := &webApp{users: map[string]string{"rootadmin": "RootPass123"}, userStore: newMemoryUserStore()}
	start := time.Now()
	if _, _, _, ok := a.checkPassword("rootadmin", "wrong-password"); ok {
		t.Fatal("wrong CLI password accepted")
	}
	if d := time.Since(start); d < 5*time.Millisecond {
		t.Fatalf("wrong CLI password answered in %v: no dummy PBKDF2", d)
	}
	if _, _, _, ok := a.checkPassword("rootadmin", "RootPass123"); !ok {
		t.Fatal("right CLI password refused")
	}
}
