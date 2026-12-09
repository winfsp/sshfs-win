# 設計修訂記錄

本檔是 `docs/design.md` 的一部分。兩者不一致時以本檔為準。每一項註明修改的章節。

## 修訂 1（實作初期，developer 對照套件原始碼後提出）

### C-1 警告輸出管道（修改 3.5 節）

`sshconn.Params` 增加一個欄位：

```go
Warnf func(format string, a ...any) // 一律寫到 stderr；與只在除錯時輸出的 Logf 分開
```

`Resolve` 的簽章改為：

```go
func Resolve(cfg *opts.Config, home, currentUser string, warnf func(string, ...any)) (Params, error)
```

`Resolve` 用 `warnf` 輸出 ssh 設定檔解析失敗的警告，並把它放進回傳的 `Params.Warnf`。`Dial` 用 `Params.Warnf` 輸出「金鑰檔不存在」與「passphrase-protected keys are not supported」兩種訊息。`app.Run` 傳入寫到 `Stdio.Err` 的函式。`Warnf` 為 nil 時不輸出。

### C-2 BuildArgs 維持純函式（修改 3.4 節）

`svc.Env` 增加一個欄位：

```go
FileExists func(path string) bool
```

`BuildArgs` 用它判斷 `<Home>\.ssh\config` 是否存在，不直接呼叫 `os.Stat`。

### C-3 password_stdout 回報後關閉 stdout（修改 4.1 節步驟 4）

寫出 `OK` 或 `KO` 之後，若 `Stdio.Out` 實作 `io.Closer` 就關閉它，讓 Launcher 的管線收到結束。之後不再寫 stdout。

### C-4 WinFsp 不存在時的處理（修改 4.1 節步驟 8）

cgofuse 在找不到 WinFsp 時是 panic（`cgofuse: cannot find winfsp`），不是讓 `Mount` 回傳 false。`app.Run` 要 recover 這個 panic，輸出 `sshfs: WinFsp is not installed`，回傳 1。其他 panic 不吞掉。

### C-5 訊號處理（修改 4.1 節末段）

cgofuse 在 Windows 上不攔截訊號，由 WinFsp 的 `fuse_main_real` 安裝主控台 Ctrl 處理常式。`app.Run` 另外用 `os/signal` 接 `os.Interrupt` 與 `SIGTERM`，收到時呼叫 `host.Unmount()` 作為備援。

### C-6 「接受但不作用」清單的補充（修改 3.2 節）

下列選項加入 `ignored`，避免它們被轉交給 WinFsp-FUSE 而使掛載失敗：

- `dcache_max_size`、`dcache_stat_timeout`、`dcache_link_timeout`、`dcache_dir_timeout`、`dcache_clean_interval`、`dcache_min_clean_interval`（`dcache_timeout` 仍是已實作選項）
- `writeback_cache=no`、`unreliable_append`、`auto`、`noauto`、`user`、`nouser`、`users`、`_netdev`

其中上游以 `FUSE_OPT_KEY_DISCARD` 靜默丟棄的那一組（第二行）不輸出警告。

上游 `ssh_opts[]` 因為少一個逗號而把 `PubkeyAcceptedKeyTypes` 與 `PubkeyAuthentication` 黏成一個字串；這裡分開處理：`PubkeyAuthentication` 是已實作選項，`PubkeyAcceptedKeyTypes` 屬於 `ignored`。

### C-7 Go 版本（修改 2 節）

`go.mod` 宣告 `go 1.26`，因為目前的 `x/crypto`、`x/sys`、`x/term` 需要它。

## 環境記錄

| 項目 | 狀態 |
|---|---|
| Go | go1.27.5 windows/amd64，位於 `C:\Program Files\Go\bin\go.exe`，不在 PATH 上，要用完整路徑呼叫 |
| WinFsp | 2025（2.1.25156），`C:\Program Files (x86)\WinFsp\`，DLL 在 `bin\winfsp-x64.dll` |
| WiX | 未安裝。`build.ps1` 略過 MSI；AC-16 無法在這台機器驗證 |
| cgofuse | v1.6.0 |
| kevinburke/ssh_config | v1.6.0；`Decode` 後的 `(*Config).Get` 在未設定時回傳空字串 |
