<p align="center">
  <img src="assets/logo.png" width="128" alt="psnap">
</p>

<h1 align="center">psnap</h1>

<p align="center">
  Your PS5 screenshots and clips, on your Mac and iPhone, without lifting a finger.
</p>

<p align="center">
  <a href="https://github.com/prvrtl/psnap/actions/workflows/ci.yml"><img src="https://github.com/prvrtl/psnap/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://github.com/prvrtl/psnap/releases/latest"><img src="https://img.shields.io/github/v/release/prvrtl/psnap" alt="release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/prvrtl/psnap" alt="license"></a>
</p>

---

The PS5 uploads your captures to the PlayStation cloud, but getting them out means saving them one by one in the PlayStation App, and they're deleted after 14 days.

psnap runs quietly in the background on your Mac and downloads every new capture as soon as it shows up. Point it at a folder in iCloud Drive and your captures appear in the Files app on your iPhone too.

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
│                                                          │
│  s  Sync now       l  Sign in again    i  Restart agent  │
│  o  Open folder    u  Remove agent                       │
╰──────────────────────────────────────────────────────────╯
```

## Features

- Runs in the background and starts with your Mac
- Signs in through Safari, so passkeys and two-factor work as usual
- Saves to any folder, with a one-key shortcut for iCloud Drive
- Downloads only what's new, and never brings back files you deleted
- Grabs the best quality the cloud has: 4K screenshots, 1080p60 clips
- Easy on Sony's servers: requests are spaced out and back off on errors
- Keeps itself up to date with new releases
- Terminal dashboard for settings and status, plus plain commands for scripts

## Install

Download the latest release:

```sh
curl -L https://github.com/prvrtl/psnap/releases/latest/download/psnap-darwin-universal.tar.gz | tar xz
sudo mv psnap /usr/local/bin/
```

Or with Go 1.27+:

```sh
go install github.com/prvrtl/psnap@latest
```

Or from source:

```sh
git clone https://github.com/prvrtl/psnap && cd psnap
make install
```

## Getting started

Open the dashboard:

```sh
psnap
```

1. Press `l` and sign in to your PlayStation account in the Safari window that opens. It closes by itself when you're done.
2. Go to **Settings** (`2`) and pick a folder. Press `c` to use iCloud Drive, or `enter` to choose any folder.
3. Back on **Status** (`1`), press `i` to start the background agent.

That's it. The first sync downloads everything still in the cloud, after that only new captures.

Prefer commands? The same setup looks like this:

```sh
psnap setup --dir icloud --videos
psnap login
psnap install
```

## Commands

| Command | What it does |
| --- | --- |
| `psnap` | Open the dashboard |
| `psnap setup` | Change settings: `--dir`, `--photos`, `--videos`, `--by-game`, `--interval` |
| `psnap login` | Sign in to PSN through Safari |
| `psnap sync` | Download new captures now |
| `psnap install` | Start the background agent (runs at login) |
| `psnap uninstall` | Stop and remove the background agent |
| `psnap status` | Show settings, sign-in and the last sync |
| `psnap upgrade` | Update to the latest release |

`--dir icloud` is a shortcut for `iCloud Drive/PS5 Captures`.

## How it works

psnap uses the same API as the PlayStation App. After you sign in, it keeps a refresh token in `~/Library/Application Support/psnap` (readable only by you). Your password never touches it.

Every 15 minutes (you can change this), the agent lists your cloud captures and downloads anything uploaded since the last run. Files are written to a temporary folder first and moved into place when complete, so iCloud Drive never syncs half a file.

A few times a day the agent also checks GitHub for a new release. If there is one, it downloads it, verifies the checksum, swaps the binary and restarts. Turn this off in Settings or with `psnap setup --auto-update=false`.

The background agent is a regular macOS LaunchAgent. Its log is at `~/Library/Logs/psnap.log`, and you can read it from the dashboard's **Log** tab.

### About quality

The cloud keeps re-encoded copies of your captures. psnap always downloads the best one available:

- **Screenshots:** full resolution JPEG, up to 4K
- **Clips:** 1080p60 H.264 MP4

The untouched originals, including HDR clips, only exist on the console. To get those, copy them to a USB drive from the PS5 Media Gallery.

## Troubleshooting

**I get a notification asking me to sign in.** Sony's sign-in lasts about 10 days. Run `psnap login` or press `l` in the dashboard.

**Safari doesn't open when I sign in.** macOS needs permission for your terminal to control Safari. Allow it in System Settings → Privacy & Security → Automation.

**Some captures are reported as unavailable.** The console didn't finish uploading them. They can't be downloaded from the cloud, but they're still on the PS5.

**Only clips up to 3 minutes show up.** That's a limit of the PS5 auto-upload, not psnap. Longer clips stay on the console.

**It says it can't update itself.** The binary was installed somewhere your user can't write to, like `/usr/local/bin` with `sudo`. Run `sudo psnap upgrade`, or move it to a folder you own.

**I moved the binary.** Run `psnap install` again so the agent points at the new location.

## Uninstall

```sh
psnap uninstall
rm -rf ~/Library/Application\ Support/psnap ~/Library/Logs/psnap.log
sudo rm /usr/local/bin/psnap
```

Your downloaded captures are left untouched.

## Disclaimer

psnap is not affiliated with, endorsed or sponsored by Sony Interactive Entertainment. PlayStation and PS5 are trademarks of Sony Interactive Entertainment Inc. It uses an unofficial API that may change at any time.

## License

[MIT](LICENSE)
