package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The optional display fields (icon, labels, default_port, and the option
// labels/placeholder/unit) validate like the rest of the manifest, and a
// manifest from before they existed still parses.
func TestManifestDisplayFields(t *testing.T) {
	full := `{"protocol":"fogping-probe/1","type":"dns","label":"DNS",
		"labels":{"zh":"DNS 域名","pt-BR":"DNS"},"icon":"globe",
		"uses_port":true,"default_port":53,
		"options":[{"key":"query","label":"Name","labels":{"zh":"名称"},
			"kind":"string","placeholder":"example.com","unit":"ms"}]}`
	m, err := parseManifest([]byte(full))
	if err != nil {
		t.Fatalf("full manifest: %v", err)
	}
	if m.Icon != "globe" || m.DefaultPort != 53 || m.Labels["zh"] == "" ||
		m.Options[0].Placeholder != "example.com" || m.Options[0].Unit != "ms" ||
		m.Options[0].Labels["zh"] == "" {
		t.Fatalf("parsed %+v / %+v", m, m.Options[0])
	}
	// An old manifest, none of the new fields: still accepted, zero values.
	old := `{"protocol":"fogping-probe/1","type":"dns","label":"DNS","uses_port":true,"options":[]}`
	if m, err := parseManifest([]byte(old)); err != nil || m.Icon != "" || m.DefaultPort != 0 || m.Labels != nil {
		t.Fatalf("old manifest: %+v %v", m, err)
	}

	bad := []struct{ name, manifest, code string }{
		{"unknown icon", `{"protocol":"fogping-probe/1","type":"x","label":"X","icon":"rocket"}`, codeBadIcon},
		{"labels bad key", `{"protocol":"fogping-probe/1","type":"x","label":"X","labels":{"ZH!":"X"}}`, codeBadLabel},
		{"labels empty value", `{"protocol":"fogping-probe/1","type":"x","label":"X","labels":{"zh":" "}}`, codeBadLabel},
		{"labels too long", `{"protocol":"fogping-probe/1","type":"x","label":"X","labels":{"zh":"` + strings.Repeat("x", 17) + `"}}`, codeBadLabel},
		{"default_port too big", `{"protocol":"fogping-probe/1","type":"x","label":"X","uses_port":true,"default_port":65536}`, codeBadDefaultPort},
		{"default_port negative", `{"protocol":"fogping-probe/1","type":"x","label":"X","uses_port":true,"default_port":-1}`, codeBadDefaultPort},
		{"default_port without uses_port", `{"protocol":"fogping-probe/1","type":"x","label":"X","default_port":53}`, codeBadDefaultPort},
		{"option labels bad key", `{"protocol":"fogping-probe/1","type":"x","label":"X","options":[{"key":"a","label":"A","kind":"string","labels":{"english":"A"}}]}`, codeBadLabel},
		{"option labels too long", `{"protocol":"fogping-probe/1","type":"x","label":"X","options":[{"key":"a","label":"A","kind":"string","labels":{"zh":"` + strings.Repeat("x", 65) + `"}}]}`, codeBadLabel},
		{"placeholder too long", `{"protocol":"fogping-probe/1","type":"x","label":"X","options":[{"key":"a","label":"A","kind":"string","placeholder":"` + strings.Repeat("x", 129) + `"}]}`, codeBadValue},
		{"unit too long", `{"protocol":"fogping-probe/1","type":"x","label":"X","options":[{"key":"a","label":"A","kind":"int","unit":"` + strings.Repeat("x", 17) + `"}]}`, codeBadValue},
		{"runtime bad name", `{"protocol":"fogping-probe/1","type":"x","label":"X","runtime":{"interpreter":"/usr/bin/python3"}}`, codeBadRuntime},
		{"runtime bad min", `{"protocol":"fogping-probe/1","type":"x","label":"X","runtime":{"interpreter":"python3","min":"3.x"}}`, codeBadRuntime},
		{"runtime recommended older", `{"protocol":"fogping-probe/1","type":"x","label":"X","runtime":{"interpreter":"python3","min":"3.8","recommended":"3.6"}}`, codeBadRuntime},
		{"unit control char", "{\"protocol\":\"fogping-probe/1\",\"type\":\"x\",\"label\":\"X\",\"options\":[{\"key\":\"a\",\"label\":\"A\",\"kind\":\"int\",\"unit\":\"m\\ns\"}]}", codeBadValue},
	}
	for _, c := range bad {
		if _, err := parseManifest([]byte(c.manifest)); errCode(err) != c.code {
			t.Errorf("%s: got %v (code %q), want %q", c.name, err, errCode(err), c.code)
		}
	}
	// default_port 0 is always fine, with or without uses_port.
	for _, s := range []string{
		`{"protocol":"fogping-probe/1","type":"x","label":"X","default_port":0}`,
		`{"protocol":"fogping-probe/1","type":"x","label":"X","uses_port":true,"default_port":65535}`,
	} {
		if _, err := parseManifest([]byte(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

// The five official manifests and the official list the status API serves
// describe the same probers, and every label is translated.
func TestOfficialManifests(t *testing.T) {
	langs := []string{"zh", "ja", "es", "ar", "fr", "ru"}
	if len(officialPlugins) != 5 {
		t.Fatalf("officialPlugins has %d entries, want 5", len(officialPlugins))
	}
	for _, off := range officialPlugins {
		raw, err := os.ReadFile(filepath.Join("plugins", off.Type, manifestFile))
		if err != nil {
			t.Fatal(err)
		}
		m, err := parseManifest(raw)
		if err != nil {
			t.Errorf("%s manifest: %v", off.Type, err)
			continue
		}
		if (m.Runtime == nil) != (off.Runtime == nil) ||
			(m.Runtime != nil && *m.Runtime != *off.Runtime) {
			t.Errorf("%s: manifest runtime %+v != official %+v", off.Type, m.Runtime, off.Runtime)
		}
		if m.Type != off.Type || m.Label != off.Label || m.Icon != off.Icon || m.DefaultPort != off.DefaultPort {
			t.Errorf("%s: manifest {%s %s %s %d} != official {%s %s %s %d}",
				off.Type, m.Type, m.Label, m.Icon, m.DefaultPort,
				off.Type, off.Label, off.Icon, off.DefaultPort)
		}
		for _, l := range langs {
			if m.Labels[l] == "" {
				t.Errorf("%s: no %s label", off.Type, l)
			}
			for _, o := range m.Options {
				if o.Labels[l] == "" {
					t.Errorf("%s option %s: no %s label", off.Type, o.Key, l)
				}
			}
		}
	}
}
