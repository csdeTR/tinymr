# Tiny MusicRadio 部署与运维

本文记录运行配置、数据目录、部署、备份与测试。设计与接口见 [design.md](design.md)。

## 1 配置

### 1.1 二进制启动与命令行

Release 提供各平台预编译二进制 zip，解压后把二进制放在单独目录直接运行即可，不需要源码与构建环境。二进制通过 `os.Executable()`（优先解析符号链接）定位自身目录，默认数据目录为 `<二进制目录>/data`，默认配置为其中的 `config.json`；配置不存在时自动生成，数据目录与子目录权限为 0700。

```bash
./tinymr
./tinymr -h
./tinymr -config /path/to/config.json
./tinymr --reset-access
./tinymr --reset
```

| 参数 | 说明 |
|---|---|
| `-h`、`--help`、`help` | 打印用法并退出 0 |
| `-config <路径>` | 指定 `config.json`，未指定时取 `TINYMR_CONFIG` 或默认路径 |
| `--reset` | 服务停止后恢复初始状态，交互确认并选择是否清理远端原始文件 |
| `--reset-access` | 服务停止后把管理员重置为 `admin/admin123`，其他数据保留 |

未知参数、位置参数或同时传入 `--reset` 与 `--reset-access` 时打印用法并退出 2。两项重置操作仍需通过监听状态检查，服务运行或端口被占用时拒绝执行。不再提供 `start.sh` 与 `config.conf`。

### 1.2 服务配置

配置文件默认位于 `<二进制目录>/data/config.json`，权限 0600，可用 `-config` 或 `TINYMR_CONFIG` 指定；`TINYMR_CONFIG` 为相对路径时以二进制目录为基准。配置中的相对 `data_dir` 与 `TINYMR_DATA_DIR` 的相对值同样以二进制目录为基准解析为绝对路径后使用。配置优先级为默认值 < JSON < 环境变量。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `listen` | `0.0.0.0:6044` | HTTP 监听地址 |
| `data_dir` | `data` | 数据目录，相对路径以二进制目录为基准 |
| `ffmpeg` | `ffmpeg` | ffmpeg 可执行文件路径 |
| `ffprobe` | `ffprobe` | ffprobe 可执行文件路径 |
| `log_level` | `info` | `debug`、`info`、`warn`、`error` |
| `trust_proxy` | `false` | 是否信任反向代理传入的客户端 IP |
| `max_upload_mb` | `1024` | 单个音频上传上限 |

环境变量：`TINYMR_LISTEN`、`TINYMR_DATA_DIR`、`TINYMR_FFMPEG`、`TINYMR_FFPROBE`、`TINYMR_LOG_LEVEL`、`TINYMR_TRUST_PROXY`、`TINYMR_MAX_UPLOAD_MB`、`TINYMR_CONFIG`。`TINYMR_CONFIG` 只决定配置文件位置，不会覆盖 JSON 内其他字段。

## 2 数据目录

```
data/
  incoming/     待转码收件目录
  library/      HLS 分片与曲目清单
  originals/    保存到本机的原始文件
  assets/       上传的字体、图标、背景与专辑图片
  tmp/          转码与原始文件替换临时目录
  tinymr.db     SQLite 数据库
  config.json   配置
```

数据库是唯一数据源，不支持手工改动目录或数据库。选择远端存储保存原始文件时，上传完成前会在本机保留临时副本，校验成功后删除，远端对象位于 `originals/<trackID>/original.<ext>`。设置中的远端密钥存于 SQLite，数据库备份包含这些内容。传输队列的临时文件位于 `tmp/transfers`，归传输队列所有；更换原始文件的 staging 文件位于 `tmp/orig`，按 24 小时清理。服务启动时只清理其余 `tmp` 残留，避免删除在途任务文件。数据目录与子目录权限为 0700，数据库及 WAL 文件为 0600；数据库包含明文远端密钥，备份与访问都应按私有数据处理。

## 3 部署

### 3.1 systemd

将二进制安装到 `/usr/local/bin/tinymr`，复制单元文件并启动：

```bash
sudo install -m 0755 tinymr /usr/local/bin/tinymr
sudo install -m 0644 deploy/tinymr.service /etc/systemd/system/tinymr.service
sudo systemctl daemon-reload
sudo systemctl enable --now tinymr
```

单元使用 `tinymr` 用户与 `/var/lib/tinymr` 状态目录，首次启动自动创建配置和数据库。如需修改路径或内存上限，编辑 `deploy/tinymr.service`。

### 3.2 Docker

仓库提供 `Dockerfile`、`docker-compose.yml` 与 `docker-compose-runner.yml`，镜像基于 Alpine 3.23，包含 ffmpeg 8、ca-certificates 与 tzdata。`docker-compose.yml` 从源码构建，`docker-compose-runner.yml` 用于服务器直接拉取在线镜像运行，不需要源码与构建环境。镜像默认以 UID 与 GID 均为 10001 的非 root 用户运行；compose 为了绑定 `./data`，默认以宿主 UID 与 GID 1000 运行。

