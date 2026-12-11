package sshfs

import (
	"errors"
	"os"

	"github.com/pkg/sftp"
	"github.com/winfsp/cgofuse/fuse"

	"github.com/winfsp/sshfs-win/internal/remote"
)

// errStale is returned for a file handle opened on an earlier connection.
var errStale = errors.New("file handle belongs to a lost connection")

// fxCode returns the SFTP status code of err, or -1.
func fxCode(err error) int {
	var se *sftp.StatusError
	if errors.As(err, &se) {
		return int(se.Code)
	}
	switch {
	case errors.Is(err, sftp.ErrSSHFxNoSuchFile):
		return codeNoSuchFile
	case errors.Is(err, sftp.ErrSSHFxPermissionDenied):
		return codePermission
	case errors.Is(err, sftp.ErrSSHFxFailure):
		return codeFailure
	case errors.Is(err, sftp.ErrSSHFxOpUnsupported):
		return codeUnsupported
	}
	return -1
}

var (
	codeNoSuchFile  = int(uint32(sftp.ErrSSHFxNoSuchFile))
	codePermission  = int(uint32(sftp.ErrSSHFxPermissionDenied))
	codeFailure     = int(uint32(sftp.ErrSSHFxFailure))
	codeUnsupported = int(uint32(sftp.ErrSSHFxOpUnsupported))
)

// errno maps an error to a negative FUSE error number.
func errno(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, remote.ErrDisconnected) || errors.Is(err, errStale) {
		return -fuse.EIO
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return -fuse.ENOENT
	case errors.Is(err, os.ErrPermission):
		return -fuse.EACCES
	case errors.Is(err, os.ErrExist):
		return -fuse.EEXIST
	}
	switch fxCode(err) {
	case codeNoSuchFile:
		return -fuse.ENOENT
	case codePermission:
		return -fuse.EACCES
	case codeUnsupported:
		return -fuse.ENOSYS
	case codeFailure:
		return -fuse.EPERM
	}
	return -fuse.EIO
}
