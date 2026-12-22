//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"hyperidm/internal/engine"
)

//go:embed assets/icon32.png
var trayIcon32PNG []byte

//go:embed assets/icon48.png
var trayIcon48PNG []byte

var (
	shell32                    = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenuEx       = user32.NewProc("TrackPopupMenuEx")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procSetMenuDefaultItem     = user32.NewProc("SetMenuDefaultItem")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procCreateIconFromResource = user32.NewProc("CreateIconFromResourceEx")
	procLoadIconW              = user32.NewProc("LoadIconW")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procSendMessageW           = user32.NewProc("SendMessageW")
	procSetWindowLongPtrW      = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW        = user32.NewProc("CallWindowProcW")

	trayMu              sync.Mutex
	globalTray          *winTray
	trayWndProcOnce     sync.Once
	trayWndProcCallback uintptr
)

const (
	nimAdd    uint32 = 0x00000000
	nimModify uint32 = 0x00000001
	nimDelete uint32 = 0x00000002

	nifMessage uint32 = 0x00000001
	nifIcon    uint32 = 0x00000002
	nifTip     uint32 = 0x00000004
	nifInfo    uint32 = 0x00000010

	niifInfo uint32 = 0x00000001

	wmNull          uintptr = 0x0000
	wmDestroy       uintptr = 0x0002
	wmClose         uintptr = 0x0010
	wmSetIcon       uintptr = 0x0080
	wmContextMenu   uint32  = 0x007B
	wmLButtonUp     uint32  = 0x0202
	wmLButtonDblClk uint32  = 0x0203
	wmRButtonUp     uint32  = 0x0205
	wmApp           uintptr = 0x8000

	wmTrayIcon      uintptr = wmApp + 101
	wmTrayUpdateTip uintptr = wmApp + 102
	wmTrayBalloon   uintptr = wmApp + 103
	wmTrayStop      uintptr = wmApp + 104

	mfString    uintptr = 0x00000000
	mfGrayed    uintptr = 0x00000001
	mfDisabled  uintptr = 0x00000002
	mfChecked   uintptr = 0x00000008
	mfPopup     uintptr = 0x00000010
	mfSeparator uintptr = 0x00000800

	tpmLeftAlign   uintptr = 0x0000
	tpmRightButton uintptr = 0x0002
	tpmBottomAlign uintptr = 0x0020
	tpmReturnCmd   uintptr = 0x0100

	wsOverlapped uintptr = 0x00000000
	iconSmall    uintptr = 0
	iconBig      uintptr = 1
	idiApp       uintptr = 32512

	trayIconUID uint32 = 1
)

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     uintptr
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type winTray struct {
	mgr               *engine.Manager
	onOpen            func()
	onAddURL          func()
	onExit            func()
	hwnd              atomic.Uintptr
	hIcon             uintptr
	hIconOwned        bool
	taskbarCreatedMsg uint32
	stopOnce          sync.Once
	doneCh            chan struct{}
	balloonOnce       sync.Once

	stateMu      sync.Mutex
	pendingTip   string
	balloonTitle string
	balloonText  string
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u16, err := windows.UTF16FromString(s)
	if err != nil {
		dst[0] = 0
		return
	}
	if len(u16) >= len(dst) {
		copy(dst[:len(dst)-1], u16[:len(dst)-1])
		dst[len(dst)-1] = 0
		return
	}
	copy(dst, u16)
	dst[len(u16)-1] = 0
}

func loadEmbeddedHICON(pngData []byte, size int) (uintptr, bool) {
	if len(pngData) > 0 {
		h, _, _ := procCreateIconFromResource.Call(
			uintptr(unsafe.Pointer(&pngData[0])),
			uintptr(len(pngData)),
			1,          // TRUE: icon (not cursor)
			0x00030000, // required Win32 version value
			uintptr(size),
			uintptr(size),
			0,
		)
		if h != 0 {
			return h, true
		}
	}
	h, _, _ := procLoadIconW.Call(0, idiApp)
	return h, false
}

func startWinTray(mgr *engine.Manager, onOpen, onAddURL, onExit func()) *winTray {
	t := &winTray{
		mgr:      mgr,
		onOpen:   onOpen,
		onAddURL: onAddURL,
		onExit:   onExit,
		doneCh:   make(chan struct{}),
	}

	trayWndProcOnce.Do(func() {
		trayWndProcCallback = windows.NewCallback(trayWndProc)
	})

	trayMu.Lock()
	globalTray = t
	trayMu.Unlock()

	readyCh := make(chan struct{})
	go t.runLoop(readyCh)
	<-readyCh
	return t
}

