package winfsp

import (
	"encoding/binary"
	"runtime"
	"time"
	"unsafe"

	"github.com/pkg/errors"
	"golang.org/x/sys/windows"
)

var (
	fileSystemNotifyBegin dllProc
	fileSystemNotifyEnd   dllProc
	fileSystemNotify      dllProc
)

func init() {
	registerProc("FspFileSystemNotifyBegin", &fileSystemNotifyBegin)
	registerProc("FspFileSystemNotifyEnd", &fileSystemNotifyEnd)
	registerProc("FspFileSystemNotify", &fileSystemNotify)
}

// NotifyInfo is a change to a file or directory, reported to Windows
// with FileSystemRef.Notify.
type NotifyInfo struct {
	// FileName is the path of the file from the root of the file
	// system, such as `\dir\file.txt`. WinFSP takes a name without the
	// leading backslash as relative to the previous absolute one in the
	// same Notify call. It must be normalized: on a
	// case-sensitive file system any name is, while a case-insensitive
	// one must use the case it reports for the file from Create or
	// Open, or else the upper-cased name the file was opened with.
	FileName string

	// Filter says what changed, as FILE_NOTIFY_CHANGE_* flags from
	// golang.org/x/sys/windows, such as FILE_NOTIFY_CHANGE_FILE_NAME.
	Filter uint32

	// Action says how it changed, as one of the FILE_ACTION_* values
	// from golang.org/x/sys/windows, such as FILE_ACTION_ADDED.
	Action uint32
}

const (
	notifyInfoHeaderSize = 12 // sizeof(FSP_FSCTL_NOTIFY_INFO)
	notifyInfoAlignment  = 8  // FSP_FSCTL_DEFAULT_ALIGNMENT
)

// NotifyBegin begins notifying Windows of changes made to the file
// system other than through it, like FspFileSystemNotifyBegin. Call
// Notify for the changes, then NotifyEnd.
//
// It blocks renames on the file system until NotifyEnd, so that a file
// being reported isn't renamed meanwhile. While a rename is in
// progress, it retries for up to timeout (InfiniteTimeout waits until
// the rename is done, and 0 tries once), then returns an error that is
// windows.STATUS_CANT_WAIT, and the changes must be reported later.
//
// Don't call it from a file system operation, such as Rename, which
// would wait on itself.
func (fileSystem *FileSystemRef) NotifyBegin(timeout time.Duration) error {
	if fileSystem.fileSystem == nil {
		return errors.New("FspFileSystemNotifyBegin: the file system isn't mounted")
	}
	err := fileSystemNotifyBegin.CallStatus(
		uintptr(unsafe.Pointer(fileSystem.fileSystem)), // FileSystem
		uintptr(timeoutMillis(timeout)),                // Timeout
	)
	runtime.KeepAlive(fileSystem.fileSystem)
	if err != nil {
		return errors.Wrap(err, "FspFileSystemNotifyBegin")
	}
	return nil
}

// NotifyEnd ends notifying Windows of changes, like
// FspFileSystemNotifyEnd, and lets renames blocked by NotifyBegin go
// ahead. Call it after a NotifyBegin that succeeded, even if Notify
// failed.
func (fileSystem *FileSystemRef) NotifyEnd() error {
	if fileSystem.fileSystem == nil {
		return errors.New("FspFileSystemNotifyEnd: the file system isn't mounted")
	}
	err := fileSystemNotifyEnd.CallStatus(
		uintptr(unsafe.Pointer(fileSystem.fileSystem)), // FileSystem
	)
	runtime.KeepAlive(fileSystem.fileSystem)
	if err != nil {
		return errors.Wrap(err, "FspFileSystemNotifyEnd")
	}
	return nil
}

// Notify reports changes to Windows, like FspFileSystemNotify: the
// WinFSP kernel driver drops what it has cached of the files, and
// directory change notifications fire for them. The driver does this
// asynchronously, so the notifications may arrive after Notify returns.
// Call it between NotifyBegin and NotifyEnd.
func (fileSystem *FileSystemRef) Notify(infos ...NotifyInfo) error {
	if fileSystem.fileSystem == nil {
		return errors.New("FspFileSystemNotify: the file system isn't mounted")
	}
	if len(infos) == 0 {
		return nil
	}
	buf, err := notifyBuffer(infos)
	if err != nil {
		return errors.Wrap(err, "FspFileSystemNotify")
	}
	err = fileSystemNotify.CallStatus(
		uintptr(unsafe.Pointer(fileSystem.fileSystem)), // FileSystem
		uintptr(unsafe.Pointer(&buf[0])),               // NotifyInfo
		uintptr(len(buf)),                              // Size
	)
	runtime.KeepAlive(fileSystem.fileSystem)
	runtime.KeepAlive(buf)
	if err != nil {
		return errors.Wrap(err, "FspFileSystemNotify")
	}
	return nil
}

// notifyBuffer lays infos out as FspFileSystemAddNotifyInfo does: each
// an FSP_FSCTL_NOTIFY_INFO, whose Size excludes padding, followed by
// its file name in UTF-16 without a terminating zero, and padded to the
// next 8 bytes. The buffer is 8-byte aligned.
//
// It writes the fields itself rather than through
// FSP_FSCTL_NOTIFY_INFO, whose Go declaration gives the variable-length
// FileNameBuf as a pointer.
func notifyBuffer(infos []NotifyInfo) ([]byte, error) {
	names := make([][]uint16, len(infos))
	total := 0
	for i, info := range infos {
		name, err := windows.UTF16FromString(info.FileName)
		if err != nil {
			return nil, errors.Wrapf(err, "file name %q", info.FileName)
		}
		name = name[:len(name)-1] // drop the terminating zero
		size := notifyInfoHeaderSize + len(name)*SIZEOF_WCHAR
		if size > 0xFFFF {
			return nil, errors.Errorf("file name %q is too long", info.FileName)
		}
		names[i] = name
		total += alignNotifyInfo(size)
	}
	// Backed by uint64s, so the buffer is 8-byte aligned.
	words := make([]uint64, total/8)
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), total)
	off := 0
	for i, info := range infos {
		size := notifyInfoHeaderSize + len(names[i])*SIZEOF_WCHAR
		binary.LittleEndian.PutUint16(buf[off:], uint16(size))  // Size
		binary.LittleEndian.PutUint32(buf[off+4:], info.Filter) // Filter
		binary.LittleEndian.PutUint32(buf[off+8:], info.Action) // Action
		for j, c := range names[i] {
			binary.LittleEndian.PutUint16(buf[off+notifyInfoHeaderSize+j*SIZEOF_WCHAR:], c)
		}
		off += alignNotifyInfo(size)
	}
	return buf, nil
}

// alignNotifyInfo rounds size up to FSP_FSCTL_DEFAULT_ALIGNMENT.
func alignNotifyInfo(size int) int {
	return (size + notifyInfoAlignment - 1) &^ (notifyInfoAlignment - 1)
}
