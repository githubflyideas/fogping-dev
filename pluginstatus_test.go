package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// savePluginState restores the recorded plugin state after a test, so the
// global record does not leak between tests.
func savePluginState(t *testing.T) {
	t.Helper()
	pluginState.RLock()
	enabled, dir, loaded, rejected, note :=
		pluginState.enabled, pluginState.dir, pluginState.loaded, pluginState.rejected, pluginState.note
	pluginState.RUnlock()
	t.Cleanup(func() { recordPluginState(enabled, dir, loaded, rejected, note) })
}

// pluginsAPI is a mux with a login, plus a session cookie for it.
func pluginsAPI(t *testing.T) (http.Handler, string) {
	t.Helper()
	old := loginFailDelay
	loginFailDelay = 0
	t.Cleanup(func() { loginFailDelay = old })
	s, err := NewStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	run := NewRunner(ProbeCfg{Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	h := newMux(&Config{LocalOnly: true, RetentionDays: 93, HotDays: 2}, s, run,
		map[string]string{"admin": "pw"})
	w := apiCall(h, "POST", "/api/login", `{"user":"admin","pass":"pw"}`, "", "")
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "fogping_session" {
			return h, c.Value
		}
	}
	t.Fatal("login set no session cookie")
	return nil, ""
}

func getPlugins(t *testing.T, h http.Handler, session string) pluginStatus {
	t.Helper()
	w := apiCall(h, "GET", "/api/plugins", "", session, "")
	if w.Code != 200 {
		t.Fatalf("GET /api/plugins: %d %s", w.Code, w.Body)
	}
	var st pluginStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body)
	}
	return st
}

// The three states the UI must tell apart: installed but --probes off,
// loaded, and refused with a reason.
func TestPluginsAPIStates(t *testing.T) {
	savePluginState(t)
	h, session := pluginsAPI(t)

	// The status is behind the session, like the rest of the API.
	if w := apiCall(h, "GET", "/api/plugins", "", "", ""); w.Code != 401 {
		t.Fatalf("no session: %d, want 401", w.Code)
	}

	// Off, with plugins on disk: installed is listed, nothing is loaded.
	root := t.TempDir()
	for _, name := range []string{"dns", "ldap"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(root, "afile"), nil, 0o644)
	noteProbesDisabled(root)
	st := getPlugins(t, h, session)
	if st.Enabled || st.Dir != root || len(st.Loaded) != 0 || len(st.Rejected) != 0 ||
		strings.Join(st.Installed, ",") != "dns,ldap" || len(st.Official) != 5 {
		t.Fatalf("disabled state: %+v", st)
	}
	if st.Official[0].Type != "dns" || st.Official[0].DefaultPort != 53 ||
		st.Official[4].Type != "traceroute" || st.Official[4].DefaultPort != 0 {
		t.Fatalf("official list: %+v", st.Official)
	}

	// On, one good plugin: loaded and installed both name it.
	ok := `echo '{"protocol":"fogping-probe/1","error":"x"}'`
	plugin(t, root, "word", `{"protocol":"fogping-probe/1","type":"word","label":"WORD",
		"labels":{"zh":"词"},"icon":"plug","uses_port":true,"default_port":1234,"options":[]}`, ok, 0o755)
	if got := loadProbes(root); len(got) != 1 || got[0] != "word" {
		t.Fatalf("loaded %v", got)
	}
	st = getPlugins(t, h, session)
	if !st.Enabled || strings.Join(st.Loaded, ",") != "word" ||
		strings.Join(st.Installed, ",") != "dns,ldap,word" || st.Note != "" {
		t.Fatalf("loaded state: %+v", st)
	}
	// The dns/ldap directories hold no manifest, so they were refused.
	if len(st.Rejected) != 2 || st.Rejected[0].Name != "dns" || st.Rejected[0].Reason == "" {
		t.Fatalf("rejected: %+v", st.Rejected)
	}

	// On, a plugin the manifest rules refuse: the reason says why.
	root2 := t.TempDir()
	plugin(t, root2, "badicon", `{"protocol":"fogping-probe/1","type":"badicon","label":"X","icon":"rocket"}`, ok, 0o755)
	loadProbes(root2)
	st = getPlugins(t, h, session)
	if !st.Enabled || len(st.Loaded) != 0 || len(st.Rejected) != 1 ||
		st.Rejected[0].Name != "badicon" || !strings.Contains(st.Rejected[0].Reason, "icon") {
		t.Fatalf("rejected state: %+v", st)
	}

	// On, but the directory is not there: the note explains.
	loadProbes(filepath.Join(root2, "missing"))
	st = getPlugins(t, h, session)
	if !st.Enabled || len(st.Installed) != 0 || !strings.Contains(st.Note, "does not exist") {
		t.Fatalf("missing-dir state: %+v", st)
	}
}

