//go:build !darwin

package tools

import (
	"errors"
	"os"
)

// Only macOS has an ACL that is neither an extended attribute, as on Linux, nor
// part of the security descriptor, as on Windows.

func readFileACL(int) ([]byte, error) { return nil, nil }

func applyFileACL(int, []byte) error { return nil }

// allowSideFileRemoval has nothing to take off here.
func allowSideFileRemoval(*os.Root, string) error { return errors.ErrUnsupported }
