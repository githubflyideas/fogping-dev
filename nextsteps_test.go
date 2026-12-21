package main

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

func TestPrintNextStepsSpoonFeeds(t *testing.T) {
	capture := func(cfg *Config, users map[string]string, localOnly bool) string {
		var buf bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(prev) })
		printNextSteps(cfg, users, localOnly)
		return buf.String()
	}

	// A plain first start: no login, not localhost.
	out := capture(defaultConfig(), nil, false)
	for _, want := range []string{
		"./fogping user=admin passwd=change-me",
		"FOGPING_PASSWD=change-me ./fogping user=admin",
		"./fogping --localhost",
		"./fogping help",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("first start: next steps missing %q in:\n%s", want, out)
		}
	}

	// A start that has a login already: no login lines, only the help pointer.
	out = capture(defaultConfig(), map[string]string{"admin": "a-long-password"}, false)
	if strings.Contains(out, "set a login") {
		t.Errorf("with a login: next steps still offer one:\n%s", out)
	}
	if !strings.Contains(out, "./fogping help") {
		t.Errorf("with a login: next steps missing the help pointer:\n%s", out)
	}

	// Localhost: no login lines, only the help pointer.
	out = capture(defaultConfig(), nil, true)
	if strings.Contains(out, "set a login") || strings.Contains(out, "passwd=change-me") {
		t.Errorf("localhost: next steps offer a login line:\n%s", out)
	}
	if !strings.Contains(out, "./fogping help") {
		t.Errorf("localhost: next steps missing the help pointer:\n%s", out)
	}
}
