# Tiny MusicRadio 部署与运维

本文记录运行配置、数据目录、部署、备份与测试。设计与接口见 [design.md](design.md)。

## 1 配置

### 1.1 start.sh 配置

推荐使用根目录的 `start.sh`。脚本读取同目录的 `config.conf`，每次构建到 `.build/tinymr` 后启动；构建失败时保留上一份二进制。仓库只提供模板，首次使用先复制：

```bash
cp config.conf.example config.conf
```

`config.conf` 保存本机路径与端口，不纳入版本管理。解析采用受限的 `key=value`，不执行文件内容，支持注释与引号：

| 键 | 默认值 | 说明 |
|---|---|---|
| `GO_BIN` | `go` | Go 可执行文件，可填绝对路径 |
| `LISTEN_ADDR` | `0.0.0.0` | 监听地址，IPv6 自动加方括号 |
| `LISTEN_PORT` | `6044` | 监听端口 |
| `CONFIG_JSON` | `data/config.json` | 传给 `-config` 的配置文件 |

### 1.2 服务配置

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

## 2 数据目录

```
data/
  incoming/     待转码收件目录
  library/      HLS 分片与曲目清单
  originals/    保存到本机的原始文件
  assets/       上传的字体与背景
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

```bash
docker build -t tinymr .
docker run -d --name tinymr -p 6044:6044 -v tinymr-data:/data tinymr
```

构建阶段默认使用 `proxy.golang.org`。网络不可达时通过构建参数改用可达代理：

```bash
docker build --build-arg GOPROXY=https://goproxy.cn,direct -t tinymr .
```

镜像基于 Alpine 3.23，包含 ffmpeg 8 与 ca-certificates，以非 root 用户运行。

### 3.3 反向代理

服务只提供 HTTP。公网部署必须在前置反向代理终止 TLS，并把 `/`、`/admin` 及其子路径一并转发，直接路径的深链接依赖服务端回退到前端入口。默认 cookie 不设 `Secure`，以便本机 HTTP 调试；启用 HTTPS 后应在代理与浏览器侧确保只通过 HTTPS 访问。

启用 `trust_proxy` 时，客户端地址取 `X-Forwarded-For` 的最右一项，即由可信代理追加的那一跳。反向代理必须覆盖该请求头，不能原样透传客户端自带的同名头，否则限流可被伪造来源绕过。未启用 `trust_proxy` 时忽略该头。

普通 JSON 请求体读取时限为 30 秒，上传与素材请求为 2 小时，未设置全局读取超时以支持大文件上传与长连接流媒体。

初始化接口在首次启动时公开。若服务会直接暴露在公网，应先在本机完成初始化；初始化阶段的存储连接测试会访问填写的主机，允许指向私网是为了兼容自建 MinIO 与 NAS，不能把它当作内网探测防护。

## 4 维护操作

```bash
./start.sh -h
./start.sh --reset-access
./start.sh --reset
```

`--reset-access` 把管理员重置为 `admin/admin123` 并注销全部管理会话，其他数据保留。`--reset` 恢复初始状态，交互确认后执行，并询问是否清理远端原始文件。两项维护操作都要求服务已停止且监听端口空闲；脚本不会自动重启服务。

启动前脚本会请求 `/api/health`。同一地址已有本服务时直接提示并退出 0；端口被其它程序占用时错误退出。`--reset` 与 `--reset-access` 在任一情况下都拒绝执行。

也可以直接运行或构建：

```bash
go run ./cmd/tinymr
```

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
./tinymr -config /path/to/config.json
```

默认监听 `0.0.0.0:6044`，首次启动在 `data/` 下生成配置、数据库与目录。浏览器打开 `http://127.0.0.1:6044/`，管理页为 `/admin`，按页面提示完成初始化。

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