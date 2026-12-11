# SSHFS-Win Go 重寫：需求文件

狀態：已確認（Q1、Q2、Q3 已由使用者決定，見第 7 節）。

## 1. 背景與目標

### 現況
SSHFS-Win 目前由四個部分組成：

| 部分 | 說明 |
|---|---|
| `sshfs-win.c` | 約 400 行的啟動器。把 WinFsp Launcher 傳來的 UNC 路徑轉成 sshfs 參數後 `execve` 執行 `sshfs.exe` |
| `sshfs/` submodule + `patches/` | 上游 libfuse/sshfs（C），加上 6 個 patch，用 Cygwin + meson 建置 |
| Cygwin 執行環境 | `cygwin1.dll`、GLib、Cygwin 版 `ssh.exe`，全部打包進安裝包 |
| `sshfs-win.wxs` | WiX 安裝程式，向 WinFsp Launcher 註冊 `sshfs`、`sshfs.r`、`sshfs.k`、`sshfs.kr` 四個服務 |

### 問題
- 執行期依賴 Cygwin，安裝包大，建置流程需要 Cygwin、meson、patch。
- C 程式使用固定大小 buffer，安全修正要逐一處理。
- 連線卡死、重連這類問題要靠 patch 上游 sshfs 才能修（`40-dead-ssh.patch`、`50-reconnect-hangs.patch`）。

### 目標
用 Go 重寫，產出不依賴 Cygwin、也不依賴外部 `ssh.exe` 的原生 Windows 執行檔，直接透過 WinFsp 提供 SFTP 檔案系統。保留現有使用者的操作方式：對應網路磁碟機、`net use`、UNC 語法，以及 GUI 前端呼叫 `sshfs.exe` 的命令列。

## 2. 使用情境

- **US-1** 使用者在檔案總管「連線網路磁碟機」輸入 `\\sshfs\user@host`，輸入密碼後得到一個磁碟機代號，可以瀏覽、讀寫遠端家目錄。
- **US-2** 使用者執行 `net use X: \\sshfs.kr\user@host!2222\var\log`，用自己 `.ssh` 下的私鑰登入，掛載遠端 `/var/log`。
- **US-3** 筆電休眠或網路中斷後恢復，磁碟機自動重連；中斷期間檔案總管不會卡死，只會很快回報錯誤。
- **US-4** 管理員套用 `GroupReadWrite.reg` 或 `ServerAliveInterval.reg`，之後對應的磁碟機自動帶上這些選項。
- **US-5** 伺服器的 host key 被換掉時，掛載被拒絕，使用者看到明確的錯誤。
- **US-6** 使用者執行 `net use X: /delete` 或在檔案總管中斷線，行程乾淨結束。
- **US-7** 使用者用 SiriKali 或 SSHFS-Win-Manager 這類 GUI 前端掛載。前端照舊呼叫 `sshfs.exe user@host:/path X: -o ...`，不需要改設定。
- **US-8** 使用者在 `~/.ssh/config` 定義主機別名與金鑰檔，用 `\\sshfs.k\alias` 掛載。

## 3. 功能需求

### 啟動與參數
- **FR-1 svc 模式**：`sshfs-win.exe svc PREFIX X: [LOCUSER] [SSHFS_OPTIONS]`，參數語法與現有版本相同。`PREFIX` 格式為
  `\sshfs[.r|.k|.kr]\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]`。
- **FR-2 路徑對應**：服務類別的登錄值 `sshfs.rootdir` 為 1 時，`PATH` 相對於遠端根目錄；否則相對於 `REMUSER` 的家目錄。
- **FR-3 輸入驗證**：
  - `REMUSER@HOST` 為空或以 `-` 開頭時拒絕。
  - `PORT` 必須是純數字，且在 1–65535 之間。
  - UNC 中的 `LOCUSER` 必須等於 Launcher 傳入的呼叫者（`%U`，比對時不分大小寫，可帶或不帶網域）；不相符時拒絕掛載。
  - 任何長度的參數都不得被截斷。
