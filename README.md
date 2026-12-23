# Tiny MusicRadio

**简体中文** | [English](README.en.md)

自托管的持续音乐电台。服务端维护一条全局播放时间线，听众打开页面即可收听当前内容，不能拖动进度或切歌。单个静态二进制，数据通过 SQLite 存储，转码使用系统 ffmpeg。

项目核心结构参考 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)（MIT）：上传后转码、资料库、播放列表、队列与 HLS 推流沿用相同形态。当前功能范围已超出这一基础，两者共享核心结构，不共享代码。

## 功能概览

- 首次访问进入初始化：语言、ffmpeg 与 ffprobe 检测、品牌与管理员账号（含服务端时区）、远端存储、原始文件保存方式。界面支持简体中文与 English，默认简体中文，可在初始化或外观设置中切换。
- 收听页使用 hls.js 播放 HLS fMP4 流，支持实时流与缓存流、本地缓存、断网续播与 Media Session。
- 管理页提供队列、播放列表、多层资料库、导入与转码、原始文件管理、设置、账号与在线听众。
- 原始文件可存本机或远端（S3 兼容含 Cloudflare R2、WebDAV），支持迁移、传输队列与失败清理。
- 可选收听密码，管理会话存 SQLite，在线听众按播放标签页计数。
- 外观支持深浅主题、主题色、页面背景、字体、站点图标与全局专辑图片，窄屏自动切换布局。专辑图片会显示在锁屏、通知栏与系统媒体控制中。

功能细节与接口见 [docs/design.md](docs/design.md)。

## 功能亮点

### 缓存流与断网续播

想象一下，当你出门在外时，难免会短暂进入电梯、地下室等场景；或者通过 Cloudflare Tunnel、Tailscale DERP等跨地域中继连接到 Tiny MusicRadio，可能会出现高延迟+高丢包场景，极端时还会短时间中断，实时流极有可能短时空白、跳段、无声中断，相比新闻电台，这类影响在音乐电台会被放大数倍。

缓存流则是落后实时流180秒（默认），并提前把未来180秒的内容下载到本地，以解决高丢包时可能出现的卡顿问题。断网时用本地缓存继续播放，在缓存内容耗尽前恢复网络，就会自动"接上"。浏览器只保留当前需要的一段，暂停或切回实时流后会清理。只要平均网速覆盖音频比特率，一般就不会出现上面提到的卡顿问题。

![缓存流落后实时流 180 秒，提前下载并在断网时继续播放的示意图](docs/assets/cache-stream.png)

详见 [docs/design.md](docs/design.md) 的「6.4 实时流与缓存流」与「8.1 播放页」。

### 原始文件备份

转码后的音频用于播放，原始文件是上传时的原件。开启原始文件保存后，原件与播放文件分开保存，可以放在本机或远端存储（S3 兼容、WebDAV）。需要更换比特率重新转码或播放文件损坏时，可以从原件重新生成，不必重新上传；原件放在远端时，即使本机数据丢失也仍可取回。原件的存放位置可随时在本机与远端之间迁移，迁移在后台排队，失败会自动重试并留下记录供处理，删除曲目时远端清理失败也会单独列出，不影响其他内容。详见 [docs/design.md](docs/design.md) 的「5 导入与转码」与「10 远端存储」。

### 低占用模式

面向 64MiB 级 LXC、容器或小内存主机，默认关闭，不影响标准模式。启用后密码哈希降至 16MiB、限制 Go 堆、ffmpeg 单线程、远端传输与导入串行、SQLite 使用小缓存；六项措施可在标准模式的设置页单独调整，低占用模式则强制开启并锁定。大文件上传统一走流式 multipart，浏览器按 4MiB 分片，支持断网续传、重复分片与进程重启后继续。模式通过 `-low-memory`、`TINYMR_LOW_MEMORY=1` 或内存不足时的交互询问启用，详见 [部署与运维](docs/operations.md) 的「3.4 低占用模式」。

## 环境要求

- 构建：Go 1.27.4，`go.mod` 已声明 toolchain，首次构建会自动下载。
- 运行：ffmpeg 与 ffprobe 7.0 或更高版本，位于 PATH 或在配置中填写绝对路径。
- 数据库使用纯 Go 实现，无需 cgo，可静态编译。

## 快速开始

