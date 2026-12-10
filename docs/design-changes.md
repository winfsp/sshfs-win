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

## 修訂 2（建置輸出位置）

### C-8 build.ps1 的目錄與版本規則（補充 2 節）

- 暫存目錄：`.build\x64-go\root`（內含 `bin\sshfs-win.exe`、`bin\sshfs.exe`）與 `.build\x64-go\wix`。不使用 `.build\x64\root`，那裡留有舊的 Cygwin 檔案，`heat` 會把它們掃進 MSI。
- MSI 輸出：`.build\x64\dist\sshfs-win-<版本>-x64.msi`。
- 版本號：`4.0.<yy><ddd>`（年份後兩碼加一年中的第幾天，算法與舊 Makefile 相同，主版號改為 4.0）。
- 不刪除、不覆寫 `.build\x64` 下既有的檔案。舊的 `sshfs-win-3.7.26338-x64.msi` 留作測試對照。
- WiX 位置：依序使用參數 `-WixDir`、環境變數 `WIX`、PATH 上的 `candle.exe`；都沒有時略過 MSI 並說明。腳本內不寫死任何這台機器專屬的路徑。
- 不做簽章。

## 修訂 3（remote 套件，developer 實作時提出）

### C-9 keepalive 判定規則（取代 3.6 節 keepalive goroutine 的計數規則）

原本「每個間隔沒回應就累計一次」的做法，最壞情況要 `Interval × (CountMax+1)` 才判定斷線，達不到 AC-12 的 `Interval × CountMax + 5 秒`。改為：

- 每個間隔送一次 keepalive，同時最多只有一個尚未回應的 keepalive。
- 每秒檢查一次。下列兩個條件同時成立時關閉底層連線：
  1. 已經 `Interval × CountMax` 沒有收到任何資料（依 `watchconn` 記錄的最後收到資料時間）。
  2. 有一個 keepalive 已送出至少 `min(Interval, 5 秒)` 仍未回應。
- 條件 2 是為了避免 `CountMax=1` 時，閒置但健康的連線被誤判。

### C-10 io.EOF 的處理（補充 3.6、3.7 節）

`Manager.Do` 把 `io.EOF`、`io.ErrUnexpectedEOF` 視為連線已斷的規則不變。`FS.Read` 必須在傳給 `Do` 的函式內部就把 `File.ReadAt` 回傳的 `io.EOF` 轉成正常的短讀（回傳 nil 與已讀位元組數），不讓讀到檔尾的 `io.EOF` 傳到 `Do`。其他會在正常情況下回傳 `io.EOF` 的呼叫同樣要在函式內部處理掉。

### C-11 HostName 欄位（補充 3.2 節）

`opts.Config` 增加：

```go
HostName string // -oHostName
```

`-oUser` 寫入 `Config.User`；遠端參數有 `user@` 時以它為準，不論兩者出現的順序。

## 環境記錄

| 項目 | 狀態 |
|---|---|
| Go | go1.27.5 windows/amd64，位於 `C:\Program Files\Go\bin\go.exe`，不在 PATH 上，要用完整路徑呼叫 |
| WinFsp | 2025（2.1.25156），`C:\Program Files (x86)\WinFsp\`，DLL 在 `bin\winfsp-x64.dll` |
| WiX | 3.14，位於 `C:\tools\wix314\bin`。在這台機器建置時用 `build.ps1 -WixDir C:\tools\wix314` |
| cgofuse | v1.6.0 |
| kevinburke/ssh_config | v1.6.0；`Decode` 後的 `(*Config).Get` 在未設定時回傳空字串 |
