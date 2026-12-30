// Firefox silent-install support. Tadaima force-installs its extensions
// into Firefox through the enterprise ExtensionSettings policy:
//
//	HKCU\Software\Policies\Mozilla\Firefox\ExtensionSettings  (REG_MULTI_SZ)
//
// Each line of the value is one JSON object mapping an add-on ID to its
// settings. The value is shared with anything else on the machine that uses
// it (a corporate policy, another tool), so every change goes through the
// pure merge helpers below: entries for OUR add-on IDs are added, updated or
// removed, and every foreign entry is preserved verbatim.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// FirefoxRegistry is the raw per-user policy storage, implemented by the
// platform layer (win32 registry on Windows, a fake in tests).
type FirefoxRegistry interface {
	// ReadExtensionSettings returns the current ExtensionSettings lines.
	// A missing value is (nil, nil).
	ReadExtensionSettings() ([]string, error)
	// WriteExtensionSettings replaces the ExtensionSettings lines.
	WriteExtensionSettings(lines []string) error
}

// firefoxPolicyLine builds one REG_MULTI_SZ entry for an add-on:
//
//	{"miruro@tadaima":{"installation_mode":"force_installed","install_url":"https://…"}}
func firefoxPolicyLine(addonID, installURL string) string {
	return fmt.Sprintf(`{"%s":{"installation_mode":"force_installed","install_url":%q}}`, addonID, installURL)
}

// mergeFirefoxPolicyLines returns the lines for a policy that force-installs
// addonID from installURL, replacing any previous entry for that add-on and
// preserving every foreign entry verbatim (unparseable lines included).
func mergeFirefoxPolicyLines(existing []string, addonID, installURL string) []string {
	out := make([]string, 0, len(existing)+1)
	for _, line := range existing {
		if firefoxLineTargets(line, addonID) {
			continue
		}
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return append(out, firefoxPolicyLine(addonID, installURL))
}

// removeFirefoxPolicyLines drops the entry for addonID, preserving foreign
// entries.
func removeFirefoxPolicyLines(existing []string, addonID string) []string {
	out := make([]string, 0, len(existing))
	for _, line := range existing {
		if firefoxLineTargets(line, addonID) {
			continue
		}
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// firefoxLineTargets reports whether a policy line configures addonID. Only
// lines that clearly name the add-on are touched; anything we cannot parse
// is left alone.
func firefoxLineTargets(line, addonID string) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &m); err != nil {
		return false
	}
	_, ours := m[addonID]
	return ours
}

func validateFirefoxSpec(f *FirefoxSpec) error {
	if f == nil {
		return nil
	}
	id := strings.TrimSpace(f.AddonID)
	if id == "" || len(id) > 100 || strings.ContainsAny(id, `\"{}`+"\x00") {
		return errors.New("unsafe firefox addon_id")
	}
	if !strings.Contains(id, "@") {
		return errors.New("firefox addon_id must be an email-style id or GUID")
	}
	if !strings.HasPrefix(f.InstallURL, "https://") {
		return errors.New("firefox install_url must use HTTPS")
	}
	return nil
}
