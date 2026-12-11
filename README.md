<h1 align="center">
    <img src="art/sshfs-glow.png" width="256"/>
    <br/>
    <br/>
    SSHFS-Win &middot; SSHFS for Windows
</h1>

<p align="center">
    <b>Download</b><br>
    <a href="https://github.com/billziss-gh/sshfs-win/releases/latest">
        <img src="https://img.shields.io/github/release/billziss-gh/sshfs-win.svg?label=stable&style=for-the-badge"/>
    </a>
    <a href="https://github.com/billziss-gh/sshfs-win/releases">
        <img src="https://img.shields.io/github/release/billziss-gh/sshfs-win/all.svg?label=latest&colorB=e52e4b&style=for-the-badge"/>
    </a>
    <!-- a href="https://chocolatey.org/packages/sshfs">
        <img src="https://img.shields.io/badge/choco-install%20sshfs-black.svg?style=for-the-badge"/>
    </a -->
</p>

<p align="center">
    <b>GUI Frontends</b><br>
    <a href="https://github.com/mhogomchungu/sirikali/releases/latest">
        <img src="https://img.shields.io/github/release/mhogomchungu/sirikali.svg?label=SiriKali&style=for-the-badge"/>
    </a>
    <a href="https://github.com/evsar3/sshfs-win-manager/releases/latest">
        <img src="https://img.shields.io/github/release/evsar3/sshfs-win-manager.svg?label=SSHFS-Win-Manager&style=for-the-badge"/>
    </a>
    <a href="https://github.com/gregorkrebs/neosshwinmanager/releases/latest">
        <img src="https://img.shields.io/github/release/gregorkrebs/neosshwinmanager.svg?label=NEO%20SSH-Win%20Manager&style=for-the-badge"/>
    </a>
    <a href="https://github.com/huangzhenming/sshfs-win-tray/releases/latest">
        <img src="https://img.shields.io/github/release/huangzhenming/sshfs-win-tray.svg?label=sshfs-win-tray&style=for-the-badge"/>
    </a>
</p>

SSHFS-Win is an implementation of [SSHFS](https://github.com/libfuse/sshfs) for Windows. It is written in Go, has its own SSH and SFTP client, and uses [WinFsp](https://github.com/billziss-gh/winfsp) for the file system functionality. It needs neither Cygwin nor an external `ssh.exe`.

## Installation

- Install the latest version of [WinFsp](https://github.com/billziss-gh/winfsp/releases/latest).
- Install the latest version of [SSHFS-Win](https://github.com/billziss-gh/sshfs-win/releases). This version supports x64 only.

Both can also be easily installed with [WinGet](https://github.com/microsoft/winget-cli):

```console
winget install SSHFS-Win.SSHFS-Win
```

## Basic Usage

Once you have installed WinFsp and SSHFS-Win you can map a network drive to a directory on an SSHFS host using Windows Explorer or the `net use` command.


### Windows Explorer

In Windows Explorer select This PC > Map Network Drive and enter the desired drive letter and SSHFS path using the following UNC syntax:

    \\sshfs\REMUSER@HOST[\PATH]

The first time you map a particular SSHFS path you will be prompted for the SSHFS username and password. You may choose to save these credentials with the Windows Credential Manager in which case you will not be prompted again.

In order to unmap the drive, right-click on the drive icon in Windows Explorer and select Disconnect.

<p align="center">
<img src="cap.gif" height="450"/>
</p>

### Command Line

You can map a network drive from the command line using the `net use` command:

```
> net use X: \\sshfs\billziss@mac2018.local
The password is invalid for \\sshfs\billziss@mac2018.local.

Enter the user name for 'sshfs': billziss
Enter the password for sshfs:
The command completed successfully.
```

You can list your `net use` drives:

```
$ net use
New connections will be remembered.


Status       Local     Remote                    Network

-------------------------------------------------------------------------------
             X:        \\sshfs\billziss@mac2018.local
                                                WinFsp.Np
The command completed successfully.
```

Finally you can unmap the drive as follows:

```
$ net use X: /delete
X: was deleted successfully.
```

## UNC Syntax

The complete UNC syntax is as follows:

    \\sshfs\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]
    \\sshfs.r\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]
    \\sshfs.k\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]
    \\sshfs.kr\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]

