# SSHFS-Win Go 重寫：設計文件

對應需求：`docs/requirements.md`。本文件決定「怎麼做」；實作時不需要再做架構決策。標示「實作時確認」的地方是我沒有實際驗證過的外部 API 細節，developer 要對照套件原始碼確認，與本文不符時回報 team lead。

## 1. 架構概覽

兩個執行檔共用同一套內部套件。`sshfs-win.exe svc` 不再 `exec` 另一個行程，而是把 UNC 路徑轉成一組 sshfs 參數後，在同一個行程內呼叫與 `sshfs.exe` 相同的進入點。

```mermaid
flowchart TD
    L[WinFsp Launcher] -->|svc PREFIX X: %U opts| W[cmd/sshfs-win]
    G[GUI 前端 / 命令列] -->|user@host:dir X: -o ...| S[cmd/sshfs]
    W -->|svc.BuildArgs| A[internal/app.Run]
    S --> A
    A --> O[internal/opts 解析]
    A --> M[internal/remote.Manager 連線管理]
    M --> C[internal/sshconn 撥號 / 驗證 / host key]
    A --> F[internal/sshfs.FS]
    F --> M
    F -->|cgofuse| X[WinFsp-FUSE]
    C -->|x/crypto/ssh + pkg/sftp| R[(SSH 伺服器)]
```

關鍵決定：

- **FUSE 層用 cgofuse**（`github.com/winfsp/cgofuse/fuse`），以 `CGO_ENABLED=0` 建置。它走 WinFsp-FUSE，所以 `uid`、`gid`、`umask`、`create_umask`、`create_file_umask`、`create_dir_umask`、`volname`、`VolumePrefix`、`FileSystemName`、`fstypename`、`rellinks` 這些選項由 WinFsp-FUSE 自己處理，我們只要原樣轉交。這與上游 sshfs 把不認得的選項交給 `fuse_main` 的行為一致。
- **SSH 用 `golang.org/x/crypto/ssh`，SFTP 用 `github.com/pkg/sftp`**，單一連線。
- **一律前景執行**。Windows 上沒有 daemonize，`-f` 接受但不作用。

## 2. 檔案異動清單

### 新增

```
go.mod                         module github.com/winfsp/sshfs-win，Go 1.22 以上
cmd/sshfs/main.go              os.Exit(app.Run(os.Args[1:], app.Stdio{...}))
cmd/sshfs-win/main.go          cmd / svc 分派
internal/app/app.go            組裝與主流程
internal/opts/opts.go          命令列與 -o 選項解析
internal/opts/table.go         選項分類表
internal/pathconv/pathconv.go  Cygwin 風格路徑轉換
internal/svc/svc.go            UNC 解析、參數組裝（純函式）
internal/svc/winuser_windows.go  本機使用者查詢、登錄讀取
internal/sshconn/dial.go       撥號、驗證
internal/sshconn/hostkey.go    known_hosts
internal/sshconn/sshconfig.go  ~/.ssh/config
internal/remote/manager.go     連線生命週期、重連、keepalive、reply timeout
internal/remote/watchconn.go   記錄最後收到資料時間的 net.Conn 包裝
internal/sshfs/fs.go           cgofuse FileSystemInterface 實作
internal/sshfs/cache.go        屬性與目錄快取
internal/sshfs/errno.go        錯誤對應
internal/sshfs/handles.go      檔案控制代碼表
build.ps1                      建置兩個 exe，有 WiX 時打包 MSI
```

### 修改
- `sshfs-win.wxs`：登錄值不變。確認 `heat` 掃描的根目錄只含 `bin\sshfs-win.exe`、`bin\sshfs.exe`。
- `README.md`：改寫 Project Organization、Building、License 三節，移除 Cygwin 相關說明；補上 `~/.ssh/config` 支援範圍與不支援項目。
- `.gitignore`：加入 `.build/`。

### 刪除（放在最後一步，測試通過後才做）
`sshfs-win.c`、`Makefile`、`patches/`、`sshfs/` submodule 與 `.gitmodules`、`etc/fstab`、`etc/nsswitch.conf`。

`GroupReadWrite.reg`、`ServerAliveInterval.reg`、`art/`、`tools/`、`License.txt` 不動。

### 相依套件
`golang.org/x/crypto`、`golang.org/x/sys`、`golang.org/x/term`、`github.com/pkg/sftp`、`github.com/winfsp/cgofuse`、`github.com/kevinburke/ssh_config`。授權為 BSD 或 MIT，與 GPLv2+ 相容。

