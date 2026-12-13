# Tiny MusicRadio

自托管的持续音乐电台。服务端维护一条全局播放时间线，听众打开页面即可收听当前内容，不能拖动进度或切歌。面向 512MB 内存的小主机，单个静态二进制，数据落 SQLite，转码交给系统 ffmpeg。

当前 Go 服务端与生产前端已完成，交互原型保留在 `prototype/` 供视觉对照。

项目核心结构参考 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)（MIT）：上传后转码、资料库、播放列表、队列与 HLS 推流沿用相同形态。当前功能范围已超出这一基础，两者共享核心结构，不共享代码。

## 功能概览

- 首次访问进入初始化：语言、ffmpeg 与 ffprobe 检测、品牌与管理员账号、远端存储、原始文件保存方式。界面支持简体中文与 English，默认简体中文，可在初始化或外观设置中切换。
- 收听页使用 hls.js 播放 HLS fMP4 流，支持实时流与缓存流、本地缓存、断网续播与 Media Session。
- 管理页提供队列、播放列表、多层资料库、导入与转码、原始文件管理、设置、账号与在线听众。
- 原始文件可存本机或远端（S3 兼容含 Cloudflare R2、WebDAV），支持迁移、传输队列与失败清理。
- 可选收听密码，管理会话存 SQLite，在线听众按播放标签页计数。
- 外观支持深浅主题、主题色、页面背景、字体与站点图标，窄屏自动切换布局。

功能细节与接口见 [docs/design.md](docs/design.md)。

## 环境要求

- 构建：Go 1.27.4，`go.mod` 已声明 toolchain，首次构建会自动下载。
- 运行：ffmpeg 与 ffprobe 7.0 或更高版本，位于 PATH 或在配置中填写绝对路径。
- 数据库使用纯 Go 实现，无需 cgo，可静态编译。

## 快速开始

复制配置模板后启动：

```bash
cp config.conf.example config.conf
./start.sh
```

脚本读取同目录 `config.conf`，构建到 `.build/tinymr` 后启动，默认监听 `0.0.0.0:6044`。浏览器打开 `http://127.0.0.1:6044/`，管理页为 `/admin`，按页面提示完成初始化。

也可以直接运行：

```bash
go run ./cmd/tinymr
```

### Docker

```bash
mkdir -p tinymr/data
cd tinymr
read -rsp 'GitHub token: ' GITHUB_TOKEN; echo
wget --header="Authorization: Bearer $GITHUB_TOKEN" \
  -O docker-compose.yml \
  https://raw.githubusercontent.com/csdeTR/tinymr/main/docker-compose-runner.yml
unset GITHUB_TOKEN
docker compose up -d
```

地址取自 `main` 分支最新一次已推送的提交，本地提交不会生效。仓库私有时需要具备读取权限的令牌；仓库公开后，删去 `read` 与 `--header` 相关行即可匿名下载。

上方命令把 `docker-compose-runner.yml` 下载为 `docker-compose.yml`。默认映射 `6044:6044`，数据保存在项目目录的 `./data`。镜像基于 Alpine 3.23，包含 ffmpeg 与 ffprobe，以非 root 用户运行。仓库中的 `docker-compose.yml` 用于源码构建；上方下载的运行用 compose 直接从 GHCR 拉取镜像，默认镜像为 `ghcr.nju.edu.cn/csdetr/tinymr:latest`。推送 `v*` tag 或手动触发 Docker image workflow 可发布到 GHCR。构建时基础镜像或 Go 模块代理不可达，可通过环境变量切换，端口、时区与目录权限见部署文档。

## 文档

- 设计与接口：[docs/design.md](docs/design.md)
- 配置、部署与备份：[docs/operations.md](docs/operations.md)
- 交互原型说明：[prototype/README.md](prototype/README.md)

## 参考项目

项目核心结构参考 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)（MIT）：上传后转码、资料库、播放列表、队列与 HLS 推流沿用相同形态；服务端维护唯一时间线、听众端不能拖动或切歌、曲目播完回到队尾、监听端与管理端分离也源自该项目。两者共享核心结构，不共享代码。当前版本在此基础上扩展出多层资料库目录、原始文件管理、远端存储与迁移、传输历史、缓存流与本地缓存、直达地址与响应式布局等能力，功能范围已超出参考项目的核心流程，具体能力以 `docs/design.md` 为准。

## 第三方组件

- hls.js 1.7.4，Apache-2.0，许可证见 `web/vendor/hls.LICENSE`。
- SortableJS 1.15.7，MIT，许可证见 `web/vendor/Sortable.LICENSE`。
- Go、SQLite（modernc.org/sqlite）、minio-go、ffmpeg、MiSans 字体，许可见各自项目主页。