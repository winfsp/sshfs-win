package acceptance

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// msiRows runs an SQL query against an MSI database (read-only, nothing is
// installed) and returns one string per row, columns joined by "|".
func msiRows(t *testing.T, msi, sql string, cols int) []string {
	t.Helper()
	script := `
$ErrorActionPreference='Stop'
$i = New-Object -ComObject WindowsInstaller.Installer
$db = $i.GetType().InvokeMember('OpenDatabase','InvokeMethod',$null,$i,@('` + strings.ReplaceAll(msi, "'", "''") + `',0))
$v = $db.OpenView('` + strings.ReplaceAll(sql, "'", "''") + `')
$v.Execute()
while ($true) {
  $r = $v.Fetch()
  if ($r -eq $null) { break }
  $c = @()
  for ($k=1; $k -le ` + string(rune('0'+cols)) + `; $k++) { $c += $r.StringData($k) }
  [Console]::Out.WriteLine(($c -join '|'))
}
`
	out := psQuery(t, script)
	var rows []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if strings.TrimSpace(l) != "" {
			rows = append(rows, l)
		}
	}
	sort.Strings(rows)
	return rows
}

func findMSIs(t *testing.T) (newMSI, oldMSI string) {
	dist := filepath.Join(repoRoot, ".build", "x64", "dist")
	ms, _ := filepath.Glob(filepath.Join(dist, "sshfs-win-*-x64.msi"))
	for _, m := range ms {
		base := filepath.Base(m)
		if strings.HasPrefix(base, "sshfs-win-3.") {
			oldMSI = m
		} else if m > newMSI {
			newMSI = m
		}
	}
	if newMSI == "" {
		t.Skip("no built MSI under .build\\x64\\dist (run build.ps1 -WixDir ...)")
	}
	return
}

func serviceRegistry(rows []string) []string {
	var out []string
	for _, r := range rows {
		if strings.Contains(r, "P.LauncherRegistryKey") {
			out = append(out, r)
		}
	}
	return out
}

