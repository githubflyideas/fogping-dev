package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The probe manifest: how any prober, in any language, tells fogping what it is.
// The standard is docs/PROBE-PROTOCOL.md and docs/probe-manifest.schema.json;
// this file is the reference implementation of its validation rules, checked by
// the shared vectors in docs/conformance.

const (
	probeProtocol    = "fogping-probe/1"
	maxManifestBytes = 64 << 10
	maxLabelLen      = 16
)

var manifestTypeRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// probeIcons are the icon names a manifest may ask the UI to show for its
// type. A fixed set, so the UI can draw every one of them; anything else is
// refused rather than silently shown as a blank.
var probeIcons = map[string]bool{
	"globe": true, "directory": true, "mail": true, "terminal": true,
	"route": true, "plug": true, "activity": true,
}

// Manifest is the declaration a prober sends. Fields fogping does not know are
// ignored, so version 1 can gain optional fields without breaking older readers.
type Manifest struct {
	Protocol string `json:"protocol"`
	Type     string `json:"type"`
	Label    string `json:"label"`
	// Labels is Label in other languages, keyed by language code ("zh",
	// "ja", ...). Optional; the UI falls back to Label.
	Labels map[string]string `json:"labels,omitempty"`
	// Icon names the picture the UI shows for this type (probeIcons).
	// Optional; empty leaves the choice to the UI.
	Icon     string `json:"icon,omitempty"`
	UsesPort bool   `json:"uses_port"`
	// DefaultPort fills a target's port when the user leaves it 0. Only
	// meaningful with UsesPort; 0 means no default.
	DefaultPort int          `json:"default_port,omitempty"`
	Options     []optionSpec `json:"options"`
}

// parseManifest decodes and validates a manifest. The error carries one of the
// standard codes (errCode).
func parseManifest(raw []byte) (*Manifest, error) {
	if len(raw) > maxManifestBytes {
		return nil, coded(codeTooLarge, "manifest is larger than %d bytes", maxManifestBytes)
	}
	if b := bytes.TrimSpace(raw); len(b) == 0 || b[0] != '{' {
		return nil, coded(codeBadProtocol, "manifest is not a JSON object")
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, coded(codeBadProtocol, "manifest is not valid: %v", err)
	}
	if err := m.validateFields(); err != nil {
		return nil, err
	}
	if err := validateLabels(m.Labels, maxLabelLen); err != nil {
		return nil, err
	}
	if err := validateSpecs(m.Options); err != nil {
		return nil, err
	}
	return &m, nil
}

// validateFields checks the manifest's own fields (not its options).
func (m *Manifest) validateFields() error {
	switch {
	case m.Protocol != probeProtocol:
		return coded(codeBadProtocol, "protocol must be %q, got %q", probeProtocol, m.Protocol)
	case !manifestTypeRe.MatchString(m.Type):
		return coded(codeBadType, "type %q must be lowercase letters, digits, - or _, starting with a letter, at most 32 characters", m.Type)
	case strings.TrimSpace(m.Label) == "" || utf8.RuneCountInString(m.Label) > maxLabelLen:
		return coded(codeBadLabel, "label must be 1-%d characters", maxLabelLen)
	case m.Icon != "" && !probeIcons[m.Icon]:
		return coded(codeBadIcon, "icon %q is not one of globe|directory|mail|terminal|route|plug|activity", m.Icon)
	case m.DefaultPort < 0 || m.DefaultPort > 65535:
		return coded(codeBadDefaultPort, "default_port must be 0 or 1-65535, got %d", m.DefaultPort)
	case m.DefaultPort != 0 && !m.UsesPort:
		return coded(codeBadDefaultPort, "default_port needs uses_port")
	}
	return nil
}
