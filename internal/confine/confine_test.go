package confine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivateCopy(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMP", tmp)
	name, remove, err := PrivateCopy([]byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(name); err != nil || string(data) != "data" {
		t.Errorf("%q, %v", data, err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(name)
	if filepath.Dir(dir) != tmp {
		t.Errorf("created in %s", dir)
	}
	for path, want := range map[string]string{
		dir:  fmt.Sprintf("D:P(A;OICI;FA;;;%s)", user.User.Sid),
		name: fmt.Sprintf("D:(A;ID;FA;;;%s)", user.User.Sid),
	} {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		// without the owner and group, which String can include
		got := sd.String()
		if i := strings.Index(got, "D:"); i >= 0 {
			got = got[i:]
		}
		if got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	if err := os.Rename(dir, dir+"x"); err == nil {
		t.Error("directory could be renamed while in use")
	}
	remove()
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("not removed: %v", left)
	}
}

func TestBelow(t *testing.T) {
	for path, want := range map[string]bool{
		`\\?\C:\Users\bob\x`:   true,
		`\\?\c:\users\BOB\x\y`: true,
		`\\?\C:\Users\bob`:     false,
		`\\?\C:\Users\bobby\x`: false,
		`\\?\C:\Users`:         false,
	} {
		if got := below(`\\?\C:\Users\bob`, path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}
