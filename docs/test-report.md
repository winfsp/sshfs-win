# SSHFS-Win (Go rewrite) test report

Round 1 final (T2). The suite was re-run after each developer fix. This is the last full run, on commit `47ef004`.

## 1. Summary

- Final full run: `SSHFS_TEST_MOUNT=1 go test ./... -timeout 9m -count=1 -v`.
  - 112 top-level tests PASS, 0 FAIL, 1 SKIP (`TestAC11_NetUseDelete`, see section 5).
  - All 9 packages with tests are `ok` (acceptance, app, confine, opts, pathconv, remote, sshconn, sshfs, svc).
  - `go build ./...` and `go vet ./...` are clean.
- Acceptance criteria: 23 pass (AC-10, AC-11, AC-22 carry caveats), 0 fail, 2 of them only partly verified (AC-11 `net use /delete`, AC-22 `\\.\X:`).
- Bugs found: 4. All fixed by the developer and retested (BUG-1 closed by main's ruling, see section 4).

## 2. Environment

- Windows 11 Pro 10.0.26300, PowerShell and Git Bash, Go (`C:\Program Files\Go\bin`), WinFsp 2025 (`C:\Program Files (x86)\WinFsp`), WiX 3.14 (`C:\tools\wix314`).
- Repo `c:\workspace\sshfs-win`, branch `feat/go-rewrite`, product commit `47ef004`.
- Test servers: an in-process SSH + SFTP server (pkg/sftp `RequestServer`, in-memory file system with uid/gid/mode/symlinks, temp-file backed data). No external host is contacted.
- Real mounts of the freshly built `sshfs.exe` and `sshfs-win.exe` (`CGO_ENABLED=0`) on free drive letters (Y X W V U T S R Q P O N; never Z, G, C). Letters are used in rotation to avoid reusing a letter that is still being released.
- Every child process gets an isolated temp `USERPROFILE`/`HOME`. The real `~\.ssh` and the real profile were never read. `ssh-keygen` is used only to create keys in temp directories.
- The svc path was verified by running `sshfs-win.exe svc ...` directly (copied to `<tmp>\inst\bin`, fake caller `NOSUCHDOM\nosuchuser`, password on stdin). The Launcher and the MSI were not used.
- The MSI was only built (`build.ps1 -WixDir C:\tools\wix314`) and read through the WindowsInstaller COM object. It was not installed and HKLM was not modified.
- Ctrl-C is simulated with `CTRL_BREAK_EVENT` sent to a new process group.
- The user's own mount `Z:` and its `sshfs-win.exe` (PID 39416) were never touched. After the run only these remain.
- Tests: `internal/acceptance/*_test.go`, `internal/opts/ac_test.go`, `internal/svc/ac_test.go`. Mount tests need `SSHFS_TEST_MOUNT=1`. `SSHFS_TEST_SMALL=1` shrinks the 1 GB test to 64 MB.

## 3. Results per acceptance criterion

| AC | FR | Result | Test and observation |
|---|---|---|---|
| AC-1 | FR-1, FR-2| PASS | `internal/svc` `TestAC1_*`: all four classes (`sshfs`, `.r`, `.k`, `.kr`) x LOCUSER x port x path combinations through `BuildArgs` + `opts.Parse`; alias; registry-driven options; extra options from `GroupReadWrite.reg`; no truncation up to 20000 characters. |
| AC-2 | FR-3, FR-21, NFR-3| PASS | `internal/svc` `TestAC2_*`: rejected list, LOCUSER mismatch, option injection. `TestAC2_SvcExitCode`: `sshfs-win.exe svc` with a bad argument exits 2 and makes no connection. |
| AC-3 | FR-5| PASS | `TestAC3_*`: right password gives OK and a mount, wrong password gives KO, keyboard-interactive, no password source. Not verified: the console password prompt (FR-5), see section 5. |
| AC-4 | FR-6| PASS | `TestAC4_*`: rsa, ed25519, ecdsa keys made by `ssh-keygen`; default key search; passphrase key gives an error. |
| AC-5 | FR-7| PASS | `TestAC5_*`: accept-new, changed host key is refused, `StrictHostKeyChecking` yes and no, hashed known_hosts (`ssh-keygen -H`). |
| AC-6 | FR-8| PASS | `TestAC6_*` on a real mount: create, write, read, append, mkdir, rename, overwrite, truncate, chtimes, delete. `TestGap_UnlinkOnDirectory` (BUG-4) passes after the fix. |
| AC-7 | FR-9| PASS | `TestAC7_*`: relative and absolute links, `transform_symlinks`, `rellinks`, `follow_symlinks`, creating a symlink. |
| AC-8 | FR-10| PASS | `TestAC8_*`: `idmap=user`, `uid=-1,gid=-1`, and a no-idmap control. WinFsp-FUSE with `uid=-1,gid=-1` shows every file as owned by the mounting user. |
| AC-9 | FR-11, FR-19| PASS | `TestAC9_*`: create umasks, options taken from `GroupReadWrite.reg`, umask variants. The svc end-to-end test also saw 0660/0770. |
| AC-10 | FR-12| PASS with note | `TestAC10_*`: `net use` lists the UNC path, `volname` is honoured, drive type is remote (4). The file system name is `FUSE-SSHFS`, not `SSHFS`: WinFsp-FUSE always adds `FUSE-` (the old 3.7 install shows the same). The AC wording was flagged to main. |
| AC-11 | FR-13| PASS for Ctrl-Break; partly verified | `TestAC11_CtrlBreak`, `_CtrlBreakBusy`, `_CtrlBreakServerDead`: the process ends in about 25 ms, exit 0, drive is released. `TestAC11_CtrlBreakTimings`: dead server (stalled, TCP open) or live, Ctrl-Break at about 0.1, 0.5, 3 and 10 s after start, 2 repeats each (16 cases). All end in 20 to 29 ms (limit 5 s). Not verified: `net use X: /delete`, see section 5. |
| AC-12 | FR-14, FR-15, FR-17| PASS | `TestAC12_*`: keepalive, `reply_timeout`, service defaults. Stack-level stalled server returns after about 6 s (limit 11 s); service defaults 45 s. Mount-level compound call took 11.9 s (one Windows call is several FUSE operations; limit 16 s with explanation in the test). |
| AC-13 | FR-16, FR-17| PASS | `TestAC13_*`: server restart and dropped connections, on the stack and on a mount. Operations succeed after reconnect. |
| AC-14 | FR-16, FR-17| PASS | `TestAC14_*`: unreachable server returns errors within the timeouts, no hang. Without `reconnect_delay` each operation costs about one ConnectTimeout (3 operations in 6.0 s); with service defaults (delay 5) 50 operations took 3 s. |
| AC-15 | FR-18| PASS | `TestAC15_*` and `internal/opts` `TestAC15_*`: 60+ ignored options mount with a warning; rejected options exit 1 with no connection; FUSE options pass through. |
| AC-16 | FR-20, NFR-1| PASS | `TestAC16_MSIContent` on the MSI rebuilt from `47ef004` (version 4.0.26344): files `sshfs-win.exe` and `sshfs.exe`, the 4 service registry rows compared with the old MSI and the expected values, directories and properties. Not installed (not verified: actual install). |
| AC-17 | NFR-3| PASS | `TestAC17_*`: no password or key material appears in `-d` or debug output. |
| AC-18 | NFR-4| PASS | `TestAC18_*`: 1 GB write took 13 s and read 15 s, hashes identical locally and on the server; concurrent small operations are not blocked during the transfer. |
| AC-19 | NFR-5| PASS | `TestAC19_*`: stack leak test (goroutines and heap flat) and process test (100 warm-up + 200 reconnect cycles: working set 23.5 to 25.2 MB, handles 298 to 304; limits +10 MB and +30 handles). |
| AC-20 | FR-22| PASS | `internal/opts` `TestAC20_*`: command lines, options, malformed input. |
| AC-21 | FR-22| PASS | `internal/opts` / `pathconv` `TestAC21_*`: path forms. |
| AC-22 | FR-18, FR-22| PASS for the front-end command lines; `\\.\X:` not verified | `TestAC22_*`: command-line forms, the `*` mountpoint (picks a free letter and mounts). The `\\.\X:` form fails with status c0000022 (access denied) without Administrator. Per main's ruling it is passed through unchanged. Not verified: needs Administrator (the test logs this and does not fail). |
| AC-23 | FR-23| PASS | `TestAC23_SSHConfig`: ssh config alias, `-F`, `-p` overrides config Port, `user@` overrides config User. Also svc: `TestSvc_PasswordMountEndToEnd` (label `SvcVol`, fs `FUSE-SSHFS`, drive type 4, Ctrl-Break in 29 ms, `OK` only on stdout, known_hosts written to `<inst>\etc\known_hosts`), `TestSvc_WrongPasswordKO`, `TestSvc_WrongPasswordWithAcceptedKeyIsKO` (a wrong password gives KO even when a valid key exists locally; C-18). |
| AC-24 | FR-24| PASS | `TestAC24_*`: cache stack, options, default TTL 20 s, mount. On a mount, Windows `os.Stat` opens each file, so 30 stats after a listing gave 30 SFTP open requests (attribute and list requests 0). Upstream behaves the same. |
| AC-25 | FR-25| PASS | `TestAC25_*`: `delay_connect` on a mount and on a stack. With an offline server the mount succeeds and OK is deferred to the first real connection. |

## 4. Bugs found

| # | AC / FR | Description | Status |
|---|---|---|---|
| BUG-1 | AC-22 / FR-22 | Mountpoint `\\.\X:` fails with c0000022. | Closed by main's ruling: passed through unchanged, needs Administrator. Listed as not verified. |
| BUG-2 | AC-11 / FR-13 | With a stalled server and a pending request Ctrl-Break did not end the process within 5 s. | Fixed in `d39dcc6` (own console Ctrl handler, closes the connection first). Retested: all 16 timing cases end in 20 to 29 ms. |
| BUG-3 | AC-25 / FR-25 | `delay_connect` with an offline server failed to mount (Status=c0000185). | Fixed in `d39dcc6`. `TestAC25_DelayConnectMount` passes. |
| BUG-4 (low) | AC-6 / FR-8 | `FS.Unlink` on an empty directory removed it (pkg/sftp `Client.Remove` falls back to RMDIR). | Fixed in `47ef004` (returns -EISDIR). `TestGap_UnlinkOnDirectory` passes. |

Test-side problems fixed along the way (not product bugs): drive-letter reuse race after unmount (now rotating letters), several wrong test assumptions about ids, `FUSE-SSHFS` and warning names.

## 5. Not verified and why

- `net use X: /delete`, Explorer disconnect and Launcher stop: the command only works for instances started by the WinFsp Launcher (error 2250 otherwise), and the Launcher service is not registered for this build. `TestAC11_NetUseDelete` skips.
- `\\.\X:` mountpoint: needs Administrator. I did not elevate.
- Actual MSI installation, the LocalSystem svc path and the profile lookup of a real user: installing the MSI and changing HKLM are out of scope. The svc path was run directly with a fake caller. The MSI content was read from the built file.
- Console password prompt (FR-5): no console input is available in the harness.
- Ctrl-C itself: simulated with `CTRL_BREAK_EVENT`.

## 6. Remaining risks and observations

- `FUSE-` prefix in the file system name (AC-10 wording differs).
- Windows `os.Stat` and open cost one network open per file; a directory listing followed by many stats is as slow as upstream.
- `Readdir` gives `.` and `..` no attributes (checked: the listing itself is complete, `TestGap_ReaddirDots`).
- A read interrupted by a dropped connection is not returned as a short read (`TestGap_ReadInterruptedIsNotShortRead` passes).
- AC-12 mount-level bound is 11.9 s for one Windows call with a dead server because several FUSE operations are made; each is bounded by its own timeouts.
- `Rename` on a server without posix-rename still uses `Client.Remove`; the developer notes a target that is an empty directory could be deleted. This was found by code reading and is not tested.
- Handles rise by about 6 to 17 per 200 reconnects and then plateau; judged not a leak.
- The test server upgrades every SSH_FXP_OPEN to also read (`openUpgrader`) because pkg/sftp `RequestServer` corrupts data on a read of a write-only handle. This is a test-server quirk; OpenSSH would refuse such a read.
