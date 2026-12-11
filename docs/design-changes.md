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

> 註（修訂 6）：這個備援對 Ctrl-C 與 Ctrl-Break 不生效。WinFsp 的處理常式較晚註冊、先被呼叫並回傳 TRUE，Go 的 `os/signal` 收不到事件。實際做法見 C-20。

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

## 修訂 4（developer 完成實作時回報，team lead 接受）

### C-12 作廢連線的關閉順序（修改 3.6 節「作廢」）

伺服器停止回應時 `sftp.Client.Close()` 會卡在等待它的接收迴圈。作廢時先關閉底層網路連線與 SSH client，SFTP client 放到背景關閉。

### C-13 快取失效範圍擴大（修改 3.7 節快取的失效規則）

`Write`、`Truncate`、`Chmod`、`Chown`、`Utimens`、`Release` 除了讓該路徑的屬性失效，也讓上層目錄的清單失效。目錄清單帶有各項目的屬性，不清掉的話列目錄會顯示舊的大小最長 20 秒。

### C-14 選項解析細節（補充 3.2 節）

- `-o` 的值中只有 `\,` 與 `\\` 會被還原，其他反斜線原樣保留，所以 `IdentityFile=C:\Users\...` 不需要跳脫。
- 轉交給 WinFsp-FUSE 的選項會重新跳脫。
- 接受 `--debug` 與 `--verbose`。
- `StrictHostKeyChecking=off` 等同 `no`。
- `LogLevel=DEBUG`、`DEBUG1` 到 `DEBUG3` 開啟除錯輸出；`VERBOSE` 開啟詳細輸出。
- `Ciphers`、`MACs`、`KexAlgorithms`、`HostKeyAlgorithms` 接受 OpenSSH 的 `+`、`-`、`^` 前綴。清單中的逗號在 `-o` 內要寫成 `\,`，與上游相同。
- 掛載點也經過 `pathconv.ToWindows`；`X:` 與 `*` 不受影響。
- `max_read`、`max_write` 取兩者中較小的非零值作為 SFTP 封包大小上限。

### C-15 delay_connect 略過根目錄檢查（修改 4.1 節步驟 5）

帶 `delay_connect` 時不呼叫 `CheckRoot`，與上游相同。

### 已知限制（交由 tester 評估是否構成 bug）

- 連線在 `ReadAt` 進行中斷掉時，pkg/sftp 可能把失敗回報為 `io.EOF`，`Read` 會把它當成正常短讀。
- `Unlink` 使用 `sftp.Remove`，對目錄會退而刪除目錄。（BUG-4，已修正：先以 Lstat 判斷，目錄回 EISDIR。）
- svc 模式下，`~/.ssh/config` 的 `Include` 會相對於 LocalSystem 的家目錄解析。
- `Readdir` 對 `.` 與 `..` 不帶屬性，WinFsp 會另外查詢。

## 修訂 5

C-16 svc 模式的家目錄（修改 3.2、3.4、3.5、4.1 節）
- BuildArgs 不再傳三個預設 IdentityFile，改傳內部選項 `-osshfs_win_home=<Home>`（只在查得到使用者時，值照常跳脫）。opts.Config 增加 `HomeDir string`。
- app.Run 把有效家目錄定為 `cfg.HomeDir`，空的才用行程的家目錄；Resolve 的 home 與設定檔中 `~` 的展開都用它。優先順序維持命令列 → 設定檔 → Home\.ssh 三個預設金鑰，預設金鑰不存在時不警告。

C-17 svc 模式以 LocalSystem 執行時的讀寫範圍（補充 NFR-3、FR-6）
- 原因：行程以 LocalSystem 執行，而設定檔與 .ssh 目錄由一般使用者控制。使用者可用 `IdentityFile C:\Users\<別人>\.ssh\id_rsa`，或在自己的 .ssh 放 junction／symlink，讓行程替他讀別人的私鑰，或以 SYSTEM 身分寫到別處。
- 規則：HomeDir 非空時，ssh 設定檔、私鑰、known_hosts 的最終路徑都必須在 HomeDir 之下。做法是先開檔，再對該 handle 取 GetFinalPathNameByHandle，與 HomeDir 的最終路徑比對（不分大小寫、以路徑分隔字元為界），之後只用同一個 handle 讀寫，不重新以路徑開檔。新建 known_hosts 或目錄前，先用同樣方式檢查已存在的最近上層目錄，建立後、寫入前再檢查 handle。
- 命令列明確給的 IdentityFile、UserKnownHostsFile（管理員寫在登錄 CommandLine 的額外選項）不受限；BuildArgs 自己產生的 -F 與 known_hosts 要受限。
- 違反時：私鑰略過並警告 `sshfs: <路徑>: outside the user's profile, ignored`；設定檔同樣警告並當作沒有；known_hosts 拒絕連線。設定檔的 Include 在此模式下不得讀取 HomeDir 以外的檔案，套件做不到就停用 Include 並警告。

