<p align="center">
  <img src="assets/logo.png" width="128" alt="psnap logo">
</p>

<h1 align="center">psnap</h1>

<p align="center">
  Automatically download PS5 screenshots and video clips from the PlayStation cloud to your Mac.
</p>

<p align="center">
  <a href="https://github.com/prvrtl/psnap/actions/workflows/ci.yml"><img src="https://github.com/prvrtl/psnap/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/prvrtl/psnap/releases/latest"><img src="https://img.shields.io/github/v/release/prvrtl/psnap" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/prvrtl/psnap" alt="License"></a>
</p>

---

A PS5 can upload captures to the PlayStation cloud, but they can only be saved one at a time through the PlayStation App, and they are deleted after 14 days.

psnap is a small background agent for macOS that downloads new captures as they appear. Pointed at an iCloud Drive folder, it makes them available on iPhone and iPad through the Files app as well.

```
 psnap  v0.1.0 · cloud captures → your folder

 1 Status  2 Settings  3 Log
╭──────────────────────────────────────────────────────────╮
│  ● PSN        Signed in · valid for 9 days               │
│  ● Agent      Running in background · checks every 15m   │
│  ● Last sync  4m ago · 14:02                             │
│    Next sync  in 11m                                     │
│                                                          │
│    Folder     iCloud Drive › PS5 Captures                │
│    Saving     Photos + Videos · one folder               │
│    Version    v0.1.0 · updates automatically             │
│                                                          │
│  s  Sync now       l  Sign in again    i  Restart agent  │
│  o  Open folder    u  Remove agent                       │
╰──────────────────────────────────────────────────────────╯
```

## Features

- Runs in the background and starts automatically at login
- Signs in through Safari, with full support for passkeys and two-factor authentication
- Saves to any folder, with a shortcut for iCloud Drive
- Downloads only new captures; deleted or moved files are never downloaded again
- Fetches the highest quality available in the cloud
- Rate-limits requests and backs off on errors
- Updates itself when a new release is published
- Includes a terminal dashboard and scriptable commands

## Requirements

- macOS on Apple silicon or Intel
- A PS5 with auto-upload turned on: **Settings → Captures and Broadcasts → Auto-Upload**

## Installation

Download the latest release into `~/.local/bin`:

```sh
mkdir -p ~/.local/bin
curl -L https://github.com/prvrtl/psnap/releases/latest/download/psnap-darwin-universal.tar.gz | tar xz -C ~/.local/bin
```

If `~/.local/bin` is not on your `PATH` yet, add it:

```sh
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc && source ~/.zshrc
```

A user-owned folder lets psnap update itself without `sudo`.

### Other options

With Go 1.27 or later:

```sh
go install github.com/prvrtl/psnap@latest
```

From source:

```sh
git clone https://github.com/prvrtl/psnap
cd psnap
make install PREFIX=$HOME/.local
```

## Quick start

Run `psnap` to open the dashboard, then:

1. Press `l` to sign in. A Safari window opens; sign in to your PlayStation account and it closes automatically.
2. Press `2` to open **Settings** and select the download folder. Press `c` for iCloud Drive or `enter` to choose another folder.
3. Press `1` to return to **Status** and `i` to start the background agent.

The first sync downloads every capture currently in the cloud. Subsequent syncs download only new ones.

The same setup from the command line:

```sh
psnap setup --dir icloud --videos
psnap login
psnap install
```

## Usage

| Command | Description |
| --- | --- |
| `psnap` | Open the dashboard |
| `psnap setup` | Change settings (see below) |
| `psnap login` | Sign in to PSN through Safari |
| `psnap sync` | Download new captures immediately |
| `psnap install` | Install and start the background agent |
| `psnap uninstall` | Stop and remove the background agent |
| `psnap status` | Show settings, sign-in state and the last sync |
| `psnap upgrade` | Update to the latest release |

### Settings

| Flag | Default | Description |
| --- | --- | --- |
| `--dir` | `~/Downloads/PS5_Capture` | Download folder. `icloud` means `iCloud Drive/PS5 Captures` |
| `--photos` | `true` | Download screenshots |
| `--videos` | `false` | Download video clips |
| `--by-game` | `false` | Create a sub-folder for each game |
| `--interval` | `15m` | Time between checks, from `15m` to `168h` |
| `--auto-update` | `true` | Install new releases automatically |

Changes are picked up by a running agent on its next check.

A new `--dir` or `--by-game` applies to new captures only. Files already downloaded stay where they are and are not downloaded again; move them yourself if you want them in the new place.

## How it works

psnap talks to the same API as the PlayStation App. Signing in happens in Safari, so psnap never sees your password; it stores only a refresh token in `~/Library/Application Support/psnap`, readable by your user alone.

On each check the agent lists the captures in the cloud and downloads those uploaded since the previous check. Files are written to a staging folder and moved into place once complete, so iCloud Drive never uploads a partial file. Each file keeps its upload time as its modification date, so folders sort chronologically.

A few times a day the agent also checks for a new psnap release. Updates are verified against a SHA-256 checksum and a self-test before the binary is replaced.

The agent runs as a standard LaunchAgent (`io.github.prvrtl.psnap`) and logs to `~/Library/Logs/psnap.log`. The log is also shown in the dashboard's **Log** tab.

### Quality

The cloud stores re-encoded copies of each capture. psnap downloads the best version available:

| Type | Format |
| --- | --- |
| Screenshots | JPEG at full resolution, up to 4K |
| Video clips | 1080p60 H.264 MP4 |

Original files, including HDR video, remain on the console and can be copied to a USB drive from the PS5 Media Gallery.

## Troubleshooting

**A notification asks to sign in again**
PSN sessions last about 10 days. Run `psnap login` or press `l` in the dashboard.

**Safari does not open during sign-in**
Your terminal needs permission to control Safari. Enable it in **System Settings → Privacy & Security → Automation**.

**Some captures are listed as unavailable**
The console did not finish uploading them. They cannot be downloaded from the cloud but are still on the PS5.

**Long video clips are missing**
The PS5 only auto-uploads clips up to 3 minutes long at 1080p or lower.

**psnap cannot update itself**
The binary is in a folder your user cannot write to, such as `/usr/local/bin`. Run `sudo psnap upgrade` or reinstall to `~/.local/bin`.

**The agent stopped working after the binary was moved**
The agent still points to the old location. Run `psnap install` again.

## Uninstall

```sh
psnap uninstall
rm ~/.local/bin/psnap
rm -rf ~/Library/Application\ Support/psnap ~/Library/Logs/psnap.log
```

Downloaded captures are not removed.

## Disclaimer

psnap is not affiliated with, endorsed or sponsored by Sony Interactive Entertainment. PlayStation and PS5 are trademarks of Sony Interactive Entertainment Inc. psnap relies on an unofficial API that may change without notice.

## License

[MIT](LICENSE)