func (t *winTray) runLoop(readyCh chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(t.doneCh)
	defer func() {
		trayMu.Lock()
		if globalTray == t {
			globalTray = nil
		}
		trayMu.Unlock()
	}()

	var hInstance windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &hInstance)

	className, err := windows.UTF16PtrFromString("HyperIDMTrayWindow")
	if err != nil {
		close(readyCh)
		return
	}
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   trayWndProcCallback,
		HInstance:     hInstance,
		LpszClassName: className,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	if tbName, err := windows.UTF16PtrFromString("TaskbarCreated"); err == nil {
		msgID, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbName)))
		t.taskbarCreatedMsg = uint32(msgID)
	}

	winName, _ := windows.UTF16PtrFromString("HyperIDM Tray")
	// Use a hidden top-level WS_OVERLAPPED window (not HWND_MESSAGE) so TaskbarCreated broadcasts arrive.
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winName)),
		wsOverlapped,
		0, 0, 0, 0,
		0, 0,
		uintptr(hInstance),
		0,
	)
	if hwnd == 0 {
		close(readyCh)
		return
	}
	t.hwnd.Store(hwnd)

	t.hIcon, t.hIconOwned = loadEmbeddedHICON(trayIcon32PNG, 32)
	t.addIcon(hwnd)

	close(readyCh)
	go t.tooltipLoop()

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	t.deleteIcon(hwnd)
	t.hwnd.Store(0)
	if t.hIconOwned && t.hIcon != 0 {
		_, _, _ = procDestroyIcon.Call(t.hIcon)
		t.hIcon = 0
		t.hIconOwned = false
	}
}

func (t *winTray) tooltipText() string {
	snap := t.mgr.Snapshot()
	return formatTrayTooltip(snap.ActiveCount, snap.QueuedCount, snap.GlobalSpeed, snap.Settings.Port)
}

func (t *winTray) addIcon(hwnd uintptr) {
	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              trayIconUID,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: uint32(wmTrayIcon),
		HIcon:            t.hIcon,
	}
	copyUTF16(nid.SzTip[:], t.tooltipText())
	_, _, _ = procShellNotifyIconW.Call(uintptr(nimAdd), uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) updateIconTip(hwnd uintptr, tip string) {
	nid := notifyIconDataW{
		CbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:   hwnd,
		UID:    trayIconUID,
		UFlags: nifTip,
	}
	copyUTF16(nid.SzTip[:], clampRunes(tip, maxTrayTooltipRunes))
	_, _, _ = procShellNotifyIconW.Call(uintptr(nimModify), uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) sendBalloon(hwnd uintptr, title, text string) {
	nid := notifyIconDataW{
		CbSize:      uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:        hwnd,
		UID:         trayIconUID,
		UFlags:      nifInfo,
		DwInfoFlags: niifInfo,
	}
	copyUTF16(nid.SzInfoTitle[:], clampRunes(title, 63))
	copyUTF16(nid.SzInfo[:], clampRunes(text, 255))
	_, _, _ = procShellNotifyIconW.Call(uintptr(nimModify), uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) deleteIcon(hwnd uintptr) {
	nid := notifyIconDataW{
		CbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:   hwnd,
		UID:    trayIconUID,
	}
	_, _, _ = procShellNotifyIconW.Call(uintptr(nimDelete), uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) tooltipLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	lastTip := ""
	for {
		select {
		case <-t.doneCh:
			return
		case <-ticker.C:
			hwnd := t.hwnd.Load()
			if hwnd == 0 {
				continue
			}
			tip := t.tooltipText()
			if tip == lastTip {
				continue
			}
			lastTip = tip
			t.stateMu.Lock()
			t.pendingTip = tip
			t.stateMu.Unlock()
			_, _, _ = procPostMessageW.Call(hwnd, wmTrayUpdateTip, 0, 0)
		}
	}
}

func (t *winTray) ShowMinimizedBalloonOnce() {
	t.balloonOnce.Do(func() {
		hwnd := t.hwnd.Load()
		if hwnd == 0 {
			return
		}
		t.stateMu.Lock()
		t.balloonTitle = "HyperIDM Running in Background"
		t.balloonText = "HyperIDM is minimized to the system tray. Right-click the tray icon for quick actions or to exit."
		t.stateMu.Unlock()
		_, _, _ = procPostMessageW.Call(hwnd, wmTrayBalloon, 0, 0)
	})
}

func (t *winTray) Stop() {
	t.stopOnce.Do(func() {
		if hwnd := t.hwnd.Load(); hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmTrayStop, 0, 0)
		}
		select {
		case <-t.doneCh:
		case <-time.After(2 * time.Second):
		}
	})
}

func appendMenuString(hMenu uintptr, flags uintptr, id uintptr, label string) {
	p, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	_, _, _ = procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(p)))
}