## 3. 介面定義

### 3.1 internal/app

```go
type Stdio struct {
    In       io.Reader
    Out, Err io.Writer
    IsTerminal func() bool // stdin 是否為主控台
}

// Run 執行 sshfs 命令列，回傳行程結束碼。
func Run(args []string, io Stdio) int
```

### 3.2 internal/opts

```go
type HostKeyMode int // HostKeyAcceptNew(預設), HostKeyYes, HostKeyNo
type IdmapMode int   // IdmapNone(預設), IdmapUser
type Tri int         // Unset, Yes, No

type Config struct {
    // 遠端
    User, Host  string
    Port        int    // 0 = 未指定
    RemoteDir   string // "" = 家目錄；相對或絕對
    DefaultUser string // 內部選項 sshfs_win_default_user，最低優先
    Mountpoint  string

    // ssh
    SSHConfigFile   string   // -F；"" = ~/.ssh/config
    IdentityFiles   []string // 已轉成 Windows 路徑；可累加
    KnownHostsFile  string   // "" = ~/.ssh/known_hosts；pathconv.Null = 不讀不寫
    HostKey         HostKeyMode
    PreferredAuth   []string // nil = publickey, keyboard-interactive, password
    PasswordAuth, PubkeyAuth, KbdAuth Tri
    Ciphers, MACs, Kex, HostKeyAlgos  []string
    PasswordStdin, PasswordStdout     bool

    // 可靠性（零值 = 關閉）
    ServerAliveInterval time.Duration
    ServerAliveCountMax int // 預設 3
    ConnectTimeout      time.Duration
    ReplyTimeout        time.Duration
    ReconnectDelay      time.Duration
    Reconnect, DelayConnect bool

    // 檔案系統
    NoCheckRoot, SyncWrite            bool
    Idmap                             IdmapMode
    FollowSymlinks, TransformSymlinks bool
    DirCache      bool          // 預設 true
    DCacheTimeout time.Duration // 預設 20s
    MaxRead, MaxWrite int       // 0 = 套件預設

    Debug, Verbose bool
    FuseArgs []string // 交給 host.Mount 的參數
}

var ErrHelp, ErrVersion error
type UsageError struct{ Msg string }

// Parse 不做任何 I/O。warnings 是「接受但不作用」選項的警告訊息。
func Parse(args []string, home string) (cfg *Config, warnings []string, err error)
```

解析規則：

- 支援 `-o a,b=c`、`-oa,b=c`；以未跳脫的逗號分割，`\,` 還原為 `,`、`\\` 還原為 `\`。
- 第一個非選項參數是遠端（`[user@]host:[dir]`，最後一個 `@` 之前為 user；`[v6]:dir` 取中括號內為 host），第二個是掛載點，第三個以上回報 `UsageError`。缺少冒號回報 `UsageError`。
- ssh 選項名稱不分大小寫；sshfs 選項名稱區分大小寫。
- 同一選項出現多次時後者生效；`IdentityFile` 例外，會累加。
- `-p N` 等同 `Port=N`；`-C` 等同 `Compression=yes`；`-d` 等同 `debug`。
- `debug`／`-d` 同時設定 `Debug` 並在 `FuseArgs` 加入 `-d`。
- 路徑型選項值（`IdentityFile`、`UserKnownHostsFile`、`-F`）先去掉頭尾的雙引號，再經 `pathconv.ToWindows`。
- 選項分類依 requirements FR-18，寫成 `table.go` 中的一張表：`implemented`（對應 setter）、`ignored`、`rejected`。不在表中的選項以 `-o name[=value]` 形式加入 `FuseArgs`；`--VolumePrefix=...` 原樣加入。
- `ignored` 還包含上游 `sshfs.c` 中 `ssh_opts[]` 陣列列出的所有 OpenSSH 選項名稱（扣掉已實作與拒絕的）。該陣列在刪除 submodule 前從 `sshfs/sshfs.c` 抄出。
- `StrictHostKeyChecking=ask` 視為 `yes` 並警告。

### 3.3 internal/pathconv

```go
const Null = "NUL"

