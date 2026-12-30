// Package win32 provides the minimal Win32 bindings needed by tadaima using only
// the Go standard library (no cgo, no external modules).
package win32

import (
	"errors"
	"syscall"
	"unsafe"

	"tadaima/internal/logx"
)

const (
	ERROR_ALREADY_EXISTS   = 183
	ERROR_FILE_NOT_FOUND   = 2
	GENERIC_READ           = 0x80000000
	GENERIC_WRITE          = 0x40000000
	OPEN_EXISTING          = 3
	FILE_ATTRIBUTE_NORMAL  = 0x80
	FILE_FLAG_OVERLAPPED   = 0x40000000
	SW_SHOWNORMAL          = 1
	WAIT_OBJECT_0          = 0
	WAIT_ABANDONED         = 0x00000080
	WAIT_TIMEOUT           = 0x00000102
	SW_HIDE                = 0
	HWND_MESSAGE           = ^uintptr(2) // (HWND)-3
	WM_NULL                = 0x0000
	WM_DESTROY             = 0x0002
	WM_LBUTTONDBLCLK       = 0x0203
	WM_RBUTTONUP           = 0x0205
	WM_USER                = 0x0400
	WM_APP                 = 0x8000
	WM_TRAYICON            = WM_USER + 1
	WM_APP_COMMAND         = WM_APP + 1
	WS_POPUP               = 0x80000000
	WS_EX_TOOLWINDOW       = 0x00000080
	NIF_MESSAGE            = 0x00000001
	NIF_ICON               = 0x00000002
	NIF_TIP                = 0x00000004
	NIF_INFO               = 0x00000010
	NIM_ADD                = 0x00000000
	NIM_MODIFY             = 0x00000001
	NIM_DELETE             = 0x00000002
	NIIF_INFO              = 0x00000001
	NIIF_ERROR             = 0x00000003
	MF_STRING              = 0x00000000
	MF_SEPARATOR           = 0x00000800
	MF_CHECKED             = 0x00000008
	MF_UNCHECKED           = 0x00000000
	MF_POPUP               = 0x00000010
	MF_DISABLED            = 0x00000002
	TPM_RIGHTBUTTON        = 0x0002
	TPM_RETURNCMD          = 0x0100
	MSGFLT_ALLOW           = 1
	LR_DEFAULTCOLOR        = 0x0001
	HKEY_CURRENT_USER      = 0x80000001
	HKEY_LOCAL_MACHINE     = 0x80000002
	KEY_QUERY_VALUE        = 0x0001
	KEY_SET_VALUE          = 0x0002
	KEY_READ               = 0x20019
	KEY_WRITE              = 0x20006
	REG_SZ                 = 1
	REG_MULTI_SZ           = 7
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procCreateFileW             = kernel32.NewProc("CreateFileW")
	procCreateMutexW            = kernel32.NewProc("CreateMutexW")
	procWaitForSingleObject     = kernel32.NewProc("WaitForSingleObject")
	procGetLastError            = kernel32.NewProc("GetLastError")
	procGetCurrentProcessId     = kernel32.NewProc("GetCurrentProcessId")
	procCloseHandle             = kernel32.NewProc("CloseHandle")
	procMoveFileW               = kernel32.NewProc("MoveFileW")
	procDeleteFileW             = kernel32.NewProc("DeleteFileW")
	procRegisterClassExW        = user32.NewProc("RegisterClassExW")
	procCreateWindowExW         = user32.NewProc("CreateWindowExW")
	procDefWindowProcW          = user32.NewProc("DefWindowProcW")
	procGetMessageW             = user32.NewProc("GetMessageW")
	procTranslateMessage        = user32.NewProc("TranslateMessage")
	procDispatchMessageW        = user32.NewProc("DispatchMessageW")
	procPostMessageW            = user32.NewProc("PostMessageW")
	procPostQuitMessage         = user32.NewProc("PostQuitMessage")
	procDestroyWindow           = user32.NewProc("DestroyWindow")
	procSetForegroundWindow     = user32.NewProc("SetForegroundWindow")
	procGetCursorPos            = user32.NewProc("GetCursorPos")
	procCreatePopupMenu         = user32.NewProc("CreatePopupMenu")
	procAppendMenuW             = user32.NewProc("AppendMenuW")
	procTrackPopupMenu          = user32.NewProc("TrackPopupMenu")
	procDestroyMenu             = user32.NewProc("DestroyMenu")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procRegisterWindowMessageW  = user32.NewProc("RegisterWindowMessageW")
	procChangeWindowMessageFilterEx = user32.NewProc("ChangeWindowMessageFilterEx")
	procMessageBoxW             = user32.NewProc("MessageBoxW")
	procShellNotifyIconW        = shell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW           = shell32.NewProc("ShellExecuteW")
	procRegOpenKeyExW           = advapi32.NewProc("RegOpenKeyExW")
	procRegCreateKeyExW         = advapi32.NewProc("RegCreateKeyExW")
	procRegSetValueExW          = advapi32.NewProc("RegSetValueExW")
	procRegQueryValueExW        = advapi32.NewProc("RegQueryValueExW")
	procRegDeleteValueW         = advapi32.NewProc("RegDeleteValueW")
	procRegCloseKey             = advapi32.NewProc("RegCloseKey")
)

