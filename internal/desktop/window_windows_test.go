package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/testutil/repo"
)

// TestShimMatchesWhatTheSettingsPageProbesFor is the guard on the one part of
// this port the frontend can see. templates/settings.html is deliberately
// unchanged (GO_MIGRATION.md §2: the port must not change the frontend), so it
// still looks for pywebview's globals - and if the shim and the page ever
// disagree on a name, the Browse… buttons simply stay hidden with nothing
// logged anywhere. That silence is what this test replaces.
func TestShimMatchesWhatTheSettingsPageProbesFor(t *testing.T) {
	root := repo.Root(t)
	b, err := os.ReadFile(filepath.Join(root, "templates", "settings.html"))
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)

	// Every identifier the page reaches for on the bridge.
	for _, needed := range []string{
		"window.pywebview",
		"api.pick_folder",
		"api.pick_file",
		"pywebviewready",
	} {
		if !strings.Contains(page, needed) {
			t.Fatalf("settings.html no longer uses %q - re-check the shim against it", needed)
		}
	}
	for _, needed := range []string{
		"window.pywebview",
		"pick_file:",
		"pick_folder:",
		"pywebviewready",
	} {
		if !strings.Contains(pywebviewShim, needed) {
			t.Errorf("the shim does not provide %q, so the page would never enable its pickers", needed)
		}
	}
	// The page calls .then() on the result, so both halves must be promises;
	// Bind()'s generated function is one, and the shim must return it rather
	// than swallowing it.
	for _, wrapper := range []string{
		"return window.__cs2PickFile(",
		"return window.__cs2PickFolder(",
	} {
		if !strings.Contains(pywebviewShim, wrapper) {
			t.Errorf("the shim must return the bound promise: missing %q", wrapper)
		}
	}
}

// TestFileDialogRejectsNothingItWasNotAsked checks the pieces of the COM path
// that can be exercised with no dialog on screen. Showing one needs a user, so
// the on-screen check lives in GO_MIGRATION.md's Phase 7 notes as a manual
// verification, not here.
func TestFileDialogConstantsAreTheDocumentedOnes(t *testing.T) {
	// Transcribed from shobjidl_core.h; a wrong flag here is the difference
	// between a folder picker and a file picker, which no test that never
	// opens one would otherwise catch.
	if fosPickFolders != 0x20 || fosForceFileSystem != 0x40 || fosFileMustExist != 0x1000 {
		t.Error("FILEOPENDIALOGOPTIONS flags do not match shobjidl_core.h")
	}
	if sigdnFileSysPath != 0x80058000 {
		t.Error("SIGDN_FILESYSPATH does not match shobjidl_core.h")
	}
	if hrCancelled != 0x800704C7 {
		t.Error("HRESULT_FROM_WIN32(ERROR_CANCELLED) is 0x800704C7")
	}
	// IFileDialog's vtable is IUnknown(3) + IModalWindow::Show + its own, in
	// declaration order. Getting a slot wrong calls the wrong method through a
	// raw function pointer, which is an access violation rather than an error.
	if slotRelease != 2 || slotShow != 3 || slotSetFileTypes != 4 || slotSetOptions != 9 ||
		slotGetOptions != 10 || slotSetFolder != 12 || slotSetTitle != 17 || slotGetResult != 20 {
		t.Error("IFileDialog vtable slots do not match the interface's declaration order")
	}
	if slotGetDisplayName != 5 {
		t.Error("IShellItem::GetDisplayName is slot 5")
	}
}