// ToWindows 把 Cygwin 或 POSIX 風格路徑轉成 Windows 路徑。
//   /cygdrive/c/a/b  -> C:\a\b
//   /dev/null        -> NUL
//   ~ 或 ~/a         -> home 或 home\a
//   /etc/known_hosts -> <exe 所在目錄>\..\etc\known_hosts
//   C:/a/b           -> C:\a\b
//   其他             -> 原樣
func ToWindows(p, home string) string
```

### 3.4 internal/svc

```go
type UserInfo struct {
    UID, GID uint32
    Home     string // 設定檔目錄，例如 C:\Users\bob
    Name     string // 不含網域
}

type Env struct {
    RegDWORD   func(class, name string) (uint32, bool) // HKLM\Software\WinFsp\Services\<class>，32 位元檢視
    LookupUser func(name string) (UserInfo, bool)
    InstallDir string
}

// BuildArgs 把 svc 參數（argv[0] = PREFIX）轉成 sshfs 參數。純函式，可單元測試。
// 錯誤一律是 *UsageError，呼叫端以結束碼 2 結束。
func BuildArgs(argv []string, env Env) ([]string, error)
```

輸出的參數順序固定如下，額外選項放最後所以能覆蓋預設值：

```
-f
-orellinks -ofstypename=SSHFS
-oStrictHostKeyChecking=accept-new
-oServerAliveInterval=15 -oServerAliveCountMax=3
-oConnectTimeout=10 -oreply_timeout=60 -oreconnect_delay=5 -oreconnect
-ouid=<UID>,gid=<GID>                    查不到使用者時為 -ouid=-1,gid=-1
<驗證選項>
-oUserKnownHostsFile=<路徑>
-F <Home>\.ssh\config                    只在查得到使用者且檔案存在時
-osshfs_win_default_user=<Name>          只在查得到使用者時
--VolumePrefix=<原始 PREFIX>
-oPort=<PORT>                            只在 UNC 有 !PORT 時
<REMUSER@HOST>:<root><PATH>              root 為 "/" 或 ""；PATH 的反斜線轉成斜線
<X:>
<svc 第 4 個參數之後的額外選項>
```

驗證選項：

- `Credentials` 登錄值為 1：`-opassword_stdin,password_stdout`
- 否則：`-oPreferredAuthentications=publickey`，查得到使用者時再加上 `-oIdentityFile=<Home>\.ssh\id_rsa`、`id_ecdsa`、`id_ed25519` 三個。

known_hosts 路徑：查得到使用者時為 `<Home>\.ssh\known_hosts`，否則 `<InstallDir>\etc\known_hosts`。

選項值中的 `,` 與 `\` 要跳脫（Windows 路徑一定含 `\`）。

UNC 解析與檢查沿用 `sshfs-win.c` 的 `do_svc`，逐項對應：

1. 反斜線轉斜線，跳過開頭的斜線，取出服務類別名稱。
2. 實例名稱 `[locuser=]userhost[!port]`，其後為 `PATH`。
3. `userhost` 為空或以 `-` 開頭時回報錯誤。
4. `port` 必須全為數字且在 1–65535。
5. 有第 3 個參數（呼叫者）時：去掉頭尾雙引號；UNC 的 `locuser` 存在且既不等於呼叫者（`\` 換成 `+` 後比對），也不等於去掉網域的呼叫者時回報錯誤，比對不分大小寫。之後以呼叫者作為本機使用者。
6. 沒有第 3 個參數時：本機使用者為 UNC 的 `locuser`；也沒有的話取 `userhost` 中 `@` 之前的部分。
7. `LookupUser` 先用完整名稱查，查不到再用去掉網域的名稱查。

`winuser_windows.go` 的 `LookupUser`：

- `LookupAccountName` 取得 SID（名稱中的 `+` 先換回 `\`）。
- UID：呼叫 WinFsp DLL 的 `FspPosixMapSidToUid(PSID, *UINT32)`。DLL 路徑為登錄 `HKLM\SOFTWARE\WOW6432Node\WinFsp` 的 `InstallDir` 加上 `bin\winfsp-x64.dll`。
- GID：把該 SID 最後一個 sub-authority 換成 513 後同樣對應。
- Home：登錄 `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\<SID 字串>` 的 `ProfileImagePath`（展開環境變數）。
- 任何一步失敗則回傳 `false`。

### 3.5 internal/sshconn

```go
type Params struct {
    Host string // 已套用 ssh config 的 HostName
    Port int
    User string
    Password      func() (string, error) // nil = 沒有密碼來源
    IdentityFiles []string
    ExplicitKeys  bool   // IdentityFiles 是否由使用者明確指定
    KnownHostsFile string
    HostKey        opts.HostKeyMode
    Methods        []string // 依序嘗試
    Ciphers, MACs, Kex, HostKeyAlgos []string
    ConnectTimeout time.Duration
    Logf func(format string, a ...any)
}

