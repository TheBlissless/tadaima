// Firefox ExtensionSettings policy storage on Windows. Tadaima silently
// deploys its extensions into Firefox by writing the enterprise policy that
// the official GPO/ADMX template also uses:
//
//	HKCU\Software\Policies\Mozilla\Firefox\ExtensionSettings   (REG_MULTI_SZ)
//
// The ADMX marks the policy class="Both", so the per-user hive (HKCU) is a
// fully supported location — no admin rights required. Each line of the
// value is one JSON object per add-on ID; the manager decides WHICH lines
// belong there, this file only moves them in and out of the registry.
package win32

import (
	"syscall"
	"unsafe"
)

const (
	firefoxPolicySubkey = `Software\Policies\Mozilla\Firefox`
	firefoxPolicyValue  = "ExtensionSettings"
)

// FirefoxPolicyRegistry implements the store's FirefoxRegistry against the
// per-user Windows registry.
type FirefoxPolicyRegistry struct{}

// ReadExtensionSettings returns the current policy lines. A missing value
// or key is an empty list, not an error.
func (FirefoxPolicyRegistry) ReadExtensionSettings() ([]string, error) {
	var key uintptr
	r, _, _ := procRegOpenKeyExW.Call(HKEY_CURRENT_USER,
		uintptr(unsafe.Pointer(UTF16(firefoxPolicySubkey))), 0, KEY_READ,
		uintptr(unsafe.Pointer(&key)))
	if r != 0 {
		return nil, nil // no policies at all yet
	}
	defer procRegCloseKey.Call(key)

	var typ, size uint32
	r, _, _ = procRegQueryValueExW.Call(key,
		uintptr(unsafe.Pointer(UTF16(firefoxPolicyValue))), 0,
		uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&size)))
	if r != 0 || size < 2 {
		return nil, nil // value not set
	}
	buf := make([]uint16, size/2+1)
	r, _, _ = procRegQueryValueExW.Call(key,
		uintptr(unsafe.Pointer(UTF16(firefoxPolicyValue))), 0,
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return nil, syscall.Errno(r)
	}
	data := buf[:size/2]
	switch typ {
	case REG_MULTI_SZ:
		return parseMultiSz(data), nil
	case REG_SZ:
		// Written by hand via regedit: one JSON object with any number of
		// add-on entries — kept as a single line.
		s := syscall.UTF16ToString(data)
		if s == "" {
			return nil, nil
		}
		return []string{s}, nil
	default:
		return nil, syscall.EINVAL
	}
}

// WriteExtensionSettings replaces the policy lines; an empty list removes
// the value entirely.
func (FirefoxPolicyRegistry) WriteExtensionSettings(lines []string) error {
	var key uintptr
	r, _, err := procRegCreateKeyExW.Call(HKEY_CURRENT_USER,
		uintptr(unsafe.Pointer(UTF16(firefoxPolicySubkey))), 0, 0, 0,
		KEY_WRITE, 0, uintptr(unsafe.Pointer(&key)), 0)
	if r != 0 {
		return errnoOr(err, r)
	}
	defer procRegCloseKey.Call(key)

	if len(lines) == 0 {
		r, _, err = procRegDeleteValueW.Call(key,
			uintptr(unsafe.Pointer(UTF16(firefoxPolicyValue))))
		if r != 0 && syscall.Errno(r) != ERROR_FILE_NOT_FOUND {
			return errnoOr(err, r)
		}
		return nil
	}

	buf := encodeMultiSz(lines)
	r, _, err = procRegSetValueExW.Call(key,
		uintptr(unsafe.Pointer(UTF16(firefoxPolicyValue))), 0, REG_MULTI_SZ,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2))
	if r != 0 {
		return errnoOr(err, r)
	}
	return nil
}

// parseMultiSz decodes a REG_MULTI_SZ payload: NUL-terminated UTF-16
// strings, with a final NUL terminating the whole list.
func parseMultiSz(data []uint16) []string {
	out := make([]string, 0, 4)
	for len(data) > 0 {
		s := syscall.UTF16ToString(data)
		if s == "" {
			break // list terminator
		}
		out = append(out, s)
		if len(s)+1 > len(data) {
			break
		}
		data = data[len(s)+1:]
	}
	return out
}

// encodeMultiSz builds a REG_MULTI_SZ payload from lines.
func encodeMultiSz(lines []string) []uint16 {
	var out []uint16
	for _, l := range lines {
		u, err := syscall.UTF16FromString(l) // includes the terminating NUL
		if err != nil {
			continue
		}
		out = append(out, u...)
	}
	return append(out, 0) // final list terminator
}
