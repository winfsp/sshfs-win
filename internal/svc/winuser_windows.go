//go:build windows

package svc

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/winfsp/sshfs-win/internal/confine"
)

// SystemEnv returns the Env used by sshfs-win.exe.
func SystemEnv() Env {
	return Env{
		RegDWORD:   RegDWORD,
		LookupUser: LookupUser,
		FileExists: func(p string) bool {
			// p is <Home>\.ssh\config. The user controls what is in Home,
			// so do not let it lead anywhere else.
			return confine.Exists(filepath.Dir(filepath.Dir(p)), p)
		},
		InstallDir: installDir(),
	}
}

// installDir is the parent of the directory that holds the executable
// (the executables live in <InstallDir>\bin).
func installDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(filepath.Dir(exe))
}

// RegDWORD reads HKLM\Software\WinFsp\Services\<class>\<name> in the 32-bit
// registry view, where the WinFsp Launcher keeps its services.
func RegDWORD(class, name string) (uint32, bool) {
	if class == "" || strings.ContainsAny(class, `\/`) {
		return 0, false
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`Software\WinFsp\Services\`+class, registry.QUERY_VALUE|registry.WOW64_32KEY)
	if err != nil {
		return 0, false
	}
	defer k.Close()
	v, typ, err := k.GetIntegerValue(name)
	if err != nil || typ != registry.DWORD {
		return 0, false
	}
	return uint32(v), true
}

var (
	winfspOnce sync.Once
	mapSidProc *windows.LazyProc
)

func fspPosixMapSidToUid() *windows.LazyProc {
	winfspOnce.Do(func() {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\WinFsp`, registry.QUERY_VALUE)
		if err != nil {
			return
		}
		defer k.Close()
		dir, _, err := k.GetStringValue("InstallDir")
		if err != nil || dir == "" {
			return
		}
		dll := windows.NewLazyDLL(filepath.Join(dir, "bin", "winfsp-x64.dll"))
		proc := dll.NewProc("FspPosixMapSidToUid")
		if proc.Find() != nil {
			return
		}
		mapSidProc = proc
	})
	return mapSidProc
}

func sidToUID(sid *windows.SID) (uint32, bool) {
	proc := fspPosixMapSidToUid()
	if proc == nil {
		return 0, false
	}
	var uid uint32
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(sid)), uintptr(unsafe.Pointer(&uid)))
	if r != 0 { // NTSTATUS
		return 0, false
	}
	return uid, true
}

// LookupUser looks a local user up by name ("DOMAIN+user", "DOMAIN\user" or
// "user") and returns its POSIX ids and profile directory.
func LookupUser(name string) (UserInfo, bool) {
	name = strings.ReplaceAll(name, "+", `\`)
	sid, _, _, err := windows.LookupSID("", name)
	if err != nil {
		return UserInfo{}, false
	}
	uid, ok := sidToUID(sid)
	if !ok {
		return UserInfo{}, false
	}

	// primary group: the same SID with the last sub-authority set to 513
	// (Domain Users / None)
	sidStr := sid.String()
	i := strings.LastIndexByte(sidStr, '-')
	if sid.SubAuthorityCount() == 0 || i < 0 {
		return UserInfo{}, false
	}
	gsid, err := windows.StringToSid(sidStr[:i] + "-513")
	if err != nil {
		return UserInfo{}, false
	}
	gid, ok := sidToUID(gsid)
	if !ok {
		return UserInfo{}, false
	}

	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\`+sidStr, registry.QUERY_VALUE)
	if err != nil {
		return UserInfo{}, false
	}
	defer k.Close()
	home, _, err := k.GetStringValue("ProfileImagePath")
	if err != nil || home == "" {
		return UserInfo{}, false
	}
	if expanded, err := registry.ExpandString(home); err == nil {
		home = expanded
	}

	short := name
	if i := strings.LastIndexByte(short, '\\'); i >= 0 {
		short = short[i+1:]
	}
	return UserInfo{UID: uid, GID: gid, Home: home, Name: short}, true
}
