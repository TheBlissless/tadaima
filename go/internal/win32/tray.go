package win32

import (
	"sync"
	"syscall"
	"unsafe"

	"tadaima/internal/logx"
)

// MenuItem describes one row of the tray context menu. Non-empty Children
// turns the row into a submenu.
type MenuItem struct {
	ID        uint16
	Label     string
	Checked   bool
	Disabled  bool
	Separator bool
	Children  []MenuItem
}

const CmdDoubleClick uint16 = 0xFFFF

// Tray owns the hidden Win32 message window and Shell_NotifyIcon icon.
type Tray struct {
	hwnd                 uintptr
	nid                  NOTIFYICONDATAW
	iconEnabled          uintptr
	iconDisabled         uintptr
	taskbarCreatedMsg    uint32
	menuProvider         func() []MenuItem
	onCommand            func(uint16)
	log                  *logx.Logger
	wmProcCallback       uintptr

	mu sync.Mutex // serializes nid access: notify runs on several threads
}

// NOTIFYICONDATAW layout matches the x64 Win32 ABI (976 bytes).
type NOTIFYICONDATAW struct {
	CbSize           uint32
	Hwnd             uintptr
	UID              uint32
	Flags            uint32
	CallbackMessage  uint32
	HIcon            uintptr
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	Version          uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GuidItem         [16]byte
	BalloonIcon      uintptr
}

type WNDCLASSEXW struct {
	CbSize        uint32
	Style         uint32
	WndProc       uintptr
	ClsExtra      int32
	WndExtra      int32
	Instance      uintptr
	Icon          uintptr
	Cursor        uintptr
	Background    uintptr
	MenuName      *uint16
	ClassName     *uint16
	IconSm        uintptr
}

type POINT struct {
	X, Y int32
}

type MSG struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      POINT
	LPrivate uint32
}

const trayClassName = "TadaimaTrayWindowClass"

// NewTray creates the hidden window and registers the tray icon.
func NewTray(title string, enabledICO, disabledICO []byte, menuProvider func() []MenuItem,
	onCommand func(uint16), log *logx.Logger) (*Tray, error) {
	log.Enter(title)
	defer log.Leave()

	t := &Tray{
		menuProvider: menuProvider,
		onCommand:    onCommand,
		log:          log,
	}

	var err error
	t.iconEnabled, err = LoadIconFromICO(enabledICO, 32)
	if err != nil {
		return nil, err
	}
	t.iconDisabled, err = LoadIconFromICO(disabledICO, 32)
	if err != nil {
		return nil, err
	}
	t.wmProcCallback = syscall.NewCallback(t.wndProc)

	wc := WNDCLASSEXW{
		CbSize:    uint32(unsafe.Sizeof(WNDCLASSEXW{})),
		WndProc:   t.wmProcCallback,
		ClassName: UTF16(trayClassName),
	}
	_, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if e, ok := regErr.(syscall.Errno); ok && e != 0 && e != 1410 { // ERROR_CLASS_ALREADY_EXISTS
		return nil, regErr
	}

	hwnd, _, err := procCreateWindowExW.Call(
		WS_EX_TOOLWINDOW,
		uintptr(unsafe.Pointer(UTF16(trayClassName))),
		uintptr(unsafe.Pointer(UTF16("tadaima"))),
		WS_POPUP, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		return nil, callErr(err)
	}
	t.hwnd = hwnd
	msgID, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(UTF16("TaskbarCreated"))))
	t.taskbarCreatedMsg = uint32(msgID)

	// If the process ever runs elevated (e.g. the installer was run as
	// administrator), UIPI silently drops the shell's messages to our
	// window — the icon would show but clicks would never arrive. Explicitly
	// allow the tray callback and TaskbarCreated broadcasts through.
	procChangeWindowMessageFilterEx.Call(hwnd, WM_TRAYICON, MSGFLT_ALLOW, 0)
	if t.taskbarCreatedMsg != 0 {
		procChangeWindowMessageFilterEx.Call(hwnd, uintptr(t.taskbarCreatedMsg), MSGFLT_ALLOW, 0)
	}

	t.nid = NOTIFYICONDATAW{
		CbSize:          uint32(unsafe.Sizeof(NOTIFYICONDATAW{})),
		Hwnd:            hwnd,
		UID:             1,
		Flags:           NIF_ICON | NIF_MESSAGE | NIF_TIP,
		CallbackMessage: WM_TRAYICON,
		HIcon:           t.iconEnabled,
	}
	t.setTip(title)
	t.notify(NIM_ADD)
	log.Info("tray window created hwnd=0x%x taskbar_msg=0x%x", hwnd, t.taskbarCreatedMsg)
	return t, nil
}