// AC-16 (without installing): the Registry table of the new MSI holds the
// four Launcher services with the values of the previous version; the File
// table has sshfs-win.exe and sshfs.exe in bin and nothing from Cygwin.
func TestAC16_MSIContent(t *testing.T) {
	newMSI, oldMSI := findMSIs(t)
	t.Logf("new MSI: %s (%d bytes)", newMSI, fileSize(newMSI))
	q := "SELECT `Root`, `Key`, `Name`, `Value` FROM `Registry`"
	newReg := serviceRegistry(msiRows(t, newMSI, q, 4))
	if len(newReg) == 0 {
		t.Fatal("no WinFsp service registry rows in the new MSI")
	}
	for _, r := range newReg {
		t.Log("new:", r)
	}
	// expected values written out from the requirement (FR-20) and sshfs-win.wxs
	type kv = map[string]string
	want := map[string]kv{
		"sshfs":    {"Executable": `[INSTALLDIR]bin\sshfs-win.exe`, "CommandLine": "svc %1 %2 %U", "Security": "D:P(A;;RPWPLC;;;WD)", "JobControl": "#1", "Credentials": "#1"},
		"sshfs.r":  {"Executable": `[INSTALLDIR]bin\sshfs-win.exe`, "CommandLine": "svc %1 %2 %U", "Security": "D:P(A;;RPWPLC;;;WD)", "JobControl": "#1", "Credentials": "#1", "sshfs.rootdir": "#1"},
		"sshfs.k":  {"Executable": `[INSTALLDIR]bin\sshfs-win.exe`, "CommandLine": "svc %1 %2 %U", "Security": "D:P(A;;RPWPLC;;;WD)", "JobControl": "#1", "Credentials": "#0"},
		"sshfs.kr": {"Executable": `[INSTALLDIR]bin\sshfs-win.exe`, "CommandLine": "svc %1 %2 %U", "Security": "D:P(A;;RPWPLC;;;WD)", "JobControl": "#1", "Credentials": "#0", "sshfs.rootdir": "#1"},
	}
	got := map[string]kv{}
	for _, r := range newReg {
		f := strings.SplitN(r, "|", 4)
		if len(f) != 4 {
			continue
		}
		if f[0] != "2" { // msidbRootKeyLocalMachine
			t.Errorf("registry root %q of %s is not HKLM", f[0], r)
		}
		key := f[1]
		i := strings.LastIndex(key, `\`)
		cls := key[i+1:]
		if key[:i] != "[P.LauncherRegistryKey]" {
			t.Errorf("unexpected key %s", key)
		}
		if got[cls] == nil {
			got[cls] = kv{}
		}
		got[cls][f[2]] = f[3]
	}
	for cls, w := range want {
		g := got[cls]
		if g == nil {
			t.Errorf("service %s missing", cls)
			continue
		}
		for k, v := range w {
			if g[k] != v {
				t.Errorf("service %s: %s = %q, want %q", cls, k, g[k], v)
			}
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				t.Errorf("service %s: unexpected value %s", cls, k)
			}
		}
	}
	for cls := range got {
		if _, ok := want[cls]; !ok {
			t.Errorf("unexpected service class %s", cls)
		}
	}

	props := msiRows(t, newMSI, "SELECT `Property`, `Value` FROM `Property` WHERE `Property` = 'P.LauncherRegistryKey'", 2)
	if len(props) != 1 || props[0] != `P.LauncherRegistryKey|Software\WOW6432Node\WinFsp\Services` {
		t.Errorf("launcher registry key property: %q", props)
	}
	// the same rows as the previous (Cygwin) MSI
	if oldMSI != "" {
		oldReg := serviceRegistry(msiRows(t, oldMSI, q, 4))
		if strings.Join(oldReg, "\n") != strings.Join(newReg, "\n") {
			t.Errorf("service registry rows differ from %s:\nold:\n%s\nnew:\n%s", filepath.Base(oldMSI), strings.Join(oldReg, "\n"), strings.Join(newReg, "\n"))
		}
	} else {
		t.Log("old MSI not found; compared against the wxs values only")
	}

	// files
	files := msiRows(t, newMSI, "SELECT `FileName`, `Component_` FROM `File`", 2)
	comps := msiRows(t, newMSI, "SELECT `Component`, `Directory_` FROM `Component`", 2)
	t.Logf("components:\n%s", strings.Join(comps, "\n"))
	t.Logf("files in the MSI:\n%s", strings.Join(files, "\n"))
	dirs := msiRows(t, newMSI, "SELECT `Directory`, `Directory_Parent`, `DefaultDir` FROM `Directory`", 3)
	t.Logf("directories:\n%s", strings.Join(dirs, "\n"))
	have := map[string]bool{}
	for _, f := range files {
		name := strings.ToLower(strings.SplitN(f, "|", 2)[0])
		if i := strings.Index(name, "|"); i >= 0 {
			name = name[:i]
		}
		// FileName may be "SHORT~1.EXE|LongName.exe"
		if i := strings.Index(name, "|"); i >= 0 {
			name = name[i+1:]
		}
		have[name] = true
		for _, bad := range []string{"cygwin1.dll", "ssh.exe", "ssh-keygen.exe", "bash.exe"} {
			if strings.Contains(strings.ToLower(f), bad) {
				t.Errorf("forbidden file in MSI: %s", f)
			}
		}
		if strings.HasSuffix(name, ".dll") && strings.Contains(strings.ToLower(f), "cyg") {
			t.Errorf("Cygwin DLL in MSI: %s", f)
		}
	}
	for _, f := range files {
		if strings.Contains(strings.ToLower(f), ".dll") {
			t.Errorf("unexpected DLL in the package: %s", f)
		}
	}
	for _, need := range []string{"sshfs-win.exe", "sshfs.exe"} {
		found := false
		for _, f := range files {
			parts := strings.Split(strings.ToLower(f), "|")
			for _, part := range parts[:len(parts)-1] {
				if part == need {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s is not in the MSI", need)
		}
	}
	// the executables sit in a directory called bin below INSTALLDIR
	hasBin := false
	for _, d := range dirs {
		if strings.HasSuffix(strings.ToLower(d), "|bin") {
			hasBin = true
		}
	}
	if !hasBin {
		t.Errorf("no bin directory in the Directory table")
	}
	_ = have
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return st.Size()
}