var (
    ErrAuth           error // 驗證失敗
    ErrHostKeyChanged error // host key 與 known_hosts 不符
    ErrHostKeyUnknown error // StrictHostKeyChecking=yes 且主機未知
)

// Dial 建立 SSH 連線。回傳的 net.Conn 是底層 TCP 連線的包裝，供 remote 套件監看與強制關閉。
func Dial(ctx context.Context, p Params, wrap func(net.Conn) net.Conn) (*ssh.Client, error)

// Resolve 套用 ssh config 與預設值，把 opts.Config 轉成 Params。
func Resolve(cfg *opts.Config, home, currentUser string) (Params, error)
```

`Resolve` 的優先順序：

| 欄位 | 由高到低 |
|---|---|
| User | 命令列 `user@` → `-oUser` → 設定檔 `User` → `DefaultUser` → 目前 Windows 使用者名稱 |
| Host | `-oHostName` → 設定檔 `HostName` → 命令列的 host |
| Port | `-p`／`-oPort` → 設定檔 `Port` → 22 |
| IdentityFiles | 命令列 `IdentityFile` → 設定檔 `IdentityFile` → `home\.ssh\id_rsa`、`id_ecdsa`、`id_ed25519`（此時 `ExplicitKeys=false`） |

設定檔用 `kevinburke/ssh_config` 的 `Decode` 讀取，以命令列的 host 作為別名查詢。實作時確認：該套件的套件層級 `Get` 會回傳 OpenSSH 預設值（例如 `Port` 回傳 `22`），要用不帶預設值的查法，否則無法分辨「未設定」。設定檔不存在不算錯誤；解析失敗時警告並當作沒有設定檔。

驗證方法：

- 預設順序 `publickey`、`keyboard-interactive`、`password`；有 `PreferredAuthentications` 時依其順序並只用其中列出的；`PasswordAuthentication=no` 等開關再從中剔除。
- `publickey`：逐一讀取 `IdentityFiles`。檔案不存在時略過（`ExplicitKeys` 為真時輸出警告）。`ssh.ParsePrivateKey` 回傳 `*ssh.PassphraseMissingError` 時，在 stderr 輸出 `sshfs: <路徑>: passphrase-protected keys are not supported` 並略過。
- `password` 與 `keyboard-interactive`：`Password` 為 nil 時不加入。`keyboard-interactive` 對每個提示都回答同一組密碼。

Host key（`hostkey.go`）：

- `HostKeyNo`：不檢查、不寫檔。
- 其他模式用 `golang.org/x/crypto/ssh/knownhosts` 讀檔；檔案不存在視為空。
- 回呼收到 `*knownhosts.KeyError`：`Want` 非空表示 key 已變更，回傳 `ErrHostKeyChanged`；`Want` 為空表示未知主機，`HostKeyAcceptNew` 時把 `knownhosts.Line([]string{knownhosts.Normalize(addr)}, key)` 附加到檔案（必要時建立目錄與檔案）後接受，`HostKeyYes` 時回傳 `ErrHostKeyUnknown`。
- `KnownHostsFile == pathconv.Null`：不讀不寫；`HostKeyAcceptNew` 一律接受，`HostKeyYes` 一律拒絕。
- 避免誤判：known_hosts 中已有該主機的 key 時，把 `ClientConfig.HostKeyAlgorithms` 設成這些 key 的型別（`ssh-rsa` 型別展開為 `rsa-sha2-512`、`rsa-sha2-256`、`ssh-rsa`）。否則伺服器協商出另一種型別的 key 時會被當成 key 已變更。使用者有指定 `HostKeyAlgorithms` 時以使用者的為準。

`ConnectTimeout` 涵蓋 TCP 連線、交握與驗證：用 `net.Dialer` 的逾時撥號，交握期間對連線設 deadline，完成後清除。

### 3.6 internal/remote

```go
type Options struct {
    Reconnect           bool
    ReconnectDelay      time.Duration
    ReplyTimeout        time.Duration
    ServerAliveInterval time.Duration
    ServerAliveCountMax int
    ConnectTimeout      time.Duration
    MaxPacket           int // 由 max_read / max_write 推得；0 = 預設
    Logf                func(string, ...any)
}

type DialFunc func(ctx context.Context, wrap func(net.Conn) net.Conn) (*ssh.Client, error)

