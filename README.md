# Tiny MusicRadio

自托管的持续音乐电台。服务端维护一条全局播放时间线，听众打开页面即可收听当前内容，不能拖动进度或切歌。面向 512MB 内存的小主机，单个静态二进制，数据落 SQLite，转码交给系统 ffmpeg。

当前状态：Go 服务端与生产前端已完成，交互原型保留在 `prototype/` 供视觉对照。

项目大部分功能与交互基于 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)，具体异同见「参考项目」一节。

## 功能

- 首次访问进入五步初始化：语言、ffmpeg 与 ffprobe 检测、品牌与管理员账号、远端存储、音频源文件保存方式。
- 管理页：队列、播放列表、资料库、导入、设置、账号与在线听众。
- 收听页：hls.js 播放 HLS fMP4 流，实时流与缓存流两种模式。缓存流按媒体时间轴固定回退，不按墙钟时间计算；立即可用在开始播放时直接跳过设定时长。进入缓存流会预取整个窗口；播放页默认启用本地缓存（IndexedDB），把暂不播放的部分存到浏览器，内存只保留 30 至 60 秒，播放后自动清理；也可勾选禁用，让整个缓存窗口保留在内存。断网时状态条显示剩余可播时长，缓冲耗尽前自动重试，恢复网络后继续播放；缓存时长默认 60 至 600 秒，超过 300 秒需确认，管理页可放宽至 3600 秒。顶部显示实际听到的缓存曲目，标题与作曲家写入 Media Session，可在安卓锁屏与 Windows SMTC 显示。离开播放页即销毁音频与 HLS，播放模式保存在浏览器。
- 导入：上传或放入收件目录，ffprobe 读取元数据，ffmpeg 统一转 48kHz 双声道 AAC，4 秒分片，失败可重试。收件目录与转码任务分为两个标签页，上传与开始转码只属于收件目录；任务按后台处理顺序显示队列序号，支持单个暂停、全部暂停、全部恢复、清除已完成与批量删除。网页上传逐个显示进度，大批量上传会提示改用 FTP 或 SFTP。
- 资料库：多层目录可重命名、移动与递归删除，默认目录不允许重命名或删除。页面采用文件管理器式单一列表，面包屑与上一级导航，子目录以文件夹行进入；音频行显示标题、作曲家、专辑、比特率与时长，提供全库搜索与排序。音频支持批量加入队列、加入播放列表、移动、复制、重新转码与移除，移除前展示队列、播放列表与当前播放引用。远端源文件删除失败不阻塞本地删除，失败项进入待清理记录，可重试或强制移除。
- 播放列表支持按列表设置作曲家与专辑显示、别名与拖拽排序；标题始终显示，页头最左侧提供面板显隐按钮。左侧列表条目提供重命名与删除，多选后可整组拖拽排序、复制或移动到其它播放列表，也可批量移除。队列与播放列表在触屏上需短暂按住后才开始拖动，避免滑动列表时误拖。队列支持拖拽、打乱、停止后回队尾。
- 音频源文件可按曲目补充、更换与移除，详情显示时长、HLS 总大小、音频源文件大小、SHA-256 与存放位置；单曲与批量重新转码都先选择目标比特率，并可对比编辑元数据。源文件比特率低于目标时按源值转码，避免无意义放大。远端音频源文件只保存在远端，重新转码时临时下载。转码成功但远端上传失败时音频仍入库，可在任务列表或资料库条目重试上传，无需重新转码。
- 可选收听密码；管理会话存 SQLite，在线听众按播放标签页计数，同一浏览器的多个播放标签页分别计入，进入管理页后立即离开在线列表。
- 远端存储支持 S3 兼容（含 Cloudflare R2）与 WebDAV，可测试连接并同步保存的音频源文件。测试连接统一 8 秒超时，同一存储的并发测试会被拒绝。
- 账号页可完全恢复初始状态，删除管理员、会话、设置、存储与全部内容；可选是否同时清理本机与远端源文件。

## 环境要求

- 构建：Go 1.27.4。`go.mod` 已声明 toolchain，首次构建会自动下载。
- 运行：ffmpeg 与 ffprobe 7.0 或更高版本，位于 PATH 或在配置中填写绝对路径。
- 数据库使用纯 Go 实现，无需 cgo；可静态编译。

## 快速开始

推荐使用根目录的 `start.sh`。脚本读取同目录 `config.conf`，每次构建到 `.build/tinymr` 后启动；构建失败时保留上一份二进制。

```bash
./start.sh
```

常用参数：

```bash
./start.sh -h
./start.sh --reset-access
./start.sh --reset
```

`--reset-access` 把管理员重置为 `admin/admin123` 并注销全部管理会话，其他数据保留。`--reset` 恢复初始状态，交互确认后执行，并询问是否清理远端音频源文件。两项维护操作都要求服务已停止且监听端口空闲；脚本不会自动重启服务。

也可以直接运行或构建：

```bash
go run ./cmd/tinymr
```

默认监听 `0.0.0.0:6044`，首次启动在 `data/` 下生成配置、数据库与目录。浏览器打开 `http://127.0.0.1:6044/`，管理页为 `/admin`，按页面提示完成初始化。