- **FR-4 cmd 模式**：`sshfs-win.exe cmd ARGS...` 的行為等同 `sshfs.exe ARGS...`。
- **FR-22 sshfs.exe 命令列**：提供 `sshfs.exe`，語法為 `sshfs [user@]host:[dir] mountpoint [options]`。
  - `host:` 代表遠端家目錄，`host:dir` 相對於家目錄，`host:/dir` 為絕對路徑；支援 `[IPv6]:dir`。
  - `mountpoint` 接受 `X:`、`*`（自動選磁碟機代號）、`\\.\X:`（Mount Manager 掛載，原樣交給 WinFsp；預期需要系統管理員權限，未實測）、空目錄路徑。
  - 旗標：`-o opt[,opt...]`、`-p PORT`、`-F ssh設定檔`、`-C`、`-f`、`-s`、`-d`、`-v`、`-h`/`--help`、`-V`/`--version`、`--VolumePrefix=...`。
  - 選項中的 Cygwin 風格路徑要能用：`/cygdrive/c/...` 視為 `C:\...`，`/dev/null` 視為空裝置，`~` 視為使用者家目錄，`C:/...` 與 `C:\...` 皆可。

### 驗證
- **FR-5 密碼驗證**：
  - 帶 `password_stdin` 時從 stdin 讀一行作為密碼。
  - 帶 `password_stdout` 時，第一次連線完成後在 stdout 回報 `OK` 或 `KO`，之後不再寫入 stdout。svc 模式在服務類別的 `Credentials` 為 1 時自動帶這兩個選項。
  - 沒有 `password_stdin` 且 stdin 是主控台時，在主控台提示輸入密碼（不回顯）。
  - 伺服器只開 keyboard-interactive 時，用同一組密碼回答。
  - 重連時重用同一組密碼，不再提示或回報。
- **FR-6 金鑰驗證**：
  - 使用 `IdentityFile` 選項或 `~/.ssh/config` 指定的私鑰；都沒有時依序嘗試本機使用者 `.ssh` 下的 `id_rsa`、`id_ecdsa`、`id_ed25519`。
  - svc 模式在 `Credentials` 不為 1 時只允許 publickey。
  - 不支援有 passphrase 的金鑰，遇到時明確報錯。
- **FR-7 Host key 驗證**：
  - `StrictHostKeyChecking` 支援 `accept-new`、`yes`、`no`。svc 模式預設 `accept-new`；`sshfs.exe` 預設 `accept-new`（原本 OpenSSH 的 `ask` 在沒有主控台時無法互動）。
  - `accept-new`：第一次連到某主機時接受並記錄 host key；之後 host key 不同則拒絕連線，並輸出可辨識的錯誤訊息。
  - svc 模式的 known_hosts 位置：本機使用者的 `%USERPROFILE%\.ssh\known_hosts`；無法判定本機使用者時改用安裝目錄下的 `etc\known_hosts`。
  - 檔案格式與 OpenSSH 相容（含非 22 埠的 `[host]:port` 寫法與雜湊過的主機名），既有的 known_hosts 可以直接沿用。
- **FR-23 ssh 設定檔**：讀取使用者的 `~/.ssh/config`（或 `-F` 指定的檔案），支援 `Host`、`HostName`、`User`、`Port`、`IdentityFile` 五個關鍵字。命令列選項優先於設定檔。設定檔中其他關鍵字忽略。

### 檔案系統
- **FR-8 檔案操作**：支援列目錄、取得屬性、開檔、讀、寫、建立、刪除、建立與刪除目錄、改名（目標已存在時覆蓋）、截斷、設定時間、設定權限、查詢磁碟空間、flush。
- **FR-9 符號連結**：可讀取與建立遠端符號連結。支援 `rellinks`（絕對路徑連結轉成相對於掛載點）、`transform_symlinks`、`follow_symlinks`。
- **FR-10 擁有者對應**：
  - 支援 `uid=`、`gid=`（含 `-1` 代表掛載者本人）。
  - 支援 `idmap=user`（遠端登入者的 uid 對應到本機掛載者）與 `idmap=none`。
  - svc 模式把檔案顯示為呼叫者（`%U`）擁有。