var ErrDisconnected error

func NewManager(dial DialFunc, o Options) *Manager

// Connect 建立第一次連線。失敗時回傳 sshconn 的錯誤。
func (m *Manager) Connect() error

// Do 取得目前的 SFTP client 並執行 fn。沒有連線時依 Reconnect 設定重連或回傳 ErrDisconnected。
// fn 回傳的錯誤若代表連線已斷，Do 會作廢目前連線。gen 是連線世代編號。
func (m *Manager) Do(fn func(c *sftp.Client, gen uint64) error) error

func (m *Manager) Gen() uint64
func (m *Manager) OnFirstConnect(func(err error)) // 用於 password_stdout 回報
func (m *Manager) OnLost(func())                  // 沒有 Reconnect 時用來卸載
func (m *Manager) Close()
```

行為：

- **建立連線**：`dial` → `sftp.NewClient`（整段受 `ConnectTimeout` 限制，逾時就關閉底層連線）。成功後世代編號加一，啟動三個 goroutine：
  1. 等 `sftp.Client.Wait()` 返回後作廢這個世代。
  2. keepalive（`ServerAliveInterval > 0` 時）：每個間隔送 `SendRequest("keepalive@openssh.com", true, nil)`，送出放在另一個 goroutine；到下一個間隔還沒回應就累計一次，達到 `ServerAliveCountMax` 就關閉底層連線。收到回應時歸零。
  3. reply watchdog（`ReplyTimeout > 0` 時）：每秒檢查，若等待中的 `Do` 數量大於 0，且距離「最後收到資料」與「等待數由 0 變 1」兩者較晚的時間已超過 `ReplyTimeout`，就關閉底層連線。
- **最後收到資料的時間**由 `watchconn.go` 的 `net.Conn` 包裝在每次 `Read` 回傳資料時以 atomic 更新。
- **作廢**：關閉 SFTP、SSH 與底層連線；所有等待中的 pkg/sftp 呼叫會因此以錯誤返回。有註冊 `OnLost` 且 `Reconnect` 為假時呼叫它。
- **重連**（`Do` 發現沒有可用連線時）：持有 mutex 進行，同時只有一個撥號。撥號失敗時記錄時間；`ReconnectDelay > 0` 且距上次失敗未滿該時間時，直接回傳 `ErrDisconnected`，不撥號。等在 mutex 上的其他呼叫者拿到鎖後會走到這條快速失敗路徑。
- **連線已斷的判定**：錯誤是 `sftp.ErrSSHFxConnectionLost`、`io.EOF`、`io.ErrUnexpectedEOF`、`net.Error`，或世代已被作廢。SFTP 狀態碼錯誤（找不到檔案、權限不足等）不算。
- `OnFirstConnect` 只在第一次連線嘗試結束時呼叫一次，不論成功或失敗；`delay_connect` 時發生在第一次 `Do`。

### 3.7 internal/sshfs

```go
type Options struct {
    RemoteDir string
    Idmap     opts.IdmapMode
    FollowSymlinks, TransformSymlinks bool
    DirCache      bool
    DCacheTimeout time.Duration
    Logf          func(string, ...any)
}

type FS struct {
    fuse.FileSystemBase
    // 測試可替換；預設呼叫 fuse.Getcontext()
    CallerIDs func() (uid, gid uint32)
    ...
}

func New(m *remote.Manager, o Options) *FS

