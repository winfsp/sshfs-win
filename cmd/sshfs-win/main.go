// Command sshfs-win is started by the WinFsp Launcher ("svc" mode) or from
// the command line ("cmd" mode).
package main

import (
	"fmt"
	"os"

	"github.com/winfsp/sshfs-win/internal/app"
	"github.com/winfsp/sshfs-win/internal/svc"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) >= 1 {
		switch args[0] {
		case "cmd":
			return app.Run(args[1:], app.DefaultStdio())
		case "svc":
			if len(args) < 3 {
				break
			}
			sshfsArgs, err := svc.BuildArgs(args[1:], svc.SystemEnv())
			if err != nil {
				fmt.Fprintf(os.Stderr, "sshfs-win: %v\n", err)
				return 2
			}
			return app.Run(sshfsArgs, app.DefaultStdio())
		}
	}
	fmt.Fprint(os.Stderr, svc.Usage)
	return 2
}
