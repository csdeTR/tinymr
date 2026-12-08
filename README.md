# Tiny Music Radio

自托管的持续音乐电台。服务端维护一条全局播放时间线，听众打开页面即可收听当前内容，不能拖动进度或切歌。目标是在 512MB 内存的机器上稳定运行。

当前状态：Go 服务端开发中。交互原型位于 `prototype/`，正式前端将放在 `web/`。

## 运行

```bash
go run ./cmd/tinymr
```

服务默认监听 `0.0.0.0:6044`，首次启动会在 `data/` 下生成配置、数据库与存储目录。浏览器访问 `http://127.0.0.1:6044/`，管理页为 `/admin`。

首次开发构建会由 Go 工具链自动下载 1.27.4。ffmpeg 与 ffprobe 最低版本为 7.0。

## 配置

默认配置文件为 `data/config.json`，权限 0600。可用 `-config` 或 `TINYMR_CONFIG` 指定其他路径。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `listen` | `0.0.0.0:6044` | HTTP 监听地址 |
| `data_dir` | `data` | 数据目录 |
| `ffmpeg` | `ffmpeg` | ffmpeg 可执行文件路径 |
| `ffprobe` | `ffprobe` | ffprobe 可执行文件路径 |
| `log_level` | `info` | `debug`、`info`、`warn`、`error` |
| `trust_proxy` | `false` | 是否信任反向代理传入的客户端 IP |
| `max_upload_mb` | `1024` | 单个音频上传上限 |

可用环境变量覆盖：`TINYMR_LISTEN`、`TINYMR_DATA_DIR`、`TINYMR_FFMPEG`、`TINYMR_FFPROBE`、`TINYMR_LOG_LEVEL`、`TINYMR_TRUST_PROXY`、`TINYMR_MAX_UPLOAD_MB`。

## 数据目录

```
data/
  incoming/     待转码收件目录
  library/      HLS 分片与曲目清单
  originals/    保留原件
  assets/       上传的字体与背景
  tmp/          转码临时目录
  tinymr.db     SQLite 数据库
  config.json   配置
```

以数据库为准，不支持手工改动库目录。服务仅提供 HTTP，公网部署需自行配置 TLS 反向代理。

## 开发

```bash
go test ./...
go vet ./...
```

构建静态二进制：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
```

详细设计见 `docs/design.md`。