- **FR-11 新檔權限**：支援 `create_file_umask`、`create_dir_umask`、`create_umask`、`umask` 選項。
- **FR-12 掛載呈現**：掛載為指定的磁碟機代號；帶 `VolumePrefix` 時以網路磁碟機呈現（`net use` 可列出、UNC 前綴正確）；支援 `volname=`、`fstypename=`／`FileSystemName=`。svc 模式的檔案系統名稱為 `SSHFS`。
- **FR-13 卸載**：`net use X: /delete`、檔案總管中斷連線、Launcher 停止服務、Ctrl-C 時，行程在 5 秒內結束，不留殘存行程。
- **FR-24 目錄快取**：屬性與目錄內容快取 20 秒，本機的寫入、建立、刪除、改名會立即讓相關項目失效。`dir_cache=no`／`cache=no` 可關閉，`dcache_timeout=N` 可調整秒數。

### 連線可靠性
- **FR-14 Keepalive**：`ServerAliveInterval=N` 每 N 秒送一次 keepalive，連續 `ServerAliveCountMax` 次沒有回應即判定連線已斷。svc 模式預設 15 與 3；`sshfs.exe` 預設不送（與 OpenSSH 相同）。
- **FR-15 連線逾時**：`ConnectTimeout=N` 限制建立連線（含交握與驗證）的時間。`reply_timeout=N`：有請求等待中而伺服器 N 秒內沒有任何回應時，主動放棄該連線。svc 模式預設 10 與 60。
- **FR-16 自動重連**：帶 `reconnect` 時，連線中斷後下一次檔案操作觸發重連。`reconnect_delay=N`：重連失敗後 N 秒內的操作直接回報 I/O 錯誤。svc 模式預設開啟重連，延遲 5 秒。不帶 `reconnect` 時，連線中斷後行程結束並卸載。
- **FR-17 不卡死**：連線中斷時，等待中的操作全部以錯誤返回；重連前開啟的檔案控制代碼之後的操作回報 I/O 錯誤。
- **FR-25 延後連線**：`delay_connect` 時先掛載，第一次檔案操作才連線。

### 選項
- **FR-18 選項分類**：每個 `-o` 選項屬於下列其中一類。
  - **已實作**：本文件其他 FR 提到的全部選項，加上 `Port`、`User`、`HostName`、`IdentityFile`、`UserKnownHostsFile`、`StrictHostKeyChecking`、`PreferredAuthentications`、`PasswordAuthentication`、`PubkeyAuthentication`、`KbdInteractiveAuthentication`、`Ciphers`、`MACs`、`KexAlgorithms`、`HostKeyAlgorithms`、`LogLevel`、`sshfs_debug`、`sshfs_verbose`、`debug`、`verbose`、`no_check_root`、`sshfs_sync`、`max_read`、`max_write`。
  - **接受但不作用**（輸出一行警告後繼續）：`ssh_command`、`Compression`／`-C`、`max_conns`、`no_readahead`、`sync_readdir`、`direct_io`、`disable_hardlink`、`workaround=`、`idmap=file`、`uidfile`、`gidfile`、`nomap`、`sftp_server`、`ssh_protocol=2`，以及上游 sshfs 會轉給 ssh 的其他 OpenSSH 選項名稱。
  - **拒絕**（報錯，結束碼 1，不掛載）：`ProxyJump`、`ProxyCommand`、`directport`、`slave`、`passive`、`ssh_protocol=1`、`-1`。靜默忽略這些選項會連到錯誤的主機或以錯誤的方式連線。
  - **其餘**：原樣交給 WinFsp-FUSE 處理（例如 `allow_other`、`large_read`、`kernel_cache`、`max_readahead`）；WinFsp-FUSE 不認得時由它報錯，與現有版本相同。
- **FR-19 登錄檔範例**：現有的 `GroupReadWrite.reg` 與 `ServerAliveInterval.reg` 不修改即可使用。

### 安裝與診斷
- **FR-20 安裝程式**：MSI 安裝後，WinFsp Launcher 下有 `sshfs`、`sshfs.r`、`sshfs.k`、`sshfs.kr` 四個服務，登錄值（`Executable`、`CommandLine`、`Security`、`JobControl`、`Credentials`、`sshfs.rootdir`）與現有版本相同。安裝目錄的 `bin` 下有 `sshfs-win.exe` 與 `sshfs.exe`，不含任何 Cygwin 檔案。
- **FR-21 診斷輸出**：錯誤訊息寫到 stderr，內容足以分辨「驗證失敗」「host key 不符」「連不上主機」「參數錯誤」。svc 模式參數錯誤時結束碼為 2；其他失敗結束碼為 1。`-d`、`debug`、`sshfs_debug` 會輸出除錯訊息。

