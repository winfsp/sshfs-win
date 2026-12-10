//go:build windows

package confine

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PrivateCopy writes data to a file that only the account of this process
// can access. The caller must call remove when done with it.
//
// The file is in a new directory of its own whose access control list does
// not inherit anything, because the directory for temporary files can be
// writable by ordinary users: LocalSystem's is C:\Windows\Temp on some
// versions of Windows. The file is kept open until remove is called, which
// keeps the directory from being renamed.
func PrivateCopy(data []byte) (name string, remove func(), err error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(
		fmt.Sprintf("D:P(A;OICI;FA;;;%s)", user.User.Sid))
	if err != nil {
		return "", nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))

	dir := filepath.Join(os.TempDir(), "sshfs-win-"+rand.Text())
	dir16, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", nil, err
	}
	// fails if the directory exists already
	if err := windows.CreateDirectory(dir16, &sa); err != nil {
		return "", nil, &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}

	name = filepath.Join(dir, "known_hosts")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	remove = func() {
		// not RemoveAll: there is nothing else in the directory
		err := errors.Join(f.Close(), os.Remove(name))
		if err == nil {
			os.Remove(dir)
		}
	}
	if err != nil {
		remove()
		return "", nil, err
	}
	return name, remove, nil
}