// CheckRoot 確認遠端根目錄存在且是目錄。
func (fs *FS) CheckRoot() error
```

每次新世代的第一次操作時解析基底路徑：`RemoteDir` 為空時 `RealPath(".")`，相對路徑時 `RealPath(RemoteDir)`，絕對路徑直接使用。`IdmapUser` 時同時 `Lstat` 基底路徑取得遠端登入者的 uid。遠端路徑為 `path.Join(base, fusePath)`。

各操作的實作（全部透過 `Manager.Do`）：

| FUSE 操作 | 實作 |
|---|---|
| `Statfs` | `StatVFS(base)`。伺服器不支援時回傳固定的大數值（區塊大小 512、總量與可用量 `999999999*2` 區塊），與上游相同 |
| `Getattr` | 先查快取。`FollowSymlinks` 時用 `Stat`，否則 `Lstat` |
| `Opendir`、`Releasedir` | 回傳 0 |
| `Readdir` | 先查目錄快取。`ReadDir` 後以 `fill(name, &stat, 0)` 回填，含 `.` 與 `..`；結果寫入目錄快取與各項目的屬性快取 |
| `Open` | `OpenFile(path, flags)`，存入控制代碼表並記下世代 |
| `Create` | `OpenFile(path, flags\|O_CREATE)` 後 `Chmod(mode & 07777)` |
| `Mknod` | 只支援一般檔案：建立後關閉。其他型別回傳 `-EPERM` |
| `Read` | `File.ReadAt`；`io.EOF` 時回傳已讀位元組數 |
| `Write` | `File.WriteAt`；之後讓該路徑的屬性快取失效 |
| `Truncate` | 有控制代碼時 `File.Truncate`，否則 `Client.Truncate` |
| `Flush` | 回傳 0 |
| `Fsync` | `File.Sync()`；伺服器不支援時回傳 0 |
| `Release` | `File.Close()`，從表中移除；錯誤不回報 |
| `Mkdir` | `Mkdir` 後 `Chmod(mode & 07777)` |
| `Unlink` | `Remove` |
| `Rmdir` | `RemoveDirectory`；`SSH_FX_FAILURE` 時回傳 `-ENOTEMPTY` |
| `Rename` | `PosixRename`；伺服器不支援時改用 `Rename`，失敗且目標存在時先 `Remove` 目標再 `Rename` |
| `Chmod` | `Chmod(mode & 07777)` |
| `Chown` | 套用反向 idmap 後 `Chown`；uid、gid 為 `0xffffffff` 的欄位不變更 |
| `Utimens` | `Chtimes(atime, mtime)` |
| `Readlink` | `ReadLink`。`TransformSymlinks` 且目標為 `base` 之下的絕對路徑時，改寫成相對於連結所在目錄的路徑 |
| `Symlink` | `Symlink(target, newpath)` |
| `Link` | `Link(old, new)` |
| `Destroy` | `Manager.Close()` |

其餘操作（`Access`、xattr 系列）沿用 `FileSystemBase` 的 `-ENOSYS`。

屬性填寫：`Mode`、`Uid`、`Gid`、`Size`、`Atime`、`Mtime` 取自 `FileInfo.Sys().(*sftp.FileStat)` 的原始值；`Nlink` 為 1；`Ctim` 與 `Birthtim` 用 `Mtime`；`Blksize` 4096；`Blocks` 為 `(size+511)/512`。

idmap：`IdmapUser` 時，屬性中 uid 等於遠端登入者 uid 的改成 `CallerIDs()` 回傳的 uid；`Chown` 做反向對應。`uid=`、`gid=` 選項由 WinFsp-FUSE 處理，不在這裡實作。

控制代碼（`handles.go`）：`map[uint64]*handle{file *sftp.File, gen uint64, path string}`，以 mutex 保護，編號遞增。操作時 `handle.gen` 不等於目前世代就回傳 `-EIO`，不送出請求。

快取（`cache.go`）：

- 屬性快取 `map[遠端路徑]{stat, 到期時間}`，目錄快取 `map[遠端路徑]{項目清單, 到期時間}`，一把 mutex。
- 失效規則：`Create`、`Mknod`、`Mkdir`、`Unlink`、`Rmdir`、`Symlink`、`Link` 讓該路徑的屬性與上層目錄的清單失效；`Rename` 讓新舊路徑、兩個上層目錄，以及舊路徑之下的所有項目失效；`Write`、`Truncate`、`Chmod`、`Chown`、`Utimens`、`Release` 讓該路徑的屬性失效。
- 世代改變時清空全部。
- 不快取「不存在」的結果。
- `DirCache` 為假時兩種快取都不使用。

錯誤對應（`errno.go`）：

| 錯誤 | errno |
|---|---|
| `nil` | 0 |
| `os.ErrNotExist`、`SSH_FX_NO_SUCH_FILE` | `-ENOENT` |
| `os.ErrPermission`、`SSH_FX_PERMISSION_DENIED` | `-EACCES` |
| `os.ErrExist` | `-EEXIST` |
| `SSH_FX_OP_UNSUPPORTED` | `-ENOSYS` |
| `SSH_FX_FAILURE` | `-EPERM` |
| `remote.ErrDisconnected` 與其他 | `-EIO` |

## 4. 關鍵流程與錯誤處理

### 4.1 app.Run

1. `opts.Parse`。`ErrHelp`、`ErrVersion` 印出內容後回傳 0；`UsageError` 與拒絕的選項印出訊息後回傳 1。警告逐行寫到 stderr。
2. `sshconn.Resolve`。
3. 決定密碼來源：`PasswordStdin` 時立即從 stdin 讀一行（去掉 `\r\n`）；否則 stdin 是主控台時，以 `x/term` 在第一次需要時提示 `user@host's password:`（寫到 stderr，不回顯），結果留在記憶體供重連使用；兩者皆非則沒有密碼來源。
4. 建立 `remote.Manager`。`PasswordStdout` 時註冊 `OnFirstConnect`：成功寫 `OK\n`、失敗寫 `KO\n` 到 stdout，之後不再寫 stdout。
5. 沒有 `DelayConnect` 時呼叫 `Connect()`；失敗則印出訊息並回傳 1。接著（沒有 `NoCheckRoot` 時）`CheckRoot()`，失敗同樣回傳 1。
6. 沒有 `Reconnect` 時註冊 `OnLost`：呼叫 `host.Unmount()`，結束碼記為 1。
7. `fuse.NewFileSystemHost(fs)`，`SetCapReaddirPlus(true)`，`SetCapCaseInsensitive(false)`，`host.Mount(cfg.Mountpoint, cfg.FuseArgs)`。此呼叫阻塞到卸載。實作時確認這三個方法的名稱與簽章。
8. `Mount` 回傳 false 時回傳 1。找不到 WinFsp 時要有明確訊息（`sshfs: WinFsp is not installed`）。

