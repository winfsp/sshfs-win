package app

import (
	"time"

	"golang.org/x/sys/windows"
)

var setConsoleCtrlHandler = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler")

// onConsoleStop calls f when the process is told to stop with Ctrl-C,
// Ctrl-Break, by closing the console or at shutdown. It must be called while
// the file system is being mounted.
//
// This cannot be done with os/signal. Console control handlers are called
// last registered first until one returns TRUE; WinFsp registers one that
// does just after it has initialized the file system, so the Go runtime does
// not see the event. WinFsp then waits for all pending file system
// operations, which f must therefore unblock. There is no notification of
// when WinFsp has registered its handler, so ours is registered several times
// in order to be called first. It always lets WinFsp handle the event too.
func onConsoleStop(f func()) {
	const (
		ctrlLogoff = 5 // ignored by services, and by WinFsp
	)
	handler := windows.NewCallback(func(ctrlType uintptr) uintptr {
		if ctrlType != ctrlLogoff {
			go f()
		}
		return 0 // not handled: call the next handler
	})
	go func() {
		for _, d := range []time.Duration{100 * time.Millisecond, time.Second, 5 * time.Second} {
			time.Sleep(d)
			setConsoleCtrlHandler.Call(handler, 1)
		}
	}()
}
