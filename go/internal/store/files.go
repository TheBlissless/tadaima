// Shared download-path and manifest parsing helpers for the presence
// store and the managed browser extension package.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
)

const (
	extFileMaxBytes = 4 << 10 * 1024 // any extension package file (icons, scripts)
	extMaxFiles     = 64
)

// resolveBaseURL turns a catalog entry into the HTTPS directory its files
// are downloaded from.
func resolveBaseURL(cat *Catalog, src catalogSource) (string, error) {
	base := strings.TrimSpace(src.baseURL)
	if base == "" {
		base = strings.TrimSuffix(strings.TrimSpace(cat.RawBase), "/")
		if base == "" {
			return "", errors.New("catalog has no raw_base and entry has no base_url")
		}
		if p := strings.Trim(strings.TrimSpace(src.path), "/"); p != "" {
			base += "/" + p
		}
	}
	if !strings.HasPrefix(base, "https://") {
		return "", errors.New("files must be served over HTTPS")
	}
	return strings.TrimSuffix(base, "/"), nil
}

// manifestFileList derives the complete file set of a browser extension
// from its manifest.json, so packages never list files by hand.
func manifestFileList(data []byte) ([]string, error) {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	add := func(v any) {
		s, _ := v.(string)
		if isSafeRelPath(s) {
			set[s] = true
		}
	}
	if icons, ok := m["icons"].(map[string]any); ok {
		for _, v := range icons {
			add(v)
		}
	}
	if action, ok := m["action"].(map[string]any); ok {
		if di, ok := action["default_icon"].(map[string]any); ok {
			for _, v := range di {
				add(v)
			}
		}
		add(action["default_popup"])
	}
	if bg, ok := m["background"].(map[string]any); ok {
		if sw, ok := bg["service_worker"].(string); ok {
			add(sw)
		}
		if scripts, ok := bg["scripts"].([]any); ok {
			for _, v := range scripts {
				add(v)
			}
		}
	}
	if cs, ok := m["content_scripts"].([]any); ok {
		for _, e := range cs {
			if em, ok := e.(map[string]any); ok {
				if js, ok := em["js"].([]any); ok {
					for _, v := range js {
						add(v)
					}
				}
				if css, ok := em["css"].([]any); ok {
					for _, v := range css {
						add(v)
					}
				}
			}
		}
	}
	if opts, ok := m["options_ui"].(map[string]any); ok {
		add(opts["page"])
	}
	add(m["options_page"])
	add(m["devtools_page"])
	if over, ok := m["chrome_url_overrides"].(map[string]any); ok {
		for _, v := range over {
			add(v)
		}
	}
	if side, ok := m["sidebar_action"].(map[string]any); ok {
		add(side["default_panel"])
	}
	if war, ok := m["web_accessible_resources"].([]any); ok {
		for _, e := range war {
			if em, ok := e.(map[string]any); ok {
				if res, ok := em["resources"].([]any); ok {
					for _, v := range res {
						add(v)
					}
				}
			}
		}
	}
	if locale, ok := m["default_locale"].(string); ok && locale != "" {
		add(path.Join("_locales", locale, "messages.json"))
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, errors.New("manifest references no files")
	}
	if len(out) > extMaxFiles {
		return nil, fmt.Errorf("manifest references %d files (max %d)", len(out), extMaxFiles)
	}
	return out, nil
}

// isSafeRelPath only accepts simple relative paths inside the package:
// no traversal, no absolute paths, no drive letters, no wildcards.
func isSafeRelPath(p string) bool {
	if p == "" || len(p) > 200 {
		return false
	}
	if strings.ContainsAny(p, "\\:*?\"<>|") {
		return false
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return false
	}
	base := path.Base(clean)
	if !strings.Contains(base, ".") { // every real file has an extension
		return false
	}
	return true
}
