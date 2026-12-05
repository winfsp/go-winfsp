package winfsp

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
	"unsafe"
)

// TestNotifyBuffer checks notifyBuffer against the layout
// FspFileSystemAddNotifyInfo produces: a 12-byte FSP_FSCTL_NOTIFY_INFO
// (UINT16 Size, UINT32 Filter, UINT32 Action), the name in UTF-16, and
// padding to 8 bytes.
func TestNotifyBuffer(t *testing.T) {
	entry := func(name string, filter, action uint32) []byte {
		u := utf16.Encode([]rune(name))
		size := 12 + 2*len(u)
		b := make([]byte, (size+7)&^7)
		binary.LittleEndian.PutUint16(b[0:], uint16(size))
		binary.LittleEndian.PutUint32(b[4:], filter)
		binary.LittleEndian.PutUint32(b[8:], action)
		for i, c := range u {
			binary.LittleEndian.PutUint16(b[12+2*i:], c)
		}
		return b
	}
	tests := []struct {
		name  string
		infos []NotifyInfo
		want  []byte
	}{
		{
			name:  "one name, padded",
			infos: []NotifyInfo{{`\a.txt`, 1, 2}},
			want:  entry(`\a.txt`, 1, 2),
		},
		{
			name:  "a name that fills it exactly",
			infos: []NotifyInfo{{`\a`, 3, 4}},
			want:  entry(`\a`, 3, 4),
		},
		{
			name:  "several, each aligned",
			infos: []NotifyInfo{{`\dir`, 2, 3}, {`file`, 1, 1}, {`\x`, 0x10, 5}},
			want: bytes.Join([][]byte{
				entry(`\dir`, 2, 3), entry(`file`, 1, 1), entry(`\x`, 0x10, 5),
			}, nil),
		},
		{
			name:  "a surrogate pair",
			infos: []NotifyInfo{{"\\\U0001F600", 1, 1}},
			want:  entry("\\\U0001F600", 1, 1),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := notifyBuffer(tt.infos)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, tt.want) {
				t.Errorf("notifyBuffer = %x, want %x", got, tt.want)
			}
			if p := uintptr(unsafe.Pointer(&got[0])); p%8 != 0 {
				t.Errorf("buffer at %#x, want 8-byte aligned", p)
			}
		})
	}
}

func TestNotifyBufferRefuses(t *testing.T) {
	tests := []struct {
		name string
		file string
	}{
		{"a zero in the name", "\\a\x00b"},
		{"a name too long for Size", `\` + strings.Repeat("a", (0xFFFF-12)/2)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := notifyBuffer([]NotifyInfo{{tt.file, 1, 1}}); err == nil {
				t.Error("notifyBuffer took it")
			}
		})
	}
}

// TestNotifyUnmounted checks the methods refuse a FileSystemRef that
// isn't mounted, rather than pass WinFSP a nil FSP_FILE_SYSTEM.
func TestNotifyUnmounted(t *testing.T) {
	var fs FileSystemRef
	if err := fs.NotifyBegin(0); err == nil {
		t.Error("NotifyBegin took an unmounted file system")
	}
	if err := fs.Notify(NotifyInfo{`\a`, 1, 1}); err == nil {
		t.Error("Notify took an unmounted file system")
	}
	if err := fs.NotifyEnd(); err == nil {
		t.Error("NotifyEnd took an unmounted file system")
	}
}