// A plugin target left with port 0 gets the manifest's default_port; an
// explicit port is kept, and probe-types carries the display fields.
func TestPluginDefaultPort(t *testing.T) {
	savePluginState(t)
	root := t.TempDir()
	plugin(t, root, "word", `{"protocol":"fogping-probe/1","type":"word","label":"WORD",
		"labels":{"zh":"词"},"icon":"plug","uses_port":true,"default_port":1234,"options":[]}`,
		`echo '{"protocol":"fogping-probe/1","error":"x"}'`, 0o755)
	loadProbes(root)

	tg := TargetCfg{Type: "word", Host: "h"}
	if err := normalizeTarget(&tg); err != nil || tg.Port != 1234 {
		t.Fatalf("port 0: %+v %v, want port 1234", tg, err)
	}
	tg = TargetCfg{Type: "word", Host: "h", Port: 99}
	if err := normalizeTarget(&tg); err != nil || tg.Port != 99 {
		t.Fatalf("explicit port: %+v %v, want port 99", tg, err)
	}
	tg = TargetCfg{Type: "word", Host: "h", Port: -1}
	if err := normalizeTarget(&tg); err == nil {
		t.Fatalf("negative port accepted: %+v", tg)
	}

	for _, pt := range probeTypes() {
		if pt.Type == "word" {
			if !pt.Plugin || pt.Icon != "plug" || pt.DefaultPort != 1234 || pt.Labels["zh"] != "词" {
				t.Fatalf("probeTypes word: %+v", pt)
			}
			return
		}
		if pt.Plugin {
			t.Fatalf("built-in %s marked as plugin", pt.Type)
		}
	}
	t.Fatal("word not in probeTypes")
}

// A script prober whose interpreter is absent is refused at load time with
// the runtime named, and its type is not offered. A script whose
// interpreter exists, and a compiled prober, load as before.
func TestMissingRuntimeRefusedAtLoad(t *testing.T) {
	savePluginState(t)
	root := t.TempDir()
	plugin(t, root, "noruby", "", `echo hi`, 0o755)
	// Point the script at an interpreter no machine has.
	probe := filepath.Join(root, "noruby", "probe")
	if err := os.WriteFile(probe, []byte("#!/usr/bin/env fogping-no-such-runtime\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plugin(t, root, "withsh", "", `echo '{"protocol":"fogping-probe/1","error":"x"}'`, 0o755)
	if got := loadProbes(root); len(got) != 1 || got[0] != "withsh" {
		t.Fatalf("loaded %v, want only withsh", got)
	}
	if _, ok := proberFor("noruby"); ok {
		t.Fatal("noruby type offered despite missing runtime")
	}
	st := currentPluginStatus()
	if len(st.Rejected) != 1 || st.Rejected[0].Name != "noruby" ||
		st.Rejected[0].Runtime != "fogping-no-such-runtime" ||
		!strings.Contains(st.Rejected[0].Reason, "missing runtime") {
		t.Fatalf("rejected: %+v", st.Rejected)
	}
	// An absolute interpreter path that does not exist is named by its base.
	if err := os.WriteFile(probe, []byte("#!/opt/nope/ruby\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inspectProbe(filepath.Join(root, "noruby")); err == nil ||
		!strings.Contains(err.Error(), "missing runtime: ruby") {
		t.Fatalf("absolute interpreter: %v", err)
	}
	// No #! line: a compiled prober needs no runtime.
	if err := os.WriteFile(probe, []byte("\x7fELF-not-really"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inspectProbe(filepath.Join(root, "noruby")); err != nil {
		t.Fatalf("compiled prober refused: %v", err)
	}
}

// A script prober whose interpreter is present but older than the
// manifest's minimum is refused at load time, versions named; one that
// meets the minimum loads.
func TestOldRuntimeRefusedAtLoad(t *testing.T) {
	savePluginState(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	// A fake interpreter that reports an old version.
	fake := filepath.Join(root, "fakeruby")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'ruby 2.0.0p0 (fake)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"protocol":"fogping-probe/1","type":"oldruby","label":"X",` +
		`"runtime":{"interpreter":"fakeruby","min":"2.5","recommended":"4.0"},"options":[]}`
	plugin(t, root, "oldruby", manifest, `echo hi`, 0o755)
	probe := filepath.Join(root, "oldruby", "probe")
	if err := os.WriteFile(probe, []byte("#!"+fake+"\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := loadProbes(root); len(got) != 0 {
		t.Fatalf("loaded %v, want none", got)
	}
	st := currentPluginStatus()
	if len(st.Rejected) != 1 || st.Rejected[0].Runtime != "fakeruby" ||
		st.Rejected[0].RuntimeFound != "2.0.0" || st.Rejected[0].RuntimeMin != "2.5" ||
		st.Rejected[0].RuntimeRecommended != "4.0" ||
		!strings.Contains(st.Rejected[0].Reason, "runtime too old") {
		t.Fatalf("rejected: %+v", st.Rejected)
	}
	// Same interpreter, minimum it meets: loads.
	manifest = strings.Replace(manifest, `"min":"2.5"`, `"min":"2.0"`, 1)
	if err := os.WriteFile(filepath.Join(root, "oldruby", "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadProbes(root); len(got) != 1 || got[0] != "oldruby" {
		t.Fatalf("loaded %v, want oldruby", got)
	}
}