Ctrl-C、Ctrl-Break、主控台關閉：cgofuse 預設會攔截訊號並卸載。實作時確認；若沒有，就用 `os/signal` 接 `os.Interrupt` 與 `SIGTERM` 後呼叫 `host.Unmount()`。

### 4.2 sshfs-win.exe

- `cmd ARGS...`：`app.Run(ARGS)`。
- `svc ARGS...`：參數少於 2 個印出用法並回傳 2。`svc.BuildArgs` 回傳錯誤時以 `sshfs-win: <訊息>` 印出並回傳 2。否則 `app.Run(結果)`。
- 其他：印出用法，回傳 2。用法文字沿用 `sshfs-win.c` 的 `usage()`。

### 4.3 錯誤訊息

| 情況 | stderr 訊息開頭 |
|---|---|
| 驗證失敗 | `sshfs: authentication failed for <user>@<host>` |
| host key 變更 | `sshfs: host key for <host> has changed`，下一行提示 `ssh-keygen -R` |
| 未知主機且嚴格模式 | `sshfs: host key for <host> is not known` |
| 連不上 | `sshfs: cannot connect to <host>:<port>: <原因>` |
| 遠端目錄不存在 | `sshfs: <host>:<dir>: no such directory` |
| 被拒絕的選項 | `sshfs: option '<name>' is not supported` |

除錯訊息（`Debug` 或 `Verbose`）經 `Logf` 寫到 stderr。任何訊息都不得包含密碼或私鑰內容；`Logf` 的呼叫端不得把 `Params` 整個印出。

## 5. 設計取捨

| 決定 | 替代方案 | 理由 |
|---|---|---|
| svc 在行程內呼叫 `app.Run` | 像現在一樣 `exec sshfs.exe` | 少一個行程，密碼不必跨行程傳遞；`BuildArgs` 仍輸出參數陣列，所以行為與 `sshfs.exe` 完全一致，也好測試 |
| cgofuse + WinFsp-FUSE | 直接用 WinFsp 原生 API | FUSE 選項（uid、umask、VolumePrefix 等）由 WinFsp-FUSE 處理，GUI 前端的命令列相容性幾乎不用自己做 |
| 單一 SSH 連線 | 實作 `max_conns` | pkg/sftp 在單一連線上已能併發請求；多連線讓重連邏輯複雜很多 |
| reply watchdog 以關閉底層連線實現 | 每個請求各自帶逾時 | pkg/sftp 沒有逐請求逾時；關閉連線能一次喚醒所有等待者，對應上游 patch `40-dead-ssh` 的做法 |
| 重連持鎖、失敗後快速失敗 | 背景持續重試 | 對應上游 patch `50-reconnect-hangs`；行為可預測，檔案總管不會被一連串逾時卡住 |
| 快取只做正向、固定 TTL | 不做快取 | 檔案總管會對每個項目重複查詢屬性，沒有快取時每次都是一趟網路往返 |
| 有 passphrase 的金鑰略過並報錯 | 互動式輸入 | 需求明定範圍外；svc 模式以 LocalSystem 執行，無法互動 |
| `ProxyJump` 等選項直接拒絕 | 警告後忽略 | 忽略會連到錯誤的主機，使用者可能把密碼送到非預期的地方 |
| 用 PowerShell 腳本建置 | 保留 Makefile | Makefile 依賴 Cygwin 的 `cygpath`、`date`；拿掉 Cygwin 後沒有理由保留 |