## 4. 非功能需求

- **NFR-1 無外部執行期依賴**：執行期只需要 WinFsp，不需要 Cygwin、GLib、`ssh.exe`。
- **NFR-2 平台**：Windows 10 / 11 x64，WinFsp 2.x。
- **NFR-3 安全**：
  - UNC 路徑中的任何內容都不能被解讀成選項或指令。
  - 密碼與私鑰內容不得出現在日誌、錯誤訊息或行程參數中。
  - svc 模式不可用其他本機使用者的私鑰或 known_hosts（FR-3 的 LOCUSER 檢查）。
  - 只有明確傳入 `StrictHostKeyChecking=no` 才關閉 host key 驗證。
- **NFR-4 效能**：1 GB 檔案的循序讀寫可以完成且內容正確；同時進行多個讀寫時互不阻塞。不設吞吐量數字。
- **NFR-5 穩定性**：連續斷線重連 100 次後，行程的記憶體與 goroutine 數量沒有持續成長。
- **NFR-6 建置**：只用 Go 工具鏈（`CGO_ENABLED=0`）即可建出兩個執行檔；WiX 只用於打包 MSI。
- **NFR-7 授權**：維持 GPLv2+；引用的套件授權必須相容。

## 5. 驗收標準

| 編號 | 條件 | 對應 |
|---|---|---|
| AC-1 | 給定 README 中四種 UNC 前綴與 `LOCUSER=`、`!PORT`、`\PATH` 的各種組合，解析出的主機、使用者、埠、遠端路徑正確 | FR-1, FR-2 |
| AC-2 | `-ofoo@host`、空的 user@host、`!22x`、`!0`、`!70000`、LOCUSER 與呼叫者不符，各自被拒絕，結束碼 2，且沒有發起任何網路連線 | FR-3, FR-21, NFR-3 |
| AC-3 | 正確密碼從 stdin 輸入時 stdout 得到 `OK` 並完成掛載；錯誤密碼得到 `KO`，行程以非零結束碼結束 | FR-5 |
| AC-4 | 用無 passphrase 的 `id_rsa` 與 `id_ed25519` 各自能登入；有 passphrase 的金鑰得到明確錯誤 | FR-6 |
| AC-5 | 第一次連線後 known_hosts 多一筆記錄；換掉伺服器 host key 後再連線被拒絕；OpenSSH 產生的 known_hosts（含雜湊主機名）可被接受 | FR-7 |
| AC-6 | 在掛載的磁碟機上建立、寫入、讀回、改名（含覆蓋）、截斷、刪除檔案與目錄，結果與遠端實際狀態一致 | FR-8 |
| AC-7 | 遠端的絕對與相對符號連結都能在掛載點內被正確解讀 | FR-9 |
| AC-8 | 遠端 uid 與本機不同時，掛載者仍能讀寫自己在遠端有權限的檔案 | FR-10 |
| AC-9 | 帶 `create_file_umask=0117,create_dir_umask=0007` 掛載後，新檔在遠端為 0660、新目錄為 0770 | FR-11, FR-19 |
| AC-10 | `net use` 列出該磁碟機與正確的 UNC 路徑；檔案系統名稱為 `SSHFS` | FR-12 |
| AC-11 | `net use X: /delete` 或 Ctrl-C 後 5 秒內行程消失 | FR-13 |
| AC-12 | 伺服器停止回應（不關閉 TCP）後，在 `ServerAliveInterval × ServerAliveCountMax` 加 5 秒內，等待中的操作以錯誤返回 | FR-14, FR-15, FR-17 |
| AC-13 | 伺服器重啟後，下一次檔案操作成功，不需重新掛載；重啟前開啟的檔案控制代碼回報錯誤 | FR-16, FR-17 |
| AC-14 | 伺服器無法連線期間，連續 50 次操作的總耗時不超過一次 `ConnectTimeout` 加 5 秒 | FR-16, FR-17 |
| AC-15 | 「接受但不作用」的選項產生警告且掛載成功；「拒絕」的選項報錯、結束碼 1、沒有發起連線 | FR-18 |
| AC-16 | 安裝後四個服務的登錄值與現有 `sshfs-win.wxs` 一致；安裝目錄沒有 `cygwin1.dll` 與 `ssh.exe` | FR-20, NFR-1 |
| AC-17 | 以 `-d` 執行並輸入密碼，輸出中找不到密碼字串 | NFR-3 |
| AC-18 | 1 GB 檔案寫入後讀回，雜湊值相同 | NFR-4 |
| AC-19 | 斷線重連 100 次後，記憶體與 goroutine 數量回到穩定水位 | NFR-5 |
| AC-20 | `sshfs.exe` 能解析下列命令列並得到正確的主機、路徑、掛載點與選項：`user@host:`、`user@host:dir`、`user@host:/dir`、`[::1]:/dir`、`-p 2222`、`-o a,b=c -o d`、含 `\,` 跳脫的選項值 | FR-22 |
| AC-21 | `-oIdentityFile=/cygdrive/c/Users/x/.ssh/id_rsa`、`-oUserKnownHostsFile=/dev/null`、`-oIdentityFile=~/.ssh/key` 各自對應到正確的 Windows 路徑 | FR-22 |
| AC-22 | SSHFS-Win-Manager 與 SiriKali 文件中的典型命令列（含 `-ovolname=`、`-oidmap=user`、`-ouid=-1`、`-ogid=-1`、`-oumask=000`、`-ocreate_umask=000`、`-omax_readahead=1GB`、`-oallow_other`、`-olarge_read`、`-okernel_cache`、`-ofollow_symlinks`、`-oStrictHostKeyChecking=no`、`-oUserKnownHostsFile=/dev/null`、`-opassword_stdin`）可以完成掛載 | FR-18, FR-22 |
| AC-23 | `~/.ssh/config` 中定義 `Host alias` 與 `HostName`、`User`、`Port`、`IdentityFile` 後，以 `alias:` 可以連線；命令列的 `-p` 蓋過設定檔的 `Port` | FR-23 |
| AC-24 | 列目錄後 20 秒內再次取得屬性不產生新的 SFTP 請求；本機刪除檔案後立即列目錄看不到該檔 | FR-24 |
| AC-25 | 帶 `delay_connect` 且伺服器離線時掛載成功，伺服器上線後第一次操作成功 | FR-25 |