func UTF16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}

// callErr extracts the Win32 error captured by LazyProc.Call. GetLastError is
// not reliable when called later from Go because runtime syscalls may clobber it.
func callErr(err error) error {
	if e, ok := err.(syscall.Errno); ok && e != 0 {
		return e
	}
	if err != nil && err != syscall.EINVAL {
		return err
	}
	return errors.New("win32 call failed")
}

func lastErrno() syscall.Errno {
	r, _, _ := procGetLastError.Call()
	return syscall.Errno(r)
}

// CloseHandle closes a Win32 handle.
func CloseHandle(h syscall.Handle) error {
	r, _, err := procCloseHandle.Call(uintptr(h))
	if r == 0 {
		return callErr(err)
	}
	return nil
}

// CurrentProcessID returns the PID for Discord's SET_ACTIVITY command.
func CurrentProcessID() uint32 {
	r, _, _ := procGetCurrentProcessId.Call()
	return uint32(r)
}

// AcquireSingleton creates a per-user named mutex. When another instance
// already owns the name, it briefly waits for that instance to exit instead
// of giving up right away: the self-updater relaunches the new executable
// while the old process is still shutting down, and without the wait the
// fresh instance silently exited — leaving the old one's tray icon behind
// as a dead ghost. An abandoned mutex (previous owner died) passes
// ownership to us; a timeout means a genuine second instance is running.
func AcquireSingleton(name string) (syscall.Handle, bool, error) {
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(UTF16(name))))
	if h == 0 {
		return 0, false, err
	}
	if e, ok := err.(syscall.Errno); ok && e == ERROR_ALREADY_EXISTS {
		r, _, _ := procWaitForSingleObject.Call(h, uintptr(10_000))
		if r != WAIT_OBJECT_0 && r != WAIT_ABANDONED {
			_, _, _ = procCloseHandle.Call(h)
			return 0, false, nil
		}
		// WAIT_ABANDONED: the previous owner exited while holding the mutex
		// (self-update handoff) — ownership passed to us, keep running.
		return syscall.Handle(h), true, nil
	}
	return syscall.Handle(h), true, nil
}

// OpenNamedPipe opens a Win32 named pipe synchronously (CreateFileW), which
// syscall.Open cannot do on Windows.
func OpenNamedPipe(path string) (syscall.Handle, error) {
	r, _, err := procCreateFileW.Call(
		uintptr(unsafe.Pointer(UTF16(path))),
		GENERIC_READ|GENERIC_WRITE,
		0,
		0,
		OPEN_EXISTING,
		FILE_ATTRIBUTE_NORMAL|FILE_FLAG_OVERLAPPED,
		0,
	)
	if r == uintptr(syscall.InvalidHandle) {
		return 0, callErr(err)
	}
	return syscall.Handle(r), nil
}

// MoveFile renames a file or directory.
func MoveFile(from, to string) error {
	r, _, err := procMoveFileW.Call(uintptr(unsafe.Pointer(UTF16(from))), uintptr(unsafe.Pointer(UTF16(to))))
	if r == 0 {
		return callErr(err)
	}
	return nil
}

// DeleteFile removes a file.
func DeleteFile(path string) error {
	r, _, err := procDeleteFileW.Call(uintptr(unsafe.Pointer(UTF16(path))))
	if r == 0 {
		return callErr(err)
	}
	return nil
}

// OpenURL launches a URL or local file in the user's default application.
func OpenURL(target string) error {
	r, _, err := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(UTF16("open"))),
		uintptr(unsafe.Pointer(UTF16(target))), 0, 0, SW_SHOWNORMAL)
	if r <= 32 {
		return callErr(err)
	}
	return nil
}

// OpenApp launches an executable with the given parameter string (unlike
// OpenURL, which can only hand a single target to the default handler).
// Used for browser URLs such as chrome://extensions that no web page can
// open and no OS protocol handler exists for.
func OpenApp(target, params string) error {
	r, _, err := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(UTF16("open"))),
		uintptr(unsafe.Pointer(UTF16(target))), uintptr(unsafe.Pointer(UTF16(params))), 0, SW_SHOWNORMAL)
	if r <= 32 {
		return callErr(err)
	}
	return nil
}

