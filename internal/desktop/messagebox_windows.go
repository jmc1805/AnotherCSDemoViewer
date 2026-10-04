package desktop

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	mbIconInformation = 0x00000040
	mbTopMost         = 0x00040000
)

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	procMessageBoxW = user32.NewProc("MessageBoxW")
)

// ShowMessageBox blocks on a modal message box and reports that it showed one.
// This IS the app's lifetime in the no-window fallback: a packaged build is
// linked -H windowsgui, so there is no console to keep open and no Ctrl+C to
// press - closing the box is how the user stops the server.
func ShowMessageBox(title, msg string) bool {
	t, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	m, err := windows.UTF16PtrFromString(msg)
	if err != nil {
		return false
	}
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)),
		mbIconInformation|mbTopMost)
	return true
}