构建并启动：

```bash
mkdir -p data
docker compose up -d --build
```

默认映射 `6044:6044`，数据保存在项目目录的 `./data`。浏览器打开 `http://127.0.0.1:6044/`，管理页为 `/admin`，首次访问完成初始化。查看状态与日志：

```bash
docker compose ps
docker compose logs -f tinymr
```

compose 支持以下环境变量：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `TINYMR_PORT` | `6044` | 构建用 compose 的宿主机映射端口 |
| `TINYMR_LOG_LEVEL` | `info` | `debug`、`info`、`warn`、`error`；运行用默认注释 |
| `TINYMR_TRUST_PROXY` | `false` | 是否信任反向代理传入的客户端 IP；运行用默认注释 |
| `TINYMR_MAX_UPLOAD_MB` | `1024` | 单个音频上传上限；运行用默认注释 |
| `TINYMR_UID` | `1000` | 容器运行 UID，需要匹配 `./data` 属主 |
| `TINYMR_GID` | `1000` | 容器运行 GID，需要匹配 `./data` 属主 |
| `GOPROXY` | `https://goproxy.cn,direct` | 构建阶段 Go 模块代理，可改为其它可达代理 |
| `GOLANG_IMAGE` | `golang:1.27.4-alpine` | 构建阶段基础镜像 |
| `ALPINE_IMAGE` | `alpine:3.23` | 运行阶段基础镜像 |

`TINYMR_PORT` 只用于构建用 compose；`GOPROXY`、`GOLANG_IMAGE` 与 `ALPINE_IMAGE` 只在构建阶段生效。运行用 compose 读取 `TINYMR_UID` 与 `TINYMR_GID`，日志级别、代理信任与上传上限以默认值注释，取消注释后生效。

默认 Go 模块代理为 `https://goproxy.cn,direct`。基础镜像不可达或需要改用官方代理时，通过环境变量覆盖后重建：

```bash
GOLANG_IMAGE=<可达镜像>/golang:1.27.4-alpine \
ALPINE_IMAGE=<可达镜像>/alpine:3.23 \
GOPROXY=https://proxy.golang.org,direct \
docker compose up -d --build
```

构建参数在每次重建时都要提供，避免后续 `up --build` 又回到默认代理。

健康检查访问容器内 `/api/health`，`docker compose ps` 显示 `healthy` 即表示服务已就绪。停止服务使用 `docker compose down`，`./data` 会保留；两份 compose 都没有 Docker 卷，`down -v` 也不会删除宿主目录。旧版若使用过命名卷 `tinymr-data`，切换到 `./data` 前先把该卷内容复制到宿主目录；新版 compose 不再读取该卷。

两份 compose 都直接绑定 `./data:/data`。首次启动前先执行 `mkdir -p data`，目录属主需要与容器用户一致。两份 compose 都默认使用 UID 与 GID 1000，可用 `TINYMR_UID` 与 `TINYMR_GID` 覆盖：

```bash
TINYMR_UID=$(id -u) TINYMR_GID=$(id -g) docker compose up -d
```

数据目录权限为 0700，数据库包含明文远端密钥，备份与访问都应按私有数据处理。

仍然可以直接运行镜像：

```bash
mkdir -p data
docker build -t tinymr .
docker run -d --name tinymr -p 6044:6044 \
  --user "$(id -u):$(id -g)" -v "$PWD/data:/data" tinymr
```

服务器直接运行在线镜像时，把 `docker-compose-runner.yml` 放到目标目录即可，不需要源码与构建环境：

```bash
mkdir -p data
docker compose -f docker-compose-runner.yml up -d
```

默认使用 `ghcr.nju.edu.cn/csdetr/tinymr:latest`。文件内以注释列出官方 GHCR 与本地镜像，切换时直接修改 `image` 一行。运行用文件读取 `TINYMR_UID` 与 `TINYMR_GID`；日志级别、代理信任与上传上限以注释形式保留默认值，取消注释即可修改。

时区不使用容器环境变量，在初始化账号步骤或管理页设置页的账号标签中选择 IANA 时区。它影响日志时间、管理页时间与回收站目录名，不改变容器系统时钟，也不需要重启。可选值与浏览器一致，初始化默认取当前浏览器时区。

私有 GHCR 包需要先 `docker login ghcr.io`。NJU 镜像源适用于可公开拉取的镜像。运行用文件只保留镜像、用户、端口、数据目录、重启策略与停止宽限，监听地址、数据目录、配置路径与健康检查沿用镜像内默认值。两份 compose 都使用 `./data`，切换前先停止原容器。

源码构建实例升级时执行 `docker compose up -d --build`；运行用实例先拉取再启动：