AC-1、2、15、20、21 可用單元測試驗證。AC-3 到 5、9、12 到 14、17、19、23 到 25 需要測試用 SSH 伺服器（測試程式內建）。AC-6 到 8、10、11、18、22 需要本機裝有 WinFsp 才能實際掛載；沒有 WinFsp 時只能驗到 SFTP 層，並在測試報告中註明。AC-16 需要 WiX。

## 6. 範圍外

- GUI 前端本身（只保證它們呼叫的命令列可用）。
- 有 passphrase 的私鑰、互動式 passphrase 輸入。
- ssh-agent（Windows OpenSSH agent、Pageant）。
- ProxyJump、ProxyCommand、連線壓縮。
- `~/.ssh/config` 中五個關鍵字以外的設定。
- x86（32 位元）與 ARM64 版本。
- 上游 sshfs 的 `slave`/`passive` 模式、`directport`、`max_conns` 多連線、`idmap=file`、SSH 協定第 1 版。
- 在 Cygwin 環境內執行。
- 程式碼簽章流程（沿用現狀）。

## 7. 待確認問題

| 編號 | 問題 | 狀態 |
|---|---|---|
| Q1 | SSH 連線實作方式 | **已決定：純 Go**（不呼叫 `ssh.exe`） |
| Q2 | 相容範圍 | **已決定：(b)** 提供命令列相容的 `sshfs.exe`，GUI 前端可直接使用 |
| Q3 | 程式碼位置 | **已決定：(a)** 同一個 repo 的 `feat/go-rewrite` 分支，Go 取代 C 與 submodule；不動 master、不 push |
| Q4 | 本機是否有 Go、WinFsp、WiX | 未回覆。不阻擋設計。developer 開工時先檢查，缺少時回報 team lead |
| Q5 | 吞吐量目標 | 採暫定假設：不設數字 |
| Q6 | `~/.ssh/config` | 採暫定假設：支援五個關鍵字（FR-23） |
| Q7 | ssh-agent | 採暫定假設：第一版不支援 |