// AppPath resolves an executable through the App Paths registry
// (e.g. "chrome.exe" -> "C:\Program Files\Google\Chrome\Application\chrome.exe").
// Chrome, Edge and Brave all register there; HKCU (per-user installs) wins.
func AppPath(exe string) (string, bool) {
	const subkey = `Software\Microsoft\Windows\CurrentVersion\App Paths`
	roots := []uintptr{HKEY_CURRENT_USER, HKEY_LOCAL_MACHINE}
	for _, root := range roots {
		var key uintptr
		r, _, _ := procRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(UTF16(subkey+`\`+exe))),
			0, KEY_QUERY_VALUE, uintptr(unsafe.Pointer(&key)))
		if r != 0 {
			continue
		}
		buf := make([]uint16, 1024)
		n := uint32(len(buf))
		var typ uint32
		r, _, _ = procRegQueryValueExW.Call(key, uintptr(unsafe.Pointer(UTF16(""))), 0,
			uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
		procRegCloseKey.Call(key)
		if r != 0 || n == 0 {
			continue
		}
		p := syscall.UTF16ToString(buf[:n/2])
		if p != "" {
			return p, true
		}
	}
	return "", false
}

// MessageModal shows a small informational Win32 dialog.
func MessageModal(title, text string) {
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(UTF16(text))),
		uintptr(unsafe.Pointer(UTF16(title))), 0x40)
}

// LoadIconFromICO extracts a BMP/DIB frame from an embedded .ico byte slice and
// turns it into an HICON suitable for the system tray.
func LoadIconFromICO(data []byte, preferredSize int) (uintptr, error) {
	if len(data) < 6 {
		return 0, errors.New("ico too short")
	}
	count := int(uint16(data[4]) | uint16(data[5])<<8)
	bestOffset, bestSize, bestScore := 0, 0, -1
	for i := 0; i < count; i++ {
		e := 6 + 16*i
		if e+16 > len(data) {
			break
		}
		w := int(data[e])
		h := int(data[e+1])
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		size := int(uint32(data[e+8]) | uint32(data[e+9])<<8 | uint32(data[e+10])<<16 | uint32(data[e+11])<<24)
		off := int(uint32(data[e+12]) | uint32(data[e+13])<<8 | uint32(data[e+14])<<16 | uint32(data[e+15])<<24)
		if off < 0 || size <= 0 || off+size > len(data) {
			continue
		}
		score := -abs(w - preferredSize)
		if w == preferredSize {
			score += 1000
		}
		if score > bestScore {
			bestScore, bestOffset, bestSize = score, off, size
		}
	}
	if bestSize == 0 {
		return 0, errors.New("no valid ico frame")
	}
	h, _, err := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&data[bestOffset])), uintptr(bestSize),
		1, 0x00030000, 0, 0, LR_DEFAULTCOLOR)
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// SetRunKey adds or removes this executable from the per-user Run key.
func SetRunKey(valueName, executablePath string, enable bool, log *logx.Logger) error {
	log.Enter(valueName, executablePath, enable)
	defer log.Leave()
	const subkey = `Software\Microsoft\Windows\CurrentVersion\Run`
	var key uintptr
	r, _, err := procRegOpenKeyExW.Call(HKEY_CURRENT_USER, uintptr(unsafe.Pointer(UTF16(subkey))),
		0, KEY_SET_VALUE, uintptr(unsafe.Pointer(&key)))
	if r != 0 {
		return errnoOr(err, r)
	}
	defer procRegCloseKey.Call(key)

	if !enable {
		r, _, err = procRegDeleteValueW.Call(key, uintptr(unsafe.Pointer(UTF16(valueName))))
		if r != 0 && syscall.Errno(r) != ERROR_FILE_NOT_FOUND {
			return errnoOr(err, r)
		}
		log.Info("HKCU Run value %q removed", valueName)
		return nil
	}
	command := `"` + executablePath + `"`
	bytes, _ := syscall.UTF16FromString(command)
	size := uintptr(len(bytes) * 2)
	r, _, err = procRegSetValueExW.Call(key, uintptr(unsafe.Pointer(UTF16(valueName))), 0,
		REG_SZ, uintptr(unsafe.Pointer(&bytes[0])), size)
	if r != 0 {
		return errnoOr(err, r)
	}
	log.Info("HKCU Run value %q set to %s", valueName, command)
	return nil
}

// GetRunKey reports whether valueName is present in the per-user Run key.
func GetRunKey(valueName string) (string, bool) {
	const subkey = `Software\Microsoft\Windows\CurrentVersion\Run`
	var key uintptr
	r, _, _ := procRegOpenKeyExW.Call(HKEY_CURRENT_USER, uintptr(unsafe.Pointer(UTF16(subkey))),
		0, KEY_READ, uintptr(unsafe.Pointer(&key)))
	if r != 0 {
		return "", false
	}
	defer procRegCloseKey.Call(key)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	var typ uint32
	r, _, _ = procRegQueryValueExW.Call(key, uintptr(unsafe.Pointer(UTF16(valueName))), 0,
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r != 0 || n == 0 {
		return "", false
	}
	return syscall.UTF16ToString(buf[:n/2]), true
}

func errnoOr(err error, code uintptr) error {
	if err != nil && err != syscall.EINVAL {
		return err
	}
	return syscall.Errno(code)
}