func (t *Tray) setTip(text string) {
	copy(t.nid.Tip[:], UTF16Slice(text, len(t.nid.Tip)))
}

// UTF16Slice encodes s into at most max runes as UTF-16 code units.
func UTF16Slice(s string, max int) []uint16 {
	u, _ := syscall.UTF16FromString(s)
	if len(u) > max {
		u = u[:max]
		u[max-1] = 0
	}
	return u
}

func (t *Tray) notify(msg uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.notifyLocked(msg)
}

// notifyLocked sends a Shell_NotifyIconW message; the caller must hold mu.
func (t *Tray) notifyLocked(msg uint32) {
	r, _, err := procShellNotifyIconW.Call(uintptr(msg), uintptr(unsafe.Pointer(&t.nid)))
	if r == 0 {
		t.log.Error("Shell_NotifyIconW(msg=%d) failed: %v", msg, callErr(err))
	}
}

// SetState updates the tray icon and tooltip to reflect enabled/disabled.
func (t *Tray) SetState(enabled bool, title string) {
	t.log.Enter(enabled, title)
	defer t.log.Leave()
	t.mu.Lock()
	if enabled {
		t.nid.HIcon = t.iconEnabled
	} else {
		t.nid.HIcon = t.iconDisabled
	}
	t.setTip(title)
	t.mu.Unlock()
	t.notify(NIM_MODIFY)
}

// Balloon shows a short tray notification.
func (t *Tray) Balloon(title, text string, isError bool) {
	t.log.Enter(title, text, isError)
	defer t.log.Leave()
	t.mu.Lock()
	t.nid.Flags = NIF_ICON | NIF_MESSAGE | NIF_TIP | NIF_INFO
	copy(t.nid.Info[:], UTF16Slice(text, len(t.nid.Info)))
	copy(t.nid.InfoTitle[:], UTF16Slice(title, len(t.nid.InfoTitle)))
	if isError {
		t.nid.InfoFlags = NIIF_ERROR
	} else {
		t.nid.InfoFlags = NIIF_INFO
	}
	t.notifyLocked(NIM_MODIFY)
	t.nid.Info[0] = 0
	t.nid.InfoTitle[0] = 0
	t.nid.InfoFlags = 0
	t.nid.Flags = NIF_ICON | NIF_MESSAGE | NIF_TIP
	t.mu.Unlock()
}

// RemoveIcon removes the tray icon. Needed when the process exits without
// going through the normal message-loop shutdown (the updater relaunches
// the app via os.Exit, which would otherwise leak the icon as a ghost).
func (t *Tray) RemoveIcon() {
	t.log.Enter()
	defer t.log.Leave()
	t.notify(NIM_DELETE)
}

// PostCommand wakes the tray message loop from another goroutine.
func (t *Tray) PostCommand(id uint16) {
	t.log.Step("tray.PostCommand(id=%d)", id)
	_, _, _ = procPostMessageW.Call(t.hwnd, WM_APP_COMMAND, uintptr(id), 0)
}

// Stop posts WM_DESTROY; the window procedure removes the tray icon.
func (t *Tray) Stop() {
	t.log.Enter()
	defer t.log.Leave()
	_, _, _ = procPostMessageW.Call(t.hwnd, WM_DESTROY, 0, 0)
}