构建二进制：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
./tinymr -config /path/to/config.json
```

## 配置

配置文件默认 `data/config.json`，权限 0600，可用 `-config` 或 `TINYMR_CONFIG` 指定。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `listen` | `0.0.0.0:6044` | HTTP 监听地址 |
| `data_dir` | `data` | 数据目录 |
| `ffmpeg` | `ffmpeg` | ffmpeg 可执行文件路径 |
| `ffprobe` | `ffprobe` | ffprobe 可执行文件路径 |
| `log_level` | `info` | `debug`、`info`、`warn`、`error` |
| `trust_proxy` | `false` | 是否信任反向代理传入的客户端 IP |
| `max_upload_mb` | `1024` | 单个音频上传上限 |

环境变量：`TINYMR_LISTEN`、`TINYMR_DATA_DIR`、`TINYMR_FFMPEG`、`TINYMR_FFPROBE`、`TINYMR_LOG_LEVEL`、`TINYMR_TRUST_PROXY`、`TINYMR_MAX_UPLOAD_MB`、`TINYMR_CONFIG`。

`start.sh` 另读根目录 `config.conf`。解析采用受限的 `key=value`，不执行文件内容，支持注释与引号：

| 键 | 默认值 | 说明 |
|---|---|---|
| `GO_BIN` | `go` | Go 可执行文件，可填绝对路径 |
| `LISTEN_ADDR` | `0.0.0.0` | 监听地址，IPv6 自动加方括号 |
| `LISTEN_PORT` | `6044` | 监听端口 |
| `CONFIG_JSON` | `data/config.json` | 传给 `-config` 的配置文件 |

启动前脚本会请求 `/api/health`。同一地址已有本服务时直接提示并退出 0；端口被其它程序占用时错误退出。`--reset` 与 `--reset-access` 在任一情况下都拒绝执行。

## 数据目录

```
data/
  incoming/     待转码收件目录
  library/      HLS 分片与曲目清单
  originals/    保存到本机的音频源文件
  assets/       上传的字体与背景
  tmp/          转码与音频源文件替换临时目录
  tinymr.db     SQLite 数据库
  config.json   配置
```

数据库是唯一数据源，不支持手工改动目录或数据库。选择远端存储保存音频源文件时，本机不保留副本，远端对象位于 `originals/<trackID>/original.<ext>`。设置中的远端密钥以明文存于 SQLite，数据库备份包含这些密钥。

## 部署

### systemd

将二进制安装到 `/usr/local/bin/tinymr`，复制单元文件并启动：

```bash
sudo install -m 0755 tinymr /usr/local/bin/tinymr
sudo install -m 0644 deploy/tinymr.service /etc/systemd/system/tinymr.service
sudo systemctl daemon-reload
sudo systemctl enable --now tinymr
```

单元使用 `tinymr` 用户与 `/var/lib/tinymr` 状态目录，首次启动自动创建配置和数据库。如需修改路径或内存上限，编辑 `deploy/tinymr.service`。

### Docker

```bash
docker build -t tinymr .
docker run -d --name tinymr -p 6044:6044 -v tinymr-data:/data tinymr
```

构建阶段默认使用 `proxy.golang.org`。网络不可达时通过构建参数改用可达代理：

```bash
docker build --build-arg GOPROXY=https://goproxy.cn,direct -t tinymr .
```

镜像基于 Alpine 3.23，包含 ffmpeg 8 与 ca-certificates，以非 root 用户运行。

### 反向代理

服务只提供 HTTP。公网部署必须在前置反向代理终止 TLS，并把 `/` 与 `/admin` 一并转发。默认 cookie 不设 `Secure`，以便本机 HTTP 调试；启用 HTTPS 后应在代理与浏览器侧确保只通过 HTTPS 访问。

## 备份

停止服务后复制整个数据目录即可，包含数据库、HLS 分片、本机音频源文件与上传素材。SQLite 使用 WAL，运行中直接复制文件可能不一致。保存在远端存储的音频源文件不在本机备份内，需另行备份远端桶或目录。

## 开发与测试

```bash
go test ./...
go vet ./...
```

前端无构建步骤，`web/` 由 `go:embed` 打包。改完后端或前端后重新编译二进制即可。浏览器自动化与真实音频导入的临时数据使用独立目录与端口，不接触正式数据。

## 文档

- 设计与接口：[docs/design.md](docs/design.md)
- 交互原型说明：[prototype/README.md](prototype/README.md)

## 参考项目

项目大部分功能与交互基于 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)（MIT）。服务端维护唯一时间线、听众端不能拖动或切歌、HLS 持续播放、曲目播完回到队尾、监听端与管理端分离，这些设计均来自该项目。

tinymr 按 Go 重写并增加了播放头持久化与重启续播、fMP4 预转码与不可变分片缓存、缓存流与实时流两种模式、目录与播放列表管理、导入任务状态机、远端存储、收听密码以及在线听众管理。两者共享设计，但不共享代码。

## 第三方组件

- hls.js 1.7.4，Apache-2.0，许可证见 `web/vendor/hls.LICENSE`。
- SortableJS 1.15.7，MIT，许可证见 `web/vendor/Sortable.LICENSE`。
- Go、SQLite（modernc.org/sqlite）、minio-go、ffmpeg、MiSans 字体，许可见各自项目主页。
