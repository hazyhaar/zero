//go:build darwin

package tools

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A macOS ACL travels as the kauth_filesec from sys/kauth.h: a magic number, the
// GUIDs of the owner and the group, the number of entries and flags, 4 bytes
// each, and then the entries. This package does not look into the entries.
const (
	filesecMagic      = 0x012cc16d
	filesecNoACL      = 0xffffffff // instead of the number of entries
	filesecOwner      = 4
	filesecCount      = 36
	filesecHeaderSize = 44
	filesecEntrySize  = 24
	// maxFilesecReply holds an ACL with the 128 entries that macOS allows.
	maxFilesecReply = 4096
)

// readFileACL returns the ACL of an open file, or nil when it has none.
func readFileACL(fd int) ([]byte, error) {
	reply := make([]byte, maxFilesecReply)
	err := fileAttributeCall(unix.SYS_FGETATTRLIST, fd, reply)
	if errors.Is(err, unix.ENOTSUP) { // this file system has none
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the ACL: %w", err)
	}
	acl, err := parseFileACL(reply)
	if err != nil {
		return nil, fmt.Errorf("reading the ACL: %w", err)
	}
	return acl, nil
}

// parseFileACL takes the ACL out of a reply: its total size, then the offset of
// the filesec, counted from the offset field itself, and its size.
func parseFileACL(reply []byte) ([]byte, error) {
	const offsetField = 4
	total := uint64(binary.LittleEndian.Uint32(reply))
	if total < 12 || total > uint64(len(reply)) {
		return nil, errors.New("unexpected reply size")
	}
	size := uint64(binary.LittleEndian.Uint32(reply[8:]))
	if size == 0 {
		return nil, nil
	}
	start := offsetField + uint64(binary.LittleEndian.Uint32(reply[offsetField:]))
	if start < 12 || size < filesecHeaderSize || start+size > total {
		return nil, errors.New("unexpected reply layout")
	}
	acl := bytes.Clone(reply[start : start+size])
	if binary.LittleEndian.Uint32(acl) != filesecMagic {
		return nil, errors.New("unknown format")
	}
	count := uint64(binary.LittleEndian.Uint32(acl[filesecCount:]))
	if count == filesecNoACL {
		return nil, nil
	}
	if size < filesecHeaderSize+count*filesecEntrySize {
		return nil, errors.New("incomplete list")
	}
	// The owner and group are carried by applyFileSecurity, which also handles
	// the case that they cannot be. Here they are left out.
	clear(acl[filesecOwner:filesecCount])
	return acl, nil
}

// applyFileACL gives an open file this ACL, or takes its ACL away when acl is
// nil: a new file starts with the entries that its directory hands down, and
// they could admit people that the replaced file did not. A file that is right
// already is left alone, so a file system without ACLs is never asked for one.
func applyFileACL(fd int, acl []byte) error {
	current, err := readFileACL(fd)
	if err != nil {
		return err
	}
	if bytes.Equal(current, acl) {
		return nil
	}
	if acl == nil {
		acl = make([]byte, filesecHeaderSize)
		binary.LittleEndian.PutUint32(acl, filesecMagic)
		binary.LittleEndian.PutUint32(acl[filesecCount:], filesecNoACL)
	}
	request := make([]byte, 8, 8+len(acl))
	binary.LittleEndian.PutUint32(request, 8)
	binary.LittleEndian.PutUint32(request[4:], uint32(len(acl)))
	if err := fileAttributeCall(unix.SYS_FSETATTRLIST, fd, append(request, acl...)); err != nil {
		return fmt.Errorf("carrying the ACL: %w", err)
	}
	return nil
}

// fileAttributeCall is fgetattrlist or fsetattrlist for the ACL. x/sys has only
// setattrlist, which takes a path and could be led out of the workspace.
func fileAttributeCall(trap uintptr, fd int, buffer []byte) error {
	list := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	for {
		_, _, errno := unix.Syscall6(trap, uintptr(fd), uintptr(unsafe.Pointer(&list)),
			uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0, 0)
		if errno == 0 {
			return nil
		}
		if errno != unix.EINTR {
			return errno
		}
	}
}

// allowSideFileRemoval takes the carried ACL off a side file that could not be
// removed, because an ACL can deny that too. A file with a second name has been
// published and keeps its ACL.
func allowSideFileRemoval(root *os.Root, name string) error {
	// The ACL can deny reading or writing too. Either is enough here.
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		file, err = root.OpenFile(name, os.O_WRONLY|unix.O_NOFOLLOW, 0)
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
		return errors.New("the side file has another name")
	}
	return applyFileACL(int(file.Fd()), nil)
}
