//go:build darwin

package tools

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func addACLEntry(t *testing.T, path, entry string) {
	t.Helper()
	if output, err := exec.Command("/bin/chmod", "+a", entry, path).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a %q: %v: %s", entry, err, output)
	}
}

// aclOf returns the ACL as ls prints it, one entry per line, so that the tests
// do not rely on the code that they check.
func aclOf(t *testing.T, path string) string {
	t.Helper()
	output, err := exec.Command("/bin/ls", "-lde", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ls -lde: %v: %s", err, output)
	}
	_, entries, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	return entries
}

func TestOverwriteKeepsTheMacOSACL(t *testing.T) {
	var want string
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		addACLEntry(t, path, "user:nobody deny read")
		addACLEntry(t, path, "group:staff allow read,write")
		if want = aclOf(t, path); strings.Count(want, "\n") != 1 {
			t.Fatalf("the file should have two entries: %q", want)
		}
	}, func(t *testing.T, path string) {
		if got := aclOf(t, path); got != want {
			t.Errorf("ACL = %q, want %q", got, want)
		}
	})
}

// The ACL can deny what carrying the other metadata needs, so it is set last.
func TestOverwriteKeepsAnACLThatDeniesAttributes(t *testing.T) {
	var want string
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		setExtendedAttribute(t, path, "user.zero.note", []byte("kept"))
		addACLEntry(t, path, "everyone deny writeextattr")
		want = aclOf(t, path)
	}, func(t *testing.T, path string) {
		if got := aclOf(t, path); got != want {
			t.Errorf("ACL = %q, want %q", got, want)
		}
		if value, ok := extendedAttributeOf(t, path, "user.zero.note"); !ok || value != "kept" {
			t.Errorf("user.zero.note = %q, present %t", value, ok)
		}
	})
}

// The permission bits are set after the ACL, which can deny exactly that.
func TestOverwriteKeepsAnACLThatDeniesPermissionChanges(t *testing.T) {
	var want string
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		addACLEntry(t, path, "everyone deny writesecurity")
		want = aclOf(t, path)
	}, func(t *testing.T, path string) {
		if got := aclOf(t, path); got != want {
			t.Errorf("ACL = %q, want %q", got, want)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("mode = %v, %v, want 0640", info.Mode(), err)
		}
	})
}

func TestOverwriteDoesNotTakeTheMacOSACLOfTheDirectory(t *testing.T) {
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		addACLEntry(t, filepath.Dir(path), "user:nobody allow read,file_inherit")
		probe := filepath.Join(filepath.Dir(path), "probe")
		if err := os.WriteFile(probe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if aclOf(t, probe) == "" {
			t.Fatal("a new file should get the entry of the directory")
		}
		if acl := aclOf(t, path); acl != "" {
			t.Fatalf("the old file has an ACL: %q", acl)
		}
	}, func(t *testing.T, path string) {
		if got := aclOf(t, path); got != "" {
			t.Errorf("the overwrite added the ACL %q", got)
		}
	})
}

// What the directory hands down can deny setting the attributes of the replaced
// file, so it has to go first.
func TestOverwriteKeepsAttributesThatTheDirectoryDenies(t *testing.T) {
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		setExtendedAttribute(t, path, "user.zero.note", []byte("kept"))
		addACLEntry(t, filepath.Dir(path), "everyone deny writeextattr,file_inherit,only_inherit")
		probe := filepath.Join(filepath.Dir(path), "probe")
		if err := os.WriteFile(probe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := unix.Setxattr(probe, "user.zero.note", nil, 0); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("a new file should refuse the attribute: %v", err)
		}
	}, func(t *testing.T, path string) {
		if value, ok := extendedAttributeOf(t, path, "user.zero.note"); !ok || value != "kept" {
			t.Errorf("user.zero.note = %q, present %t", value, ok)
		}
		if got := aclOf(t, path); got != "" {
			t.Errorf("the overwrite added the ACL %q", got)
		}
	})
}