## 6. 需求對應

| 需求 | 設計元件 |
|---|---|
| FR-1、FR-2、FR-3 | `svc.BuildArgs`、`winuser_windows.go` |
| FR-4 | `cmd/sshfs-win/main.go` |
| FR-5 | `app.Run` 步驟 3、4；`sshconn` 的 password 與 keyboard-interactive |
| FR-6 | `sshconn.Resolve`、`dial.go` 的 publickey |
| FR-7 | `sshconn/hostkey.go` |
| FR-8 | `sshfs/fs.go`、`errno.go`、`handles.go` |
| FR-9 | `fs.go` 的 `Readlink`、`Symlink`、`Getattr`；`rellinks` 交給 WinFsp-FUSE |
| FR-10 | `fs.go` 的 idmap；`uid`、`gid` 交給 WinFsp-FUSE；svc 的 `LookupUser` |
| FR-11、FR-12 | `opts` 的 `FuseArgs` 轉交；`fs.go` 的 `Create`、`Mkdir` 套用 mode |
| FR-13 | `app.Run` 步驟 7、8 與訊號處理；`FS.Destroy` |
| FR-14、FR-15、FR-16、FR-17、FR-25 | `remote/manager.go`、`watchconn.go`、`handles.go` 的世代檢查 |
| FR-18、FR-19 | `opts/table.go` |
| FR-20 | `sshfs-win.wxs`、`build.ps1` |
| FR-21 | 4.3 節的訊息表；`app.Run` 與 `cmd/sshfs-win` 的結束碼 |
| FR-22 | `opts.Parse`、`pathconv` |
| FR-23 | `sshconn/sshconfig.go`、`Resolve` |
| FR-24 | `sshfs/cache.go` |
| NFR-1、NFR-6 | `build.ps1` 以 `CGO_ENABLED=0` 建置；不打包任何 Cygwin 檔案 |
| NFR-3 | `BuildArgs` 的檢查；`Logf` 的使用規則；`HostKeyNo` 只由明確選項觸發 |
| NFR-5 | `Manager` 作廢時結束該世代的全部 goroutine |

## 7. 實作順序

1. **環境檢查**：`go version`、WinFsp 是否安裝、WiX 是否安裝。缺 Go 時停下來回報 team lead，不要自行安裝。
2. **分支**：先看 `git status`。從目前的 HEAD 建立 `feat/go-rewrite`。不 push，不碰 master。
3. `go.mod`、`pathconv`、`opts`（含從 `sshfs/sshfs.c` 抄出 `ssh_opts[]`）。
4. `svc`（純函式部分，再做 `winuser_windows.go`）。
5. `sshconn`：`hostkey` → `dial` → `sshconfig` 與 `Resolve`。
6. `remote`。
7. `sshfs`：`errno`、`handles`、`cache`、`fs`。
8. `app` 與兩個 `cmd`。
9. `build.ps1`、`sshfs-win.wxs`、`.gitignore`。
10. `go build ./...` 與 `go vet ./...` 通過後，通知 tester 開始。
11. tester 回報全部通過後：刪除第 2 節列出的舊檔，更新 `README.md`。

每一步完成後在分支上 commit，只 commit 自己新增或修改的檔案。

## 8. 給測試的接縫

- `opts.Parse`、`svc.BuildArgs`、`pathconv.ToWindows` 是純函式。
- `sshconn.Dial` 接受任意位址，可以連到測試程式內以 `x/crypto/ssh` 與 `pkg/sftp` 架設的伺服器。
- `sshfs.FS` 的方法可以不經掛載直接呼叫（`CallerIDs` 可替換），所以沒有 WinFsp 也能驗證檔案操作、快取與重連。
- `remote.Manager` 的 `DialFunc` 可替換，用來模擬連線失敗、停止回應。
- `app.Run` 的 stdin、stdout、stderr 由 `Stdio` 注入。
- 需要實際掛載的測試以環境變數 `SSHFS_TEST_MOUNT=1` 啟用，沒有 WinFsp 時略過。
