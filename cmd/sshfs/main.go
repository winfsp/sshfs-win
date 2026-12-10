// Command sshfs mounts a remote directory over SFTP with WinFsp. Its command
// line is compatible with upstream sshfs.
package main

import (
	"os"

	"github.com/winfsp/sshfs-win/internal/app"
)

func main() {
	os.Exit(app.Run(os.Args[1:], app.DefaultStdio()))
}