// A file that must not be deleted cannot be renamed over either. The write is
// refused, and the staged file, which has the same ACL by then, does not stay.
func TestOverwriteOfAFileThatDeniesDeletionLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	addACLEntry(t, path, "everyone deny delete")
	t.Cleanup(func() { _ = exec.Command("/bin/chmod", "-N", path).Run() })
	want := aclOf(t, path)
	refused := 0
	remove := fileWriteRemove
	fileWriteRemove = func(root *os.Root, name string) error {
		err := remove(root, name)
		if errors.Is(err, os.ErrPermission) {
			refused++
		}
		return err
	}
	t.Cleanup(func() { fileWriteRemove = remove })
	result := NewScopedWriteFileTool(dir, nil).Run(context.Background(), map[string]any{
		"path": "a.txt", "content": "new\n", "overwrite": true,
	})
	if result.Status == StatusOK {
		t.Fatalf("the overwrite went through: %s", result.Output)
	}
	if refused == 0 {
		t.Errorf("no staged file had the ACL, the write stopped earlier: %s", result.Output)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "old\n" {
		t.Errorf("content = %q, %v", content, err)
	}
	if got := aclOf(t, path); got != want {
		t.Errorf("ACL = %q, want %q", got, want)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("a staging file was left behind: %v, %v", entries, err)
	}
}

// An ACL can deny the removal of the file that carries it. A staged file that is
// not published must go all the same.
func TestSideFileWithAnACLThatDeniesDeletionIsRemoved(t *testing.T) {
	for name, remove := range map[string]func(*os.Root, string) error{
		"write_file and edit_file": removeWriteSideFile,
		"apply_patch":              removeStructuredPatchTemp,
	} {
		for denied, flag := range map[string]int{"write": os.O_WRONLY, "read": os.O_RDONLY} {
			t.Run(name+" without "+denied, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "staged")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				addACLEntry(t, path, "everyone deny delete,"+denied)
				if err := os.Remove(path); err == nil {
					t.Fatal("the ACL should deny a plain removal")
				}
				if file, err := os.OpenFile(path, flag, 0); err == nil {
					_ = file.Close()
					t.Fatalf("the ACL should deny opening the file to %s", denied)
				}
				root, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				if err := remove(root, "staged"); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("the side file is still there: %v", err)
				}
			})
		}
	}
}

func TestReadFileACLReportsAFailure(t *testing.T) {
	if _, err := readFileACL(-1); err == nil {
		t.Fatal("a failed read must not count as no ACL")
	}
}

func TestParseFileACLRefusesDamagedReplies(t *testing.T) {
	reply := func(change func([]byte)) []byte {
		data := make([]byte, 12+filesecHeaderSize+filesecEntrySize)
		binary.LittleEndian.PutUint32(data, uint32(len(data)))
		binary.LittleEndian.PutUint32(data[4:], 8)
		binary.LittleEndian.PutUint32(data[8:], uint32(len(data)-12))
		binary.LittleEndian.PutUint32(data[12:], filesecMagic)
		binary.LittleEndian.PutUint32(data[12+filesecCount:], 1)
		change(data)
		return data
	}
	if acl, err := parseFileACL(reply(func([]byte) {})); err != nil || len(acl) != filesecHeaderSize+filesecEntrySize {
		t.Fatalf("intact reply: %d bytes, %v", len(acl), err)
	}
	for name, change := range map[string]func([]byte){
		"total over the buffer":  func(d []byte) { binary.LittleEndian.PutUint32(d, uint32(len(d)+1)) },
		"offset outside":         func(d []byte) { binary.LittleEndian.PutUint32(d[4:], 4096) },
		"offset into the header": func(d []byte) { binary.LittleEndian.PutUint32(d[4:], 0) },
		"size too small":         func(d []byte) { binary.LittleEndian.PutUint32(d[8:], filesecHeaderSize-1) },
		"unknown magic":          func(d []byte) { d[12]++ },
		"more entries than data": func(d []byte) { binary.LittleEndian.PutUint32(d[12+filesecCount:], 2) },
	} {
		if acl, err := parseFileACL(reply(change)); err == nil {
			t.Errorf("%s: accepted, %d bytes", name, len(acl))
		}
	}
}
