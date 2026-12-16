# Another CS2 Demo Viewer

**Rewatch your Counter-Strike 2 matches as a 2D replay, and get more out of every match.**

Drop in a `.dem` file and replay any round on the map. Scrub, zoom, follow a player and draw
on it, with smokes, molotovs and flashes at their real in-game sizes. Every match also gets
stats, automatic highlights, and single- and multi-match analysers.

<p align="center">
  <img src="media/viewer_1.gif" alt="2D replay viewer" width="70%">
</p>

**Everything runs on your own computer.** Nothing is uploaded, there's no account, and it
works offline. You need the map images from your own copy of CS2.

<p align="center">
  <img src="media/mm_1.gif" alt="Multi-match analyser" width="70%">
</p>

- [Quick start](#quick-start)
- [Features](#features)
- [Map images](#map-images)
- [Optional extras](#optional-extras)
- [Troubleshooting](#troubleshooting)
- [Your data](#your-data)
- [Build from source](#build-from-source)
- [Credits & legal](#credits--legal)

Building from source? See [Build from source](#build-from-source).

## Quick start

Download from [the releases page](https://github.com/jmc1805/AnotherCSDemoViewer/releases/latest).
Each system has an installer and a portable version. The portable one runs from any folder
you can write to (a second drive, a USB stick) and keeps all its data in a `data` folder
next to it.

**Windows:**
- **Installer:** **`CS2Viewer-Setup-<version>.exe`**. It asks where to store your matches.
- **Portable:** **`CS2Viewer-<version>-windows-x64-portable.zip`**. Extract it and run
  `CS2Viewer.exe`.

Neither is code-signed, so if Windows says *"Windows protected your PC"*, click
**More info → Run anyway**.

**Linux:** both open in your browser.
- **AppImage:** **`CS2Viewer-<version>-x86_64.AppImage`**. Make it executable and start it.
  Stop it with **Settings → Stop the app**.
- **Portable:** **`CS2Viewer-<version>-linux-x64.tar.gz`**. Extract it and run
  `./CS2Viewer`. Closing the terminal stops it. `./install-menu-entry.sh` adds it to your
  application menu.

Then add the [map images](#map-images) and drag a `.dem` onto the Matches page.

<p align="center">
  <img src="media/upload_1.gif" alt="Uploading and processing a demo" width="70%">
</p>

No release for your system? [Build it yourself](#build-from-source).

## Features

| Feature | What you can do |
|---|---|
| **2D replay** | Replay any round: scrub, zoom, follow a player. Utility, grenade trails, dropped weapons and the bomb (with plant/defuse progress) are all drawn. |
| **Match stats** | Scoreboard with K/D, ADR, KAST and rating, plus opening kills, trades, multi-kills, clutches, utility damage and head-to-head duels. |
| **Highlights** | Clutches, multi-kills and high-impact kills, found automatically. |
| **Match Analyser** | Play the same round type from several matches on one map at once. Query all your matches, e.g. *"AWP opening kills on B in rounds we lost"*. |
| **Player profiles** | Everyone you've played with or against: maps, weapons, teammates, utility rating and a highlight reel. |
| **Overwatch review** *(experimental)* | Compares aim and game sense against players of the same rank and lists moments that stand out. |
| **Open in CS2 / record clips** *(optional)* | Jump into the real demo at any moment from a player's view, or record it to `.mp4` (Windows). |

## Map images

Map images belong to Valve, so they can't ship with the app.

- **CS2 installed on this PC:** go to **Settings → UI Asset Extraction → Extract now**. This
  also gets the weapon, rank and map icons. It needs
  [Source2Viewer-CLI](#optional-extras).
- **No CS2 on this PC:** go to **Settings → Import Icons Manually** and upload the images,
  or a zip of an `assets` folder from a PC that has the game.

Supported maps: **Dust 2, Mirage, Inferno, Anubis, Ancient, Nuke, Vertigo, Overpass, Cache,
Train, Cobblestone.** Other maps load, but player positions will be off.

## Optional extras

None of these are required. Set them up on the **Settings** page. Set the **CS2 game
directory** once (it can be auto-detected) and all three use it.

| Extra | What it adds | Needs |
|---|---|---|
| **Game icons** | Real weapon, rank and map icons, plus the map images | CS2 · [Source2Viewer-CLI](https://github.com/ValveResourceFormat/ValveResourceFormat/releases) (latest `cli-windows-x64.zip`, or the Linux build) |
| **Open in CS2** | 🎮 buttons that open the real demo at that moment | CS2 |
| **Clip recording** | 🎥 records a highlight to `.mp4` | CS2 · [HLAE](https://github.com/advancedfx/advancedfx) · [ffmpeg](https://ffmpeg.org/) |

> **⚠️ About VAC:** "Open in CS2" and clip recording start the game with `-insecure`, which
> turns VAC off for that session. **Restart CS2 normally before playing an official match.**
> HLAE hooks into the game. Using it on a VAC-secured server can get you **VAC-banned**.

## Troubleshooting

| Problem | Fix |
|---|---|
| The Windows app opens in the browser, not its own window | The Microsoft Edge WebView2 Runtime is missing. Install it from Microsoft. The app works the same in the browser until then. |
| The map is blank | That map's image is missing. See [Map images](#map-images). |
| A new map has no image after extracting | Your Source2Viewer-CLI is too old for the latest CS2 update. Download the newest release and extract again. |
| Processing a demo fails | The file is probably corrupt or half-downloaded. Download it again. |
| Something looks broken after an update | Hard-refresh with <kbd>Ctrl</kbd>+<kbd>F5</kbd>. |

The log is `logs/app.log` inside [your data folder](#your-data).

## Your data

Demos, processed matches, clips and icons are all kept in one folder. **Settings → Library**
shows which one. By default it is:

- **Windows installer:** the folder you picked during setup, `%LOCALAPPDATA%\CS2Viewer` by
  default.
- **Linux AppImage:** `~/.local/share/cs2viewer`.
- **Portable versions:** the `data` folder next to the program.

Copy that folder to back it up. A processed match is about 5 MB. The original `.dem` files
(200–400 MB each) are what fill a disk.

**To use another folder:** close the app and move the folder yourself.
- **Windows installer:** run the installer again and pick the new folder.
- **Portable versions:** move the whole program folder.

Setting `CS2VIEWER_DATA_DIR` overrides all of these.

**Updating** keeps your data:
- **Windows installer:** run the new installer. It offers the folder you chose last time.
- **AppImage:** replace the file.
- **Portable versions:** extract the new version and move your old `data` folder into it.

Matches from older, Python-based versions open as they are.

## Build from source

Needs **[Go](https://go.dev/dl/) 1.24+** and Git.

```bash
./build.sh          # build.bat on Windows → bin/
./run.sh            # run.bat on Windows → starts bin/server and opens the browser
bin/desktop         # same app in a native window (bin\desktop.exe)
```

`go run ./cmd/server --open` and `go run ./cmd/desktop` work without building first. From
source, data lives in `data/` and map images in `static/assets/`; both are gitignored.

For the installer and portable archives, run `go run ./tools/release/builddesktop` on the target OS.
The Windows installer also needs [Inno Setup 6](https://jrsoftware.org/isinfo.php); without
it you still get the `dist/CS2Viewer/` folder.

## Credits & legal

Built on [demoinfocs-golang](https://github.com/markus-wa/demoinfocs-golang),
[Source2Viewer](https://github.com/ValveResourceFormat/ValveResourceFormat),
[HLAE](https://github.com/advancedfx/advancedfx) and
[go-webview2](https://github.com/jchv/go-webview2) (all MIT), with ideas from
[CS Demo Manager](https://github.com/akiver/cs-demo-manager/). Licensed under MIT.

The Overwatch tab's kill model was trained on
[CS2CD](https://huggingface.co/datasets/CS2CD/CS2CD.Counter-Strike_2_Cheat_Detection)
by M. M. Z. Loo, G. Lužkov and P. Burelli (IT University of Copenhagen), licensed
CC BY 4.0. The app ships only the trained model, not the data.

This is an independent fan project, **not** affiliated with or endorsed by Valve
Corporation. Counter-Strike, CS2 and Source are trademarks of Valve Corporation. Maps and
icons extracted from your game files remain Valve's property, and this tool doesn't
redistribute any of them.