```bash
docker compose -f docker-compose-runner.yml pull
docker compose -f docker-compose-runner.yml up -d
```

GitHub Release 的资产为各平台预编译 zip，文件名为 `tinymr-v<tag>-<os>-<arch>.zip`，覆盖 Linux、macOS、Windows 的 amd64 与 arm64。每个 zip 内含单个可执行文件（Unix 为 `tinymr`，Windows 为 `tinymr.exe`）与 `LICENSE`，不含源码、测试、迁移、原型、运行时 compose 或文档。下载后解压到单独目录，直接运行二进制即可；容器部署继续使用仓库中的 `docker-compose-runner.yml` 或上方 raw 地址。

进程收到 SIGTERM 后停止接收新请求并关闭后台服务，compose 的停止宽限期为 30 秒。

仓库包含 `.github/workflows/docker.yml`。推送 `v*` tag 或手动触发 workflow 时，使用仓库内置 `GITHUB_TOKEN` 构建并推送镜像到 `ghcr.io/<owner>/tinymr`。tag 构建同时更新 `latest`、交叉构建 6 个平台二进制并打成平台 zip（`CGO_ENABLED=0`、`-trimpath -ldflags="-s -w"`），创建或更新 Release 并覆盖同名平台资产；手动触发只更新 `latest`，不创建 Release，也不构建平台包。Release 正文取自附注 tag 的注释，因此发布 tag 时需在注释中写明平台包用途与相对上一版本的变更；轻量 tag 会使 release job 失败。镜像路径会转为小写。GHCR 包默认继承仓库的私有可见性，公开拉取前需要调整包可见性并完成公开审计。

### 3.3 反向代理

服务只提供 HTTP。公网部署必须在前置反向代理终止 TLS，并把 `/`、`/admin` 及其子路径一并转发，直接路径的深链接依赖服务端回退到前端入口。默认 cookie 不设 `Secure`，以便本机 HTTP 调试；启用 HTTPS 后应在代理与浏览器侧确保只通过 HTTPS 访问。

启用 `trust_proxy` 时，客户端地址取 `X-Forwarded-For` 的最右一项，即由可信代理追加的那一跳。反向代理必须覆盖该请求头，不能原样透传客户端自带的同名头，否则限流可被伪造来源绕过。未启用 `trust_proxy` 时忽略该头。

普通 JSON 请求体读取时限为 30 秒，上传与素材请求为 2 小时，未设置全局读取超时以支持大文件上传与长连接流媒体。

初始化接口在首次启动时公开。若服务会直接暴露在公网，应先在本机完成初始化；初始化阶段的存储连接测试会访问填写的主机，允许指向私网是为了兼容自建 MinIO 与 NAS，不能把它当作内网探测防护。

## 4 维护操作

```bash
./tinymr -h
./tinymr --reset-access
./tinymr --reset
```

`--reset-access` 把管理员重置为 `admin/admin123` 并注销全部管理会话，其他数据保留。`--reset` 恢复初始状态，交互确认后执行，并询问是否清理远端原始文件。两项维护操作都要求服务已停止且监听端口空闲，由 `maintenance.CheckStopped` 检查，已有本服务或其它程序监听时拒绝执行；二进制不会自动重启服务。

未知参数、多余位置参数或同时传入两项重置参数时，二进制打印用法并退出 2。`go run` 的临时目录不能保留默认数据，建议先构建后运行：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
./tinymr -config /path/to/config.json
```

默认监听 `0.0.0.0:6044`，未指定 `-config` 与 `TINYMR_CONFIG` 时在二进制目录 `data/` 下生成配置、数据库与目录。浏览器打开 `http://127.0.0.1:6044/`，管理页为 `/admin`，按页面提示完成初始化。

## 5 备份

停止服务后复制整个数据目录即可，包含数据库、HLS 分片、本机原始文件与上传素材。SQLite 使用 WAL，运行中直接复制文件可能不一致。数据库包含明文远端密钥。保存在远端存储的原始文件不在本机备份内，需另行备份远端桶或目录。

## 6 开发与测试

```bash
go test ./...
go vet ./...
```

前端无构建步骤，`web/` 由 `go:embed` 打包。改完后端或前端后重新编译二进制即可。浏览器自动化与真实音频导入的临时数据使用独立目录与端口，不接触正式数据。

真实 WebDAV 可在临时前缀内做读写回归，凭据只通过进程环境变量传入，不写入文件：

```bash
TINYMR_DAV_URL=http://127.0.0.1:5244/dav/ \
TINYMR_DAV_USER='<用户名>' TINYMR_DAV_PASS='<密码>' \
go test ./internal/remote -run TestWebDAVRealEndpoint -v
```

测试会写入并删除 `originals/tinymr-test-<时间戳>/` 下的探针对象，覆盖空格与中文文件名。