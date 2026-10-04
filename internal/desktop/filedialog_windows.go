// filedialog_windows.go - the native Open File / Select Folder dialogs behind
// settings.html's "Browse…" buttons, i.e. desktop.py's DesktopApi._pick.
//
// WHY THIS IS HAND-ROLLED RATHER THAN A LIBRARY. GO_MIGRATION.md's Spike A
// recommended github.com/harryjph/go-common-file-dialog. Verified on a real
// Windows machine during Phase 7, neither half of that recommendation works as
// written:
//
//   - harryjph/go-common-file-dialog cannot be required at all: its go.mod
//     still declares the upstream path (github.com/harry1453/...), so `go get
//     github.com/harryjph/...` is refused for a path mismatch.
//   - upstream harry1453/go-common-file-dialog v1.2.0 crashes on a current Go.
//     It calls syscall.Syscall with an nargs one lower than the number of
//     arguments it then passes (nargs 0 for Release, 1 for Show/SetFolder/
//     SetTitle, which all take `this` plus one). That was harmless while
//     Windows' Syscall ignored nargs; modern Go slices the argument list by it,
//     so SetFolder reaches IFileDialog::SetFolder with a garbage IShellItem
//     and the process dies with an access violation. Reproduced: a folder
//     picker with DialogConfig.Folder set faults in setFolder every time. The
//     harryjph fork exists precisely to move it to syscall.SyscallN.
//
// So the COM calls are made here directly. The cost is this file; the gain is
// that the desktop build needs no module that cannot be fetched and no module
// that is already broken, and golang.org/x/sys is not a new dependency - the
// WebView2 binding brings it.
//
// All of it is the documented IFileOpenDialog flow: CoCreateInstance ->
// SetOptions/SetTitle/SetFileTypes/SetFolder -> Show -> GetResult ->
// IShellItem::GetDisplayName(SIGDN_FILESYSPATH).

package desktop

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32                  = windows.NewLazySystemDLL("ole32.dll")
	shell32                = windows.NewLazySystemDLL("shell32.dll")
	procCoCreateInstance   = ole32.NewProc("CoCreateInstance")
	procSHCreateItemFromPN = shell32.NewProc("SHCreateItemFromParsingName")

	clsidFileOpenDialog = windows.GUID{Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidFileOpenDialog = windows.GUID{Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}
	iidShellItem = windows.GUID{Data1: 0x43826D1E, Data2: 0xE718, Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE}}
)

const (
	clsctxInprocServer = 0x1

	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosFileMustExist   = 0x00001000

	sigdnFileSysPath = 0x80058000

	// HRESULT_FROM_WIN32(ERROR_CANCELLED) - the user closed the dialog. Not an
	// error: desktop.py's picker returns None for it and the page leaves the
	// field alone.
	hrCancelled = 0x800704C7
)

// IFileDialog's vtable slots, in declaration order: IUnknown (3), then
// IModalWindow::Show, then IFileDialog's own. Only the ones used are named.
const (
	slotRelease      = 2
	slotShow         = 3
	slotSetFileTypes = 4
	slotSetOptions   = 9
	slotGetOptions   = 10
	slotSetFolder    = 12
	slotSetTitle     = 17
	slotGetResult    = 20

	// IShellItem: IUnknown (3), BindToHandler, GetParent, GetDisplayName.
	slotGetDisplayName = 5
)

// comObject is any COM interface pointer: a pointer to a pointer to its vtable.
// 64 slots is comfortably past IFileOpenDialog's 29 and is never indexed past
// the named constants above.
type comObject struct{ vtbl *[64]uintptr }

func (o *comObject) call(slot int, args ...uintptr) uintptr {
	all := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	r, _, _ := syscall.SyscallN(o.vtbl[slot], all...)
	return r
}

// filterSpec is COMDLG_FILTERSPEC.
type filterSpec struct{ name, spec *uint16 }

// exeFilters matches desktop.py's pick_file file_types on Windows.
var exeFilters = [][2]string{{"Programs (*.exe)", "*.exe"}, {"All files (*.*)", "*.*"}}

// showOpenDialog runs one IFileOpenDialog. `start` is where it opens (the
// folder of whatever the field holds - see StartDir); "" means the platform's
// own last location. It returns "" for a cancelled dialog, which is
// DesktopApi._pick's `if not r: return None`.
func showOpenDialog(pickFolder bool, title, start string, owner uintptr) (string, error) {
	// COM apartments are per thread, and so is the modal dialog's own message
	// loop. Without this a goroutine could be moved between the CoInitializeEx
	// and the Show.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// Already-initialised is not an error here (RPC_E_CHANGED_MODE is, and is
	// equally not ours to fix); the dialog only needs *an* apartment.
	_ = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)

	var dlg *comObject
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidFileOpenDialog)), 0,
		clsctxInprocServer, uintptr(unsafe.Pointer(&iidFileOpenDialog)), uintptr(unsafe.Pointer(&dlg)))
	if hr != 0 || dlg == nil {
		return "", fmt.Errorf("CoCreateInstance(FileOpenDialog): 0x%x", hr)
	}
	defer dlg.call(slotRelease)

	var opts uint32
	dlg.call(slotGetOptions, uintptr(unsafe.Pointer(&opts)))
	opts |= fosForceFileSystem | fosFileMustExist
	if pickFolder {
		opts |= fosPickFolders
	}
	dlg.call(slotSetOptions, uintptr(opts))

	if title != "" {
		if t, err := windows.UTF16PtrFromString(title); err == nil {
			dlg.call(slotSetTitle, uintptr(unsafe.Pointer(t)))
		}
	}
	if !pickFolder {
		specs := make([]filterSpec, 0, len(exeFilters))
		for _, f := range exeFilters {
			n, err1 := windows.UTF16PtrFromString(f[0])
			s, err2 := windows.UTF16PtrFromString(f[1])
			if err1 == nil && err2 == nil {
				specs = append(specs, filterSpec{n, s})
			}
		}
		if len(specs) > 0 {
			dlg.call(slotSetFileTypes, uintptr(len(specs)), uintptr(unsafe.Pointer(&specs[0])))
		}
	}
	if start != "" {
		if p, err := windows.UTF16PtrFromString(start); err == nil {
			var item *comObject
			hr, _, _ := procSHCreateItemFromPN.Call(uintptr(unsafe.Pointer(p)), 0,
				uintptr(unsafe.Pointer(&iidShellItem)), uintptr(unsafe.Pointer(&item)))
			if hr == 0 && item != nil {
				dlg.call(slotSetFolder, uintptr(unsafe.Pointer(item)))
				item.call(slotRelease)
			}
		}
	}

	switch hr := dlg.call(slotShow, owner); hr {
	case 0:
	case hrCancelled:
		return "", nil
	default:
		return "", fmt.Errorf("IFileDialog::Show: 0x%x", hr)
	}

	var item *comObject
	if hr := dlg.call(slotGetResult, uintptr(unsafe.Pointer(&item))); hr != 0 || item == nil {
		return "", fmt.Errorf("IFileDialog::GetResult: 0x%x", hr)
	}
	defer item.call(slotRelease)

	var wide *uint16
	if hr := item.call(slotGetDisplayName, sigdnFileSysPath, uintptr(unsafe.Pointer(&wide))); hr != 0 {
		return "", fmt.Errorf("IShellItem::GetDisplayName: 0x%x", hr)
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(wide))
	return windows.UTF16PtrToString(wide), nil
}