## 修訂 6

### C-18 svc 密碼模式不試金鑰（修改 3.5 節認證順序）

Credentials=1 時，BuildArgs 另外加上 `-oPreferredAuthentications=keyboard-interactive\,password`。否則使用者打錯密碼但金鑰被接受時會回報 OK，而且先試金鑰可能用完伺服器的 MaxAuthTries。後面的額外選項（登錄的 CommandLine）仍可覆寫。要用金鑰時改用 `sshfs.k` 系列服務。

### C-19 C-17 的實作比原規則嚴格（補充 C-17）

- 在 HomeDir 內以 `os.Root` 逐層開檔，不跟隨任何離開 HomeDir 的連結；開檔後仍以 GetFinalPathNameByHandle 複查。理由：光是開啟 UNC 路徑，就會讓 LocalSystem 向使用者指定的伺服器認證。
- 副作用：junction 與絕對路徑的 symlink，即使目標在 HomeDir 之內也一律拒絕。
- 設定檔的 Include 在此模式下停用並警告。
- 管理員在額外選項中給的 `-F` 也受限。
- knownhosts 套件只接受檔名，所以把已檢查過的 known_hosts 內容寫到暫存副本再讀。副本放在 `%TEMP%` 下名稱隨機的新目錄，目錄的 DACL 不繼承，只允許本行程的帳號存取；目錄若已存在就失敗。檔案在使用期間保持開啟，用完即刪除檔案與目錄。不直接用 `os.CreateTemp`，是因為 LocalSystem 的暫存目錄在部分 Windows 版本是一般使用者可寫的 `C:\Windows\Temp`。

### C-20 停止時先關閉連線（修改 4.1 節與 C-5）

WinFsp 卸載時會等待所有進行中的檔案操作，伺服器沒有回應時就停不下來，所以要先關閉連線。

- `sshfs.FS.OnInit`：檔案系統初始化時呼叫的函式。`app.Run` 用它註冊自己的主控台 Ctrl 處理常式，收到事件時呼叫 `Manager.Close`，並回傳 FALSE，讓 WinFsp 接著處理卸載。
- WinFsp 註冊處理常式的時間點沒有通知，而後註冊的先被呼叫，所以在 OnInit 之後約 0.1、1.1、6.1 秒（每次間隔 0.1、1、5 秒）重複註冊。是否足夠以 tester 的實測為準。
- `Manager.Close` 會取消進行中的撥號，並關閉現有連線。

### C-21 delay_connect 掛載時伺服器離線（補充 C-15）

WinFsp-FUSE 掛載時會查詢根目錄（statfs、getattr），失敗就掛載失敗。

- `sshfs.Options.DelayConnect`：由 `app.Run` 從設定傳入。
- `Manager.EverConnected`：回報是否曾經連上過。
- 帶 `delay_connect` 且從未連上時，根目錄的這些查詢直接回預設值，不連線。

## 環境記錄

| 項目 | 狀態 |
|---|---|
| Go | go1.27.5 windows/amd64，位於 `C:\Program Files\Go\bin\go.exe`，不在 PATH 上，要用完整路徑呼叫 |
| WinFsp | 2025（2.1.25156），`C:\Program Files (x86)\WinFsp\`，DLL 在 `bin\winfsp-x64.dll` |
| WiX | 3.14，位於 `C:\tools\wix314\bin`。在這台機器建置時用 `build.ps1 -WixDir C:\tools\wix314` |
| cgofuse | v1.6.0 |
| kevinburke/ssh_config | v1.6.0；`Decode` 後的 `(*Config).Get` 在未設定時回傳空字串 |
