> English translation. If anything differs, the Chinese [README.md](README.md) is authoritative.

# Tiny MusicRadio

[简体中文](README.md) | **English**

A self-hosted continuous music radio. The server maintains one global playback timeline, so listeners can hear the current content as soon as they open the page, without seeking or skipping. It runs as a single static binary, stores data in SQLite, and uses the system ffmpeg for transcoding.

The core structure references [cheatsnake/airstation](https://github.com/cheatsnake/airstation) (MIT): upload then transcode, library, playlists, queue, and HLS streaming follow the same shape. The current feature set goes beyond that base; the projects share the core structure, not code.

## Features

- First visit starts setup: language, ffmpeg and ffprobe detection, brand and admin account (including the server timezone), remote storage, and original file policy. The interface supports Simplified Chinese and English; Simplified Chinese is the default and can be changed during setup or in appearance settings.
- The listening page uses hls.js for HLS fMP4 playback, with live and cached streams, local caching, offline resume, and Media Session.
- The admin page covers the queue, playlists, nested library folders, import and transcoding, original file management, settings, account, and online listeners.
- Original files can stay local or go to remote storage (S3 compatible, including Cloudflare R2, and WebDAV), with migration, a transfer queue, and failure cleanup.
- Low-memory mode for 64MiB-class LXC, container, or small hosts: 16MiB password hashes, a Go heap soft limit, single-threaded ffmpeg, serial imports and uploads, and compact SQLite. It is off by default; the six measures are also available individually in standard mode.
- An optional listening password, admin sessions in SQLite, and online listeners counted per playback tab.
- Appearance supports dark and light themes, accent colors, page backgrounds, fonts, favicons, and one global album artwork. Narrow screens switch layout automatically. The artwork appears on the lock screen, notifications, and system media controls.

See [docs/design.md](docs/design.md) for details and APIs (Chinese).

## Requirements

- Build: Go 1.27.4. `go.mod` declares the toolchain, downloaded automatically on the first build.
- Runtime: ffmpeg and ffprobe 7.0 or newer, available in `PATH` or configured with absolute paths.
- The database is pure Go, needs no cgo, and supports static builds.

## Quick start

Download the `tinymr-v<version>-<os>-<arch>.zip` for your platform from [Releases](https://github.com/csdeTR/tinymr/releases). It contains a single binary (`tinymr` on Unix, `tinymr.exe` on Windows) and `LICENSE`. Put the binary in its own directory and run it:

```bash
./tinymr
```

On first start it creates `data/config.json` and the `data/` directory beside the binary, and listens on `0.0.0.0:6044` by default. Open `http://127.0.0.1:6044/` in a browser; the admin page is `/admin`. Follow the setup prompts. Options include `-h`/`--help`, `-config`, `--reset`, `--reset-access`, `-low-memory`, `-no-low-memory`, and `-healthcheck`. Configuration precedence is defaults, JSON, then `TINYMR_*` environment variables; see the deployment document for details (Chinese). On small hosts, set `TINYMR_LOW_MEMORY=1` or add `-low-memory` before the first start.

You can also build from source and run it:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
./tinymr
```

The temporary binary created by `go run ./cmd/tinymr` is outside the project directory, so set `TINYMR_DATA_DIR` explicitly when debugging or use the build command above.

### Docker

```bash
mkdir -p tinymr/data
cd tinymr
wget -O docker-compose.yml \
  https://raw.githubusercontent.com/csdeTR/tinymr/main/docker-compose-runner.yml
docker compose up -d
```

The address follows the latest pushed commit on `main`; local commits do not appear.

The command downloads `docker-compose-runner.yml` as `docker-compose.yml`. It maps `6044:6044` by default, runs with UID and GID 1000, and keeps data in `./data`. Edit the downloaded file if the host UID differs or the port is taken. The server timezone is set during setup or on the admin page, not through container environment variables. The image is based on Alpine 3.23, includes ffmpeg and ffprobe, and runs as a non-root user. Docker images are published for linux/amd64 and linux/arm64. Only linux/amd64 has been tested; the arm64 image is built but not runtime-verified. The app shows a one-time notice on arm64. The repository `docker-compose.yml` builds from source; the downloaded runner compose pulls the image from GHCR, with `ghcr.nju.edu.cn/csdetr/tinymr:latest` as the default mirror. Pushing a `v*` tag builds and publishes the multi-architecture image and creates a release with prebuilt per-platform binary zip archives; manually running the workflow only updates the image. If the base images or Go module proxy are unreachable, override them with environment variables. See the deployment document for ports and directory permissions (Chinese).

## Documentation

- Design and API: [docs/design.md](docs/design.md) (Chinese)
- Configuration, deployment, and backup: [docs/operations.md](docs/operations.md) (Chinese)
- Prototype notes: [prototype/README.md](prototype/README.md) (Chinese)

## Reference project

The core structure references [cheatsnake/airstation](https://github.com/cheatsnake/airstation) (MIT): upload then transcode, library, playlists, queue, and HLS streaming follow the same shape. The single server timeline, no seeking or skipping on the listener side, played tracks returning to the end of the queue, and the separation of listener and admin interfaces also come from that project. Both projects share the core structure, not code. This version adds nested library folders, original file management, remote storage and migration, transfer history, cached stream and local cache, direct media links, responsive layout, and more. The feature set now goes beyond the reference project core flow; the actual capabilities are defined by `docs/design.md` (Chinese).

## License

The project code is licensed under MIT. See [LICENSE](LICENSE).

The default background (`web/assets/bg.webp`, `prototype/assets/bg.webp`, and the same background shown in prototype screenshots) is copyright © NEXON Games Co., Ltd. and Shanghai Yostar Co., Ltd. (上海悠星网络科技有限公司). All rights reserved. It is not covered by MIT and is included only as the default visual.

This project does not include audio content. Users are solely responsible for any copyright issues arising from audio files they upload and distribute through this project.

## Third-party components

- hls.js 1.7.4, Apache-2.0, license at `web/vendor/hls.LICENSE`.
- SortableJS 1.15.7, MIT, license at `web/vendor/Sortable.LICENSE`.
- Go, SQLite (modernc.org/sqlite), minio-go, ffmpeg, and the MiSans font; see their respective project pages for licenses.