- `REMUSER` is the remote user (i.e. the user on the SSHFS host whose credentials are being used for access).
- `HOST` is the SSHFS host.
- `PORT` is the remote port on the SSHFS host (optional; default is 22).
- `PATH` is the remote path. This is interpreted as follows:
    - The `sshfs` prefix maps to `HOST:~REMUSER/PATH` on the SSHFS host (i.e. relative to `REMUSER`'s home directory).
    - The `sshfs.r` prefix maps to `HOST:/PATH` on the SSHFS host (i.e. relative to the `HOST`'s root directory).
    - The `sshfs.k` prefix maps to `HOST:~REMUSER/PATH` and uses the ssh keys `id_rsa`, `id_ecdsa` and `id_ed25519` in `%USERPROFILE%/.ssh` (where `%USERPROFILE%` is the home directory of the local Windows user). BEWARE: only keys without a pass phrase are supported.
    - The `sshfs.kr` prefix maps to `HOST:/PATH` and uses the ssh keys `id_rsa`, `id_ecdsa` and `id_ed25519` in `%USERPROFILE%/.ssh`. BEWARE: only keys without a pass phrase are supported.
- `LOCUSER` is the local Windows user (optional; `USERNAME` or `DOMAIN+USERNAME` format).
    - Please note that this functionality is rarely necessary with latest versions of WinFsp.
    - `LOCUSER` must name the Windows user that requests the mount; a mount that names a different local user is refused. (The file system runs as LocalSystem and reads `LOCUSER`'s private key, so allowing any value would let one local user authenticate with another user's key.)

### Host key verification

SSHFS-Win verifies the SSH host key of the server. On the first connection to a host the key is accepted and recorded in `%USERPROFILE%\.ssh\known_hosts` of the local Windows user (or in `etc\known_hosts` in the SSHFS-Win installation directory if the local user cannot be determined). On later connections the mount is refused if the host key has changed, which protects the password or key exchange against man-in-the-middle attacks.

If the host key legitimately changes (for example after reinstalling the server), remove the old entry, e.g. `ssh-keygen -R "[HOST]:PORT"` (or `ssh-keygen -R HOST` for port 22), and mount again.

### SSH configuration file

SSHFS-Win reads `~/.ssh/config` of the local Windows user (or the file given with `-F`), so `HOST` may be an alias defined there. These keywords are used; all others are ignored:

- `Host`
- `HostName`
- `User`
- `Port`
- `IdentityFile`

Command line options take precedence over the file. The default keys are only used if neither specifies `IdentityFile`.

For mapped network drives the file, the private keys it names and `known_hosts` must be inside the profile directory of the local Windows user, because the file system runs as LocalSystem. Links (junctions and symbolic links) must not lead out of the profile, and junctions and absolute symbolic links are never followed. `Include` is ignored.

If the file cannot be parsed, SSHFS-Win prints a warning and ignores the whole file. This includes `Match` blocks with criteria that are not supported, such as `Match exec`.

### Not supported

- Private keys with a pass phrase.
- ssh-agent (including the Windows OpenSSH agent and Pageant).
- `ProxyJump`, `ProxyCommand`, `directport`, `slave`, `passive` and SSH protocol 1. Using these options is an error. See [Using Jump Hosts](#using-jump-hosts) for an alternative.
- Compression, multiple connections (`max_conns`), `idmap=file` and an external `ssh_command`. These options are accepted with a warning but have no effect.

## GUI front ends

There are currently 4 GUI front ends for SSHFS-Win: [SiriKali](https://mhogomchungu.github.io/sirikali/), [SSHFS-Win-Manager](https://github.com/evsar3/sshfs-win-manager), [NEO SSH-Win Manager](https://github.com/gregorkrebs/neosshwinmanager) and [sshfs-win-tray](https://github.com/huangzhenming/sshfs-win-tray).

### SiriKali

[SiriKali](https://mhogomchungu.github.io/sirikali/) is a GUI front end for SSHFS-Win (and other file systems). Instructions on setting up SiriKali for SSHFS-Win can be found at this [link](https://github.com/mhogomchungu/sirikali/wiki/Frequently-Asked-Questions#90-how-do-i-add-options-to-connect-to-an-ssh-server). Please report problems with SiriKali in its [issues](https://github.com/mhogomchungu/sirikali/issues) page.

SiriKali supports:

- Password authentication.
- Public key authentication.
- Key Agents and KeePass 2.

### SSHFS-Win-Manager

[SSHFS-Win-Manager](https://github.com/evsar3/sshfs-win-manager) is a new GUI front end specifically for SSHFS-Win with a user-friendly and intuitive interface. SSHFS-Win-Manager integrates well with Windows and can be closed to the system tray. Please report problems with SSHFS-Win-Manager in its [issues](https://github.com/evsar3/sshfs-win-manager/issues) page.

SSHFS-Win-Manager supports:

- Password authentication.
- Public key authentication.

### NEO SSH-Win Manager

[NEO SSH-Win Manager](https://github.com/gregorkrebs/neosshwinmanager) is a modern GUI front end for SSHFS-Win, built with Python and PyQt6. It mounts remote SSH filesystems as Windows drive letters with one click, integrates with the Windows system tray, offers multi-user accounts with encrypted credential storage, per-user language, a live remote system info panel and a built-in SSH terminal. Please report problems with NEO SSH-Win Manager in its [issues](https://github.com/gregorkrebs/neosshwinmanager/issues) page.

NEO SSH-Win Manager supports:

- Password authentication.
- Public key authentication.
- SSH certificate authentication.

### sshfs-win-tray

[sshfs-win-tray](https://github.com/huangzhenming/sshfs-win-tray) is a small GUI and tray front end for SSHFS-Win, written in Rust. It is a single portable ~600 KB exe with no installer and no runtime dependencies. It keeps a list of connections, mounts them as drive letters via `sshfs-win.exe svc`, and can connect at startup and reconnect automatically; the tray icon shows the connection status. Please report problems with sshfs-win-tray in its [issues](https://github.com/huangzhenming/sshfs-win-tray/issues) page.

sshfs-win-tray supports:

- Password authentication (saved passwords are encrypted with Windows DPAPI).
- Public key authentication.

## Using Jump Hosts

sshfs-win itself does not currently support ssh tunneling, but something similar can be achieved using the built-in openSSH of windows.

- use openSSH t create a local port forward through the jump host to the target
  ```
  ssh -L <origin port of jump connection>:<target of tunnel>:<port of target to target> <adress of tunnel jump host>
  ```
  All standard settings of the ssh config may be used in this step.

  Reference example ssh config:
  ```
  create the file C:\Users\<UserName>\.ssh\config and/or add the following lines:

  Host <jump host alias>
    Hostname <adress of jump host>
    User <user name at jump host>
    IdentityFile <path to private key for login to the jump host, may have a pass phrase>
    IdentitesOnly yes
  ```
- connect to the target server using the following
  ```
  \\sshfs\REMUSER@localhost!<origin port of jump connection>
  ```
  or similar.


## Advanced Usage

It is possible to use the `sshfs-win.exe` and `sshfs.exe` programs directly for advanced usage scenarios. Both programs can be found in the `bin` subdirectory of the `SSHFS-Win` installation (usually `\Program Files\SSHFS-Win\bin`).

The `sshfs-win.exe` program is useful to launch `sshfs.exe` from a `cmd.exe` prompt (`sshfs-win cmd`) or to run it under the control of the [WinFsp Launcher](https://github.com/billziss-gh/winfsp/wiki/WinFsp-Service-Architecture) (`sshfs-win svc`). The `sshfs-win.exe` program has the following usage:

```
usage: sshfs-win cmd SSHFS_COMMAND_LINE
    SSHFS_COMMAND_LINE  command line to pass to sshfs

usage: sshfs-win svc PREFIX X: [LOCUSER] [SSHFS_OPTIONS]
    PREFIX              Windows UNC prefix (note single backslash)
                        \sshfs[.SUFFIX]\[LOCUSER=]REMUSER@HOST[!PORT][\PATH]
                        sshfs: remote user home dir
                        sshfs.r: remote root dir
                        sshfs.k: remote user home dir with key authentication
                        sshfs.kr: remote root dir with key authentication
    LOCUSER             local user (DOMAIN+USERNAME)
    REMUSER             remote user
    HOST                remote host
    PORT                remote port
    PATH                remote path (relative to remote home or root)
    X:                  mount drive
    SSHFS_OPTIONS       additional options to pass to SSHFS
```

The `sshfs.exe` program has a command line compatible with upstream SSHFS (`sshfs [user@]host:[dir] mountpoint [options]`). Use `sshfs -h` for a list of options.

## Passing options to sshfs for mapped network drives

When using mapped network drives created in Windows Explorer or using "net use", you can't directly pass options to sshfs. You can, however, pass them via a registry patch. When you then map a network drive or use "net use", the options are automatically passed in the background. Registry patches for common issues below are provided and serve as an example.

## Preventing timeouts

A connection will timeout after some minutes when nothing is transferred. To prevent this, pass e.g. "-o ServerAliveInterval=30" as SSHFS_OPTIONS. A keep-alive request is sent every 30 seconds.

Map network drive or "net use": Use the provided "ServerAliveInterval.reg" registry patch.

## Setting looser permissions for new files and directories

On a shared file server, the default permissions for new files created may be too strict and prevent others from reading and writing them. To set looser permissions, pass e.g. "-o create_file_umask=0117,create_dir_umask=0007" as SSHFS_OPTIONS. This will allow owner/group read and write permissions on new files and owner/group read, write and execute permissions on new directories.

Map network drive or "net use": Use the provided "GroupReadWrite.reg" registry patch.

## Project Organization

- `cmd/sshfs` is the `sshfs.exe` program.
- `cmd/sshfs-win` is the `sshfs-win.exe` program, which implements the "Map Network Drive" functionality.
- `internal/app` is the main program shared by both.
- `internal/opts` parses the sshfs command line, and `internal/pathconv` converts Cygwin style paths in it.
- `internal/svc` converts UNC paths from the WinFsp Launcher to sshfs arguments.
- `internal/sshconn` connects to the server: authentication, host keys and the ssh configuration file.
- `internal/remote` manages the connection: keep-alive, timeouts and reconnecting.
- `internal/sshfs` is the file system.
- `sshfs-win.wxs` is the WiX file that describes the SSHFS-Win installer.
- `build.ps1` builds the programs and packages them into an MSI.

## Building

In order to build SSHFS-Win you will need:

- [Go](https://go.dev) 1.26 or later.
- [WiX toolset](http://wixtoolset.org) v3, to build the MSI installer (optional).

To build, issue the following from the sshfs-win repository:

```
powershell -ExecutionPolicy Bypass -File build.ps1
```

The programs are placed in `.build\x64-go\root\bin` and the installer in `.build\x64\dist`. WiX is found using the `-WixDir` parameter, the `WIX` environment variable or the `PATH`, in this order; without it the installer is not built.

WinFsp is not needed to build SSHFS-Win, but it is needed to run it.

## License

SSHFS-Win uses the same license as SSHFS, which is GPLv2+. It interfaces with WinFsp which is GPLv3 with a FLOSS exception.

It also includes the following components:

- [cgofuse](https://github.com/winfsp/cgofuse): MIT
- [ssh_config](https://github.com/kevinburke/ssh_config): MIT
- [sftp](https://github.com/pkg/sftp): BSD 2-clause
- [fs](https://github.com/kr/fs): BSD 3-clause
- [Go](https://go.dev) and its `x/crypto`, `x/sys` and `x/term` packages: BSD 3-clause