从 [Releases](https://github.com/csdeTR/tinymr/releases) 下载对应平台的 `tinymr-v<版本>-<os>-<arch>.zip`，解压后得到单个二进制（Unix 为 `tinymr`，Windows 为 `tinymr.exe`）与 `LICENSE`。把二进制放在单独目录后直接运行：

```bash
./tinymr
```

首次启动会在二进制所在目录生成 `data/config.json` 与 `data/` 数据目录，默认监听 `0.0.0.0:6044`。浏览器打开 `http://127.0.0.1:6044/`，管理页为 `/admin`，按页面提示完成初始化。可用参数包括 `-h`/`--help`、`-config`、`--reset`、`--reset-access`、`-low-memory`、`-no-low-memory` 与 `-healthcheck`，配置优先级为默认值、JSON、`TINYMR_*` 环境变量，详见 [部署与运维](docs/operations.md)。小内存主机可在首次启动前设置 `TINYMR_LOW_MEMORY=1` 或追加 `-low-memory`。

也可以从源码构建后运行：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
./tinymr
```

`go run ./cmd/tinymr` 生成的临时二进制不在项目目录内，调试时需要显式设置 `TINYMR_DATA_DIR`，或使用上面的构建命令。

### Docker

```bash
mkdir -p tinymr/data
cd tinymr
wget -O docker-compose.yml \
  https://raw.githubusercontent.com/csdeTR/tinymr/main/docker-compose-runner.yml
docker compose up -d
```

地址取自 `main` 分支最新一次已推送的提交，本地提交不会生效。

上方命令把 `docker-compose-runner.yml` 下载为 `docker-compose.yml`。默认映射 `6044:6044`，以 UID 与 GID 1000 运行，数据保存在 `./data`；宿主 UID 不同或端口冲突时编辑下载后的文件。服务端时区在初始化或管理页设置，不通过容器环境变量配置。镜像基于 Alpine 3.23，包含 ffmpeg 与 ffprobe，以非 root 用户运行。Docker 镜像提供 linux/amd64 与 linux/arm64；目前只有 linux/amd64 相关部分经过测试，arm64 镜像仅完成构建，未做运行验证。应用在 arm64 上会提示一次。仓库中的 `docker-compose.yml` 用于源码构建；上方下载的运行用 compose 直接从 GHCR 拉取镜像，默认镜像为 `ghcr.nju.edu.cn/csdetr/tinymr:latest`。推送 `v*` tag 会构建并发布双架构镜像、创建包含各平台预编译二进制 zip 的 Release；手动触发 workflow 只更新镜像。构建时基础镜像或 Go 模块代理不可达，可通过环境变量切换，端口与目录权限见部署文档。

## 文档

- 设计与接口：[docs/design.md](docs/design.md)
- 配置、部署与备份：[docs/operations.md](docs/operations.md)
- 交互原型说明：[prototype/README.md](prototype/README.md)

## 参考项目

项目核心结构参考 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)（MIT）：上传后转码、资料库、播放列表、队列与 HLS 推流沿用相同形态；服务端维护唯一时间线、听众端不能拖动或切歌、曲目播完回到队尾、监听端与管理端分离也源自该项目。两者共享核心结构，不共享代码。当前版本在此基础上扩展出多层资料库目录、原始文件管理、远端存储与迁移、传输历史、缓存流与本地缓存、直达地址与响应式布局等能力，功能范围已超出参考项目的核心流程，具体能力以 `docs/design.md` 为准。

## 许可证

项目代码采用 MIT 许可，见 [LICENSE](LICENSE)。

默认背景图（`web/assets/bg.webp`、`prototype/assets/bg.webp` 以及原型截图中出现的同一背景）不适用 MIT 许可，版权归 NEXON Games Co., Ltd. 与 Shanghai Yostar Co., Ltd.（上海悠星网络科技有限公司）所有，保留所有权利，仅作默认展示用途。

本项目不附带音频内容。用户自行上传的音频文件，以及通过本项目进行的分发，相关版权责任由用户自行承担。

## 第三方组件

- hls.js 1.7.4，Apache-2.0，许可证见 `web/vendor/hls.LICENSE`。
- SortableJS 1.15.7，MIT，许可证见 `web/vendor/Sortable.LICENSE`。
- Go、SQLite（modernc.org/sqlite）、minio-go、ffmpeg、MiSans 字体，许可见各自项目主页。