// Run executes the Win32 message loop on the calling goroutine.
func (t *Tray) Run() {
	t.log.Enter()
	defer t.log.Leave()
	var msg MSG
	for {
		r, _, err := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if r == 0 {
			t.log.Info("tray message loop exiting (WM_QUIT)")
			return
		}
		if r == ^uintptr(0) {
			t.log.Err("GetMessageW", err)
			return
		}
		t.log.Trace("win32 msg=0x%x hwnd=0x%x wparam=%d lparam=%d", msg.Message, msg.Hwnd, msg.WParam, msg.LParam)
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (t *Tray) wndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	if message == WM_TRAYICON {
		ev := uint32(lParam & 0xFFFF)
		t.log.Trace("tray callback event=0x%x", ev)
		switch ev {
		case WM_LBUTTONDBLCLK:
			t.dispatch(CmdDoubleClick)
		case WM_RBUTTONUP:
			t.showMenu()
		}
		return 0
	}
	if message == WM_APP_COMMAND {
		t.dispatch(uint16(wParam & 0xFFFF))
		return 0
	}
	if t.taskbarCreatedMsg != 0 && message == t.taskbarCreatedMsg {
		t.log.Info("TaskbarCreated received, restoring tray icon")
		t.notify(NIM_ADD)
		return 0
	}
	if message == WM_DESTROY {
		t.notify(NIM_DELETE)
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

// dispatch runs a tray command. Commands can block for seconds (opening the
// dashboard shells out, "Check for updates" hits GitHub) — running them on
// the message-loop thread froze the tray, so double-click and right-click
// stopped registering until the call returned. Handle them off-thread.
func (t *Tray) dispatch(cmd uint16) {
	t.log.Enter(cmd)
	defer t.log.Leave()
	if t.onCommand == nil {
		return
	}
	onCommand := t.onCommand
	go onCommand(cmd)
}

func (t *Tray) showMenu() {
	t.log.Enter()
	defer t.log.Leave()
	if t.menuProvider == nil || t.onCommand == nil {
		return
	}
	menu := t.buildMenu(t.menuProvider())
	if menu == 0 {
		return
	}
	var pt POINT
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(t.hwnd)

	r, _, err := procTrackPopupMenu.Call(menu, TPM_RIGHTBUTTON|TPM_RETURNCMD,
		uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	if r == 0 {
		t.log.Err("TrackPopupMenu", err)
	} else {
		t.log.Trace("menu command selected: %d", r)
		t.dispatch(uint16(r))
	}
	_, _, _ = procDestroyMenu.Call(menu)
	_, _, _ = procPostMessageW.Call(t.hwnd, WM_NULL, 0, 0)
}

func (t *Tray) buildMenu(items []MenuItem) uintptr {
	t.log.Enter("items=%d", len(items))
	defer t.log.Leave()
	menu, _, err := procCreatePopupMenu.Call()
	if menu == 0 {
		t.log.Err("CreatePopupMenu", err)
		return 0
	}
	for _, it := range items {
		if it.Separator {
			_, _, _ = procAppendMenuW.Call(menu, MF_SEPARATOR, 0, 0)
			continue
		}
		if len(it.Children) > 0 {
			sub := t.buildMenu(it.Children)
			if sub != 0 {
				_, _, _ = procAppendMenuW.Call(menu, MF_POPUP, sub, uintptr(unsafe.Pointer(UTF16(it.Label))))
			}
			continue
		}
		flags := uintptr(MF_STRING)
		if it.Checked {
			flags |= MF_CHECKED
		} else {
			flags |= MF_UNCHECKED
		}
		if it.Disabled {
			flags |= MF_DISABLED
		}
		_, _, _ = procAppendMenuW.Call(menu, flags, uintptr(it.ID), uintptr(unsafe.Pointer(UTF16(it.Label))))
	}
	return menu
}