func (t *winTray) showContextMenu(hwnd uintptr) {
	snap := t.mgr.Snapshot()
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendMenuString(hMenu, mfString, uintptr(trayCmdOpen), "Open HyperIDM")
	_, _, _ = procSetMenuDefaultItem.Call(hMenu, uintptr(trayCmdOpen), 0)
	appendMenuString(hMenu, mfString, uintptr(trayCmdAddURL), "Add Download URL...")
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)

	statusLabel := formatTrayStatusLabel(snap.ActiveCount, snap.QueuedCount, snap.GlobalSpeed, snap.Settings.Port)
	appendMenuString(hMenu, mfString|mfGrayed|mfDisabled, uintptr(trayCmdStatusInfo), statusLabel)

	pauseFlags := mfString
	if snap.ActiveCount == 0 && snap.QueuedCount == 0 {
		pauseFlags |= mfGrayed | mfDisabled
	}
	appendMenuString(hMenu, pauseFlags, uintptr(trayCmdPauseAll), "Pause All Downloads")
	appendMenuString(hMenu, mfString, uintptr(trayCmdResumeAll), "Resume All Downloads")
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)

	speedSub, _, _ := procCreatePopupMenu.Call()
	if speedSub != 0 {
		matchedPreset := false
		for _, preset := range traySpeedPresets {
			flags := mfString
			if preset.BytesPerSec == 0 {
				if !snap.Settings.SpeedLimitEnabled || snap.Settings.GlobalSpeedLimitBPS <= 0 {
					flags |= mfChecked
					matchedPreset = true
				}
			} else if snap.Settings.SpeedLimitEnabled && snap.Settings.GlobalSpeedLimitBPS == preset.BytesPerSec {
				flags |= mfChecked
				matchedPreset = true
			}
			appendMenuString(speedSub, flags, uintptr(preset.ID), preset.Label)
		}
		if snap.Settings.SpeedLimitEnabled && snap.Settings.GlobalSpeedLimitBPS > 0 && !matchedPreset {
			customLabel := fmt.Sprintf("Custom (%s)", formatTraySpeed(snap.Settings.GlobalSpeedLimitBPS))
			appendMenuString(speedSub, mfString|mfChecked|mfGrayed|mfDisabled, uintptr(trayCmdSpeedCustom), customLabel)
		}
		appendMenuString(hMenu, mfPopup, speedSub, "Speed Limit")
	}

	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	closeFlags := mfString
	if snap.Settings.CloseToTray {
		closeFlags |= mfChecked
	}
	appendMenuString(hMenu, closeFlags, uintptr(trayCmdToggleCloseToTray), "Close to System Tray")
	appendMenuString(hMenu, mfString, uintptr(trayCmdExit), "Exit HyperIDM")

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)

	cmd, _, _ := procTrackPopupMenuEx.Call(
		hMenu,
		tpmRightButton|tpmLeftAlign|tpmBottomAlign|tpmReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		hwnd,
		0,
	)
	_, _, _ = procPostMessageW.Call(hwnd, wmNull, 0, 0)

	chosen := uint32(cmd)
	if chosen == 0 {
		return
	}
	go t.handleMenuCommand(chosen)
}

func (t *winTray) handleMenuCommand(cmd uint32) {
	switch cmd {
	case trayCmdOpen:
		if t.onOpen != nil {
			t.onOpen()
		}
	case trayCmdAddURL:
		if t.onAddURL != nil {
			t.onAddURL()
		}
	case trayCmdPauseAll:
		_ = t.mgr.BulkAction("pause_all", nil, false)
	case trayCmdResumeAll:
		_ = t.mgr.BulkAction("resume_all", nil, false)
	case trayCmdToggleCloseToTray:
		s := t.mgr.Snapshot().Settings
		s.CloseToTray = !s.CloseToTray
		t.mgr.UpdateSettings(s)
	case trayCmdExit:
		if t.onExit != nil {
			t.onExit()
		}
	default:
		for _, preset := range traySpeedPresets {
			if cmd == preset.ID {
				_ = t.mgr.SetSpeedLimit(preset.BytesPerSec > 0, preset.BytesPerSec, "")
				return
			}
		}
	}
}

func trayWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	trayMu.Lock()
	t := globalTray
	trayMu.Unlock()

	if t != nil {
		if t.taskbarCreatedMsg != 0 && msg == uintptr(t.taskbarCreatedMsg) {
			t.addIcon(hwnd)
			return 0
		}
		switch msg {
		case wmTrayUpdateTip:
			t.stateMu.Lock()
			tip := t.pendingTip
			t.stateMu.Unlock()
			if tip != "" {
				t.updateIconTip(hwnd, tip)
			}
			return 0
		case wmTrayBalloon:
			t.stateMu.Lock()
			title := t.balloonTitle
			text := t.balloonText
			t.stateMu.Unlock()
			if title != "" || text != "" {
				t.sendBalloon(hwnd, title, text)
			}
			return 0
		case wmTrayStop:
			t.deleteIcon(hwnd)
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		case wmTrayIcon:
			ev := uint32(lParam & 0xFFFF)
			switch ev {
			case wmLButtonUp, wmLButtonDblClk:
				if t.onOpen != nil {
					go t.onOpen()
				}
			case wmRButtonUp, wmContextMenu:
				t.showContextMenu(hwnd)
			}
			return 0
		}
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}
