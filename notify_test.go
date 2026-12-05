//go:build windows

package winfsp_test

import (
	"errors"
	"slices"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/winfsp/go-winfsp"
	"github.com/winfsp/go-winfsp/gofs"
)

// TestNotify mounts a file system, watches its root with
// ReadDirectoryChangesW, and checks that the changes reported through
// NotifyBegin, Notify and NotifyEnd reach the watch.
func TestNotify(t *testing.T) {
	testFS := newTestFS()
	testFS.addTestFile(`\hello.txt`, []byte(helloWorld))
	// Case-sensitive, so every name is normalized as it is.
	fspFS, err := winfsp.Mount(gofs.New(testFS), "N:", winfsp.CaseSensitive(true))
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}
	// A cleanup rather than a defer, so it runs after the watch's.
	t.Cleanup(fspFS.Unmount)

	w := watchDir(t, `N:\`, windows.FILE_NOTIFY_CHANGE_FILE_NAME|windows.FILE_NOTIFY_CHANGE_LAST_WRITE)
	if err := fspFS.NotifyBegin(5 * time.Second); err != nil {
		t.Fatalf("NotifyBegin: %v", err)
	}
	err = fspFS.Notify(
		winfsp.NotifyInfo{FileName: `\hello.txt`, Filter: windows.FILE_NOTIFY_CHANGE_LAST_WRITE, Action: windows.FILE_ACTION_MODIFIED},
		winfsp.NotifyInfo{FileName: `\added.txt`, Filter: windows.FILE_NOTIFY_CHANGE_FILE_NAME, Action: windows.FILE_ACTION_ADDED},
	)
	if endErr := fspFS.NotifyEnd(); endErr != nil {
		t.Errorf("NotifyEnd: %v", endErr)
	}
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}

	want := []change{
		{windows.FILE_ACTION_MODIFIED, "hello.txt"},
		{windows.FILE_ACTION_ADDED, "added.txt"},
	}
	// The driver reports asynchronously, and may split the changes
	// across reads of the watch.
	var got []change
	deadline := time.Now().Add(10 * time.Second)
	for len(got) < len(want) {
		got = append(got, w.next(t, time.Until(deadline))...)
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes = %v, want %v", got, want)
	}

	// Renames wait for NotifyEnd, so after it a rename goes ahead.
	if err := fspFS.NotifyBegin(0); err != nil {
		t.Fatalf("NotifyBegin with no rename in progress: %v", err)
	}
	if err := fspFS.NotifyEnd(); err != nil {
		t.Fatalf("NotifyEnd: %v", err)
	}
}

// change is one entry of a FILE_NOTIFY_INFORMATION list.
type change struct {
	action uint32
	name   string
}

// dirWatch is a ReadDirectoryChangesW watch on a directory.
type dirWatch struct {
	handle     windows.Handle
	filter     uint32
	overlapped windows.Overlapped
	// buf is uint32s, as FILE_NOTIFY_INFORMATION needs 4-byte alignment.
	buf []uint32
}

// watchDir starts watching dir, closing the watch when the test ends.
func watchDir(t *testing.T, dir string, filter uint32) *dirWatch {
	t.Helper()
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		t.Fatalf("opening %s: %v", dir, err)
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		t.Fatal(err)
	}
	w := &dirWatch{handle: h, filter: filter, buf: make([]uint32, 1024)}
	w.overlapped.HEvent = event
	t.Cleanup(func() {
		// Wait for the read to finish before its buffer can go.
		_ = windows.CancelIoEx(w.handle, &w.overlapped)
		var n uint32
		_ = windows.GetOverlappedResult(w.handle, &w.overlapped, &n, true)
		_ = windows.CloseHandle(w.handle)
		_ = windows.CloseHandle(event)
	})
	w.read(t)
	return w
}

// read starts the next asynchronous read of changes.
func (w *dirWatch) read(t *testing.T) {
	t.Helper()
	err := windows.ReadDirectoryChanges(w.handle, (*byte)(unsafe.Pointer(&w.buf[0])), uint32(4*len(w.buf)),
		false, w.filter, nil, &w.overlapped, 0)
	if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		t.Fatalf("ReadDirectoryChanges: %v", err)
	}
}

// next waits up to timeout for the pending read, returns its changes,
// and starts another read.
func (w *dirWatch) next(t *testing.T, timeout time.Duration) []change {
	t.Helper()
	if timeout < 0 {
		timeout = 0
	}
	event, err := windows.WaitForSingleObject(w.overlapped.HEvent, uint32(timeout/time.Millisecond))
	if err != nil {
		t.Fatalf("WaitForSingleObject: %v", err)
	}
	if event == uint32(windows.WAIT_TIMEOUT) {
		t.Fatal("no change notification arrived")
	}
	var n uint32
	if err := windows.GetOverlappedResult(w.handle, &w.overlapped, &n, false); err != nil {
		t.Fatalf("GetOverlappedResult: %v", err)
	}
	if err := windows.ResetEvent(w.overlapped.HEvent); err != nil {
		t.Fatal(err)
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(&w.buf[0])), 4*len(w.buf))[:n]
	var changes []change
	for off := 0; off < len(b); {
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&b[off]))
		name := unsafe.Slice(&info.FileName, info.FileNameLength/2)
		changes = append(changes, change{info.Action, windows.UTF16ToString(name)})
		if info.NextEntryOffset == 0 {
			break
		}
		off += int(info.NextEntryOffset)
	}
	w.read(t)
	return changes
}
