# Tiny Music Radio 设计说明

服务端持续播放一个队列，听众用浏览器随时打开即可收听，每次进入听到的内容与位置随机，无法控制播放进度，无法提前切换。项目目标是在 512MB 内存的机器上无压力运行。

本文只写已确定的方案与判据，实测数据来源见文末。

## 1 技术选型

依赖版本均取截至 2026-12-06 的最新稳定版。

| 项 | 版本 | 依据 |
|---|---|---|
| 语言 | Go 1.27.4 | 当前最新稳定版；单二进制，HTTP + SQLite 实测 RSS 14.5MB |
| Web | 标准库 net/http | 无需框架，路由量小 |
| 数据库 | SQLite，modernc.org/sqlite v1.64.0（纯 Go，内置 SQLite 3.54.1） | 无 cgo，静态二进制，Alpine 可直接运行 |
| 转码 | 系统 ffmpeg，最低 7.0 | 跟随发行版，Debian trixie 自带 7.1.5；重编码 10 分钟音频峰值 RSS 约 58MB，导入并发固定为 1 |
| 前端 | hls.js 1.7.4 + SortableJS 1.15.7 | 无构建步骤，本地托管；hls.min.js 623KB，Sortable 625KB 解压 |
| 远端存储 | minio-go v7.4.1（S3 兼容含 R2）+ 自实现 WebDAV | 不拆构建产物，单二进制全带 |
| 加密 | golang.org/x/crypto v0.60.0（Argon2id） | 管理员与播放页密码哈希 |
| 限流 | golang.org/x/time v0.16.0 | 登录与开播接口限速 |

各 Go 依赖要求的最低 Go 版本均为 1.26.0，1.27.4 满足。Go 1.27 的 encoding/json 底层已换成 v2 实现，v1 API 保留，错误文案可能变化。

不采用 MySQL/MariaDB：单实例、写入只发生在曲目边界，SQLite WAL 足够，且省掉一个 200 到 400MB 的数据库进程。

不采用 Python：CPU 大头在 ffmpeg 子进程，Python 的 GIL 影响小，但空闲常驻 80 到 120MB 与 tiny 目标冲突。

不采用 Rust：没有 CPU 密集热点，省下的约 10MB 不足以抵消 async 与编译成本。

## 2 目录结构

```
tinymr/
  cmd/tinymr/main.go
  internal/
    config/      配置文件读写，权限 0600
    store/       SQLite 打开、迁移、事务
    catalog/     资料库目录与音频元数据
    transcode/   ffmpeg 调用与任务状态机
    timeline/    全局播放头与队列，纯逻辑
    remote/      远端存储接口与 s3、webdav 实现
    web/         HTTP 路由、静态页、模板
    auth/        会话与密码
  web/           HTML、CSS、JS、hls.js、SortableJS
  migrations/    SQL 迁移文件
  docs/
```

`timeline` 不依赖数据库以外的包，可独立单测。

## 3 数据模型

```sql
-- 音频。磁盘路径由目录与 uuid 决定，库中冗余存储便于核对
CREATE TABLE tracks (
  id            TEXT PRIMARY KEY,        -- uuid
  dir_id        INTEGER NOT NULL,        -- 所属目录
  title         TEXT NOT NULL,
  artist        TEXT,
  album         TEXT,
  duration_ms   INTEGER NOT NULL,
  bitrate       INTEGER NOT NULL,
  sample_rate   INTEGER NOT NULL,
  channels      INTEGER NOT NULL,
  source_sha256 TEXT,                    -- 原件校验值，保留原件时才有
  original_kept INTEGER NOT NULL DEFAULT 0,
  remote_synced INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL
);

-- 虚拟目录，支持多层嵌套
CREATE TABLE dirs (
  id         INTEGER PRIMARY KEY,
  parent_id  INTEGER REFERENCES dirs(id),
  name       TEXT NOT NULL,
  UNIQUE (parent_id, name)
);

CREATE TABLE playlists (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

-- 同一音频在一个播放列表内不可重复
CREATE TABLE playlist_items (
  id            INTEGER PRIMARY KEY,
  playlist_id   INTEGER NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
  track_id      TEXT NOT NULL REFERENCES tracks(id),
  position      INTEGER NOT NULL,
  alias_title   TEXT,
  alias_artist  TEXT,
  alias_album   TEXT,
  show_title    INTEGER NOT NULL DEFAULT 1,
  show_artist   INTEGER NOT NULL DEFAULT 1,
  show_album    INTEGER NOT NULL DEFAULT 0,
  UNIQUE (playlist_id, track_id)
);

-- 待播队列，当前曲目不在其中
CREATE TABLE queue_items (
  position INTEGER PRIMARY KEY,
  track_id TEXT NOT NULL REFERENCES tracks(id),
  title    TEXT,
  artist   TEXT,
  album    TEXT
);

-- 当前播放头，单行
CREATE TABLE playhead (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  track_id   TEXT REFERENCES tracks(id),
  playing    INTEGER NOT NULL DEFAULT 0,
  started_at INTEGER NOT NULL DEFAULT 0,
  title      TEXT,
  artist     TEXT,
  album      TEXT
);

CREATE TABLE history (
  id         INTEGER PRIMARY KEY,
  track_id   TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL
);

CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE sessions (
  id         TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL,
  ip         TEXT,
  user_agent TEXT
);
```

`settings` 至少包含：默认码率、缓存流时长（60 到 3600，默认 180）、缓存流可用方式（延迟可用默认，或立即可用）、播放页密码开关、播放页密码哈希、管理员用户名与密码哈希、自动打乱开关、是否保留原件、保留原件存放存储、存储列表（始终含本机存储）、品牌名、顶部显示顺序（四种）、底栏设置、侧栏宽度、外观模式与深色及浅色两套主题色和背景、字体来源与配置、界面语言、界面动画开关、页面信息 Markdown。

播放历史保留最近 200 条，每次写入后删除超出部分。

## 4 磁盘布局

```
data/
  incoming/                 待转码收件目录，可直接放入文件
  library/
    default/
      3f9c2a7e-.../
        init.mp4
        seg_00000.m4s
        seg_00001.m4s
        index.m3u8
    A/
    A/2024/                 多层嵌套对应真实目录
  originals/                保留原件时的存放处
  tinymr.db
  config.json               权限 0600
```

以数据库为准，禁止手工改动文件系统。启动时与资料库页打开时各做一次核对，磁盘多出或数据库缺失的条目只报告，不自动删除。

分片用 fMP4，4 秒一片。实测 10 分钟 128k 音频，fMP4 9.4MB，mpegts 11MB，fMP4 省约 17% 磁盘。

## 5 导入与转码

### 5.1 状态机

```
pending -> probing -> transcoding -> ready
                   \-> failed
```

1. 文件出现在 `incoming/`，管理页点「开始转码」触发，扫描整个收件目录。
2. 生成 uuid，ffprobe 取标题、艺人、专辑、时长、采样率、声道。
3. 保留原件开启时计算 SHA-256 并移动到 `originals/<uuid>/`，可选同步远端。
4. ffmpeg 转 128k AAC（码率可配）并切 fMP4 分片到 `library/<目录>/<uuid>/`。
5. 写数据库，状态置 `ready`，删除收件目录中的原文件。
6. 失败时记录原因，文件改名加 `.failed` 后缀留在收件目录，其余文件继续处理。管理页列出失败项，可重试。

中途崩溃可恢复：`transcoding` 状态的记录在启动时重扫，目录不完整则删除重来。

### 5.2 采样率统一

不同曲目的 AAC 采样率可能不同，跨曲目拼接需要 `EXT-X-MAP` 与 `EXT-X-DISCONTINUITY`。为降低复杂度，导入时统一重采样到 44.1kHz 或 48kHz，具体值待实测确定。分片内的 init 段独立，跨曲目时仍写 `EXT-X-DISCONTINUITY`。

### 5.3 重转

管理页支持单曲与按目录批量重转，任务串行执行并显示进度。修改默认码率只影响新导入。重转依赖原件，原件未保留时按钮置灰并提示原因。

## 6 播放时间线

### 6.1 全局共享

服务端维护唯一播放头：当前曲目、曲目内偏移、曲目开始时间。服务启动即推进，无人收听也走时间。重启后从数据库中的断点恢复。

队列播完一首，该曲目移到队列末尾，队列长度不变，形成循环。

### 6.2 自动打乱

每播完一首计数加一。队列任何增删，计数归零。计数达到当前队列长度时，在曲目边界打乱剩余队列，不含正在播放的曲目。

### 6.3 随机性来源

听众从 live edge 加入，听到的曲目与位置由打开时刻决定，因此天然随机。同时打开的两个听众会听到同一位置，这与「服务端持续播放一个队列」一致。

### 6.4 实时流与缓存流

两种模式共用同一条时间线，仅播放列表窗口不同。

| 模式 | 播放列表内容 | 前端配置 | 预期延迟 |
|---|---|---|---|
| 实时流 | 从当前分片起若干片，约 12 秒窗口 | maxBufferLength 约 6 秒 | 约 8 秒，不超过 15 秒 |
| 缓存流 | 额外列出未来时长内已存在的分片 | maxBufferLength 等于设置值 | 预取时长内抗抖动 |

缓存流时长取管理页设置，默认 180 秒，范围 60 到 3600。播放页自行切换，默认实时流。

缓存流可用方式由管理页设置，默认延迟可用。

- 延迟可用：开始播放后按媒体时间累计，满足缓存时长后播放页才可切到缓存流。队列页显示剩余准备时间。
- 立即可用：开始播放时把播放头前移设定媒体秒数，跨曲时被跳过的曲目移到队尾但不写历史，随后直接以缓存流播放。会跳过这段队列内容。

队列变更时已预取的分片允许播完，之后自动对齐新队列，最多一次不连续。

### 6.5 分片分发

分片为静态文件，直接由 net/http 提供，支持 Range。设置 `Cache-Control: public, max-age=31536000, immutable`，因为 uuid 目录内容不可变。

## 7 接口

管理接口统一前缀 `/api/admin`，需会话。播放接口公开，播放页密码开启时需播放凭证。

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | /api/admin/setup | 首次设置管理员用户名与密码 |
| GET | /api/setup/env | 初始化阶段检测 ffmpeg 与 ffprobe，可传绝对路径 |
| POST | /api/admin/login | 登录，下发会话 cookie |
| POST | /api/admin/logout | 登出 |
| GET | /api/admin/session | 当前会话与在线听众 |
| GET/POST | /api/admin/dirs | 目录列表与新建 |
| PATCH/DELETE | /api/admin/dirs/{id} | 重命名、移动、删除空目录 |
| GET | /api/admin/tracks | 分页、按目录、搜索 |
| PATCH/DELETE | /api/admin/tracks/{id} | 改标题、删除（有引用时返回引用清单） |
| POST | /api/admin/import/scan | 扫描收件目录并转码 |
| GET | /api/admin/import/status | 任务进度与失败项 |
| POST | /api/admin/tracks/{id}/retranscode | 单曲重转 |
| POST | /api/admin/dirs/{id}/retranscode | 目录批量重转 |
| POST | /api/admin/upload | 浏览器上传到收件目录 |
| GET/POST | /api/admin/storages | 存储列表与新增 |
| PATCH/DELETE | /api/admin/storages/{id} | 编辑或删除存储，id 不可改 |
| GET/POST | /api/admin/playlists | 列表与新建 |
| PATCH/DELETE | /api/admin/playlists/{id} | 重命名、删除 |
| GET/POST | /api/admin/playlists/{id}/items | 条目与追加（支持按目录批量） |
| PATCH/DELETE | /api/admin/playlists/{id}/items/{itemId} | 改别名、移除、排序 |
| GET | /api/admin/queue | 当前队列与播放头 |
| POST | /api/admin/queue/append | 追加音频或播放列表 |
| POST | /api/admin/queue/shuffle | 打乱剩余队列 |
| POST | /api/admin/queue/clear | 清空队列，需二次确认 |
| GET | /api/admin/settings | 读取设置 |
| PATCH | /api/admin/settings | 修改设置 |
| POST | /api/admin/remote/test | 测试远端连通性 |
| POST | /api/admin/remote/sync | 同步原件到远端 |
| GET | /api/admin/remote/list | 列出远端原件 |
| GET | /api/now | 当前曲目（标题、艺人），供播放页 |
| GET | /api/history | 最近历史，供播放页 |
| POST | /api/listen/auth | 播放页密码校验 |
| GET | /api/stream/{mode}.m3u8 | 实时流或缓存流播放列表 |
| GET | /api/segment/{trackId}/{name} | 分片文件 |

## 8 前端

两个页面，同一套静态资源，无构建步骤。已提供纯静态交互原型，见 `prototype/` 目录，含桌面、手机与深浅主题截图。前端 CSS 不使用任何渐变色。

### 8.1 播放页

- 全屏背景为中度模糊的星空图，文件本身已模糊，WebP 约 21KB。深浅两套主题各有一个播放页背景槽位，可上传或填 URL。
- 顶部按设置显示曲目与作曲家：默认两行，也可切换为「作曲家 - 标题」「标题 - 作曲家」或「仅标题」。只要存在当前曲目，暂停时仍显示曲目信息。
- 右上角小地球 SVG 加粗显示在线人数，点击只弹提示。
- 正中为裸 SVG 播放按钮，无圆形外框，桌面约 192px，移动端约 132px。播放中变为暂停图标。页面 15 秒无交互后按钮淡出，交互后恢复。
- 底部悬浮栏四个 SVG 图标：播放历史、播放设置、页面信息、管理入口。待机时缩小并降低透明度，悬停或触摸后放大、背景更实。管理页可设置始终活跃、背景不透明度与整体不透明度，外观页提供默认背景下的底栏预览。
- 页面信息以小问号弹窗展示，内容为 Markdown，可在管理页设置中编辑。
- 不显示进度条、剩余时间、未来列表。
- 播放页密码开启时，点击开播弹出密码框，验证成功下发长期 cookie。

### 8.2 管理页

- 首次访问为三步初始化：语言选择、环境检测、信息填写。顶部只显示「初始化」，不显示品牌。环境检测展示 ffmpeg 与 ffprobe 版本并允许指定绝对路径重测，最低 7.0。
- 左侧可调宽侧栏，顺序为队列、播放列表、资料库、导入、设置，队列为默认页。
- 小屏时侧栏变为覆盖式抽屉，点击导航后自动关闭。正文不再被管理页背景遮罩覆盖。
- 队列：当前曲目单独显示，不出现在待播列表。队列页提供播放与暂停，暂停保留曲目内进度。停止播放需二次确认，停止后当前曲目立即回到待播队列末尾。待播列表支持拖拽、上下移与移除。
- 缓存流可用方式在设置页选择。延迟可用显示准备倒计时，立即可用开始播放时前移播放头并立即启用缓存流。
- 播放列表：每条音频的「更多」单独控制标题、作曲家、专辑的显示与三个别名。追加到队列时复制别名。
- 资料库：多层目录、多选、批量入队或加入播放列表。「更多」可修改标题、作曲家、专辑并直接写入数据库。
- 删除音频时弹窗显示当前播放、待播队列与播放列表中的引用，可就地移除。
- 设置页分为外观、播放、转码、存储、账号、关于六个子标签。外观看品牌、页面信息、语言、深浅模式、两套主题色、四个背景槽位、字体、底栏与动画；播放看四种显示顺序、缓存时长与方式、密码、自动打乱；存储看存储列表与原件存放位置；关于看仓库与技术栈。

### 8.3 外观与字体

- 主题支持深色、浅色、跟随系统。深色为基准，深浅两套分别保存主题色、播放页背景与管理页背景。
- 字体默认 `MiSans VF`，直连 `https://dist.csdetr.dpdns.org/MiSansVF.ttf`，约 20MB。该地址 GET 返回 `access-control-allow-origin: *` 并支持 Range。
- 字体支持 URL 直连、保存到服务端分发、本地上传与跟随系统。直连失败时回退系统字体并显示状态；镜像模式由 Go 同源分发。恢复默认需要二次确认。
- 界面文案抽离到语言包，默认简体中文，English 预留未填。初始化第一步选择语言，外观设置可切换。
- 页面切换与弹窗带动画，外观设置可关闭，同时响应 `prefers-reduced-motion`。
- 弱文字在深浅主题与面板上不低于 4.5 对比度，自定义亮色主题色时按钮文字按亮度自动选择。

## 9 认证

- 管理员：首次访问引导设置。密码用 Argon2id 哈希。登录写 `sessions` 表，下发 HttpOnly、SameSite=Lax 的 cookie，长期有效，可单设备踢出。
- 播放页：可在管理页设置密码，验证通过后下发长期 cookie。未设置密码时不校验。
- 服务只跑 HTTP，cookie 不设 Secure。公网部署需自行套 TLS 反向代理。

## 10 远端存储

接口：

```go
type Remote interface {
    Put(ctx context.Context, key string, r io.Reader, size int64) error
    Get(ctx context.Context, key string) (io.ReadCloser, error)
    Stat(ctx context.Context, key string) (int64, error)
    List(ctx context.Context, prefix string) ([]string, error)
    Delete(ctx context.Context, key string) error
}
```

- S3 兼容用 minio-go，配置 region 填 `auto` 即适配 R2，另提供 R2 快捷选项预填端点模板。
- WebDAV 用标准库实现 PUT、GET、PROPFIND、DELETE。
- 存储改为列表配置，始终包含不可删除的本机存储。每项包含 id、显示名称、类型与连接配置。
- id 只能使用小写英文字母与下划线，创建后不可修改；名称可留空，界面显示时回退到 id。
- 保留原件、远端同步与后续备份均从已配置存储列表选择。删除被引用的存储时回落到本机存储。
- 密钥存 SQLite。数据库备份会带上明文密钥，文档需注明。
- 同步为手动触发，可单曲或批量。

## 11 构建与部署

Go 版本固定为 1.27.4。若系统未安装，可在 `go.mod` 写入 `toolchain go1.27.4`，构建时由 `GOTOOLCHAIN` 自动拉取对应工具链。

构建：

```
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
```

- 依赖锁定：`go.mod` 记录上表全部版本，`go.sum` 一并提交，构建可复现。
- Linux（Debian、Alpine）、Windows、macOS 交叉编译同一份代码。
- Linux 为完整支持与测试目标。Windows 与 macOS 保证可编译、核心流程可用，文档注明未完整测试。
- macOS 最低 13 Ventura，这是 Go 1.27 的要求。
- 默认监听 `0.0.0.0:6044`。
- 附 systemd 单元示例与 Dockerfile 参考示例，Docker 示例镜像内安装 ffmpeg。
- ffmpeg 最低 7.0，实际使用发行版自带版本，不锁定具体小版本。

内存预算（512MB 机器）：

| 项 | 占用 |
|---|---|
| Go 服务（Go 1.27，含 SQLite） | 实测 RSS 14.5MB |
| ffmpeg 导入峰值 | 约 58MB，同时只 1 个 |
| 文件页缓存 | 内核按需回收 |

## 12 已知风险

1. 全局时间线 HLS 直播列表的滑动窗口与 live edge 加入需实测确认。
2. 跨曲目采样率不一致需统一重采样或 `EXT-X-DISCONTINUITY`，待实测。
3. 缓存流列出未来分片时，hls.js 是否按预期提前下载需实测。
4. 远端存储的错误码映射与重试需在 R2、MinIO、WebDAV 三类环境实测。
5. 数据库备份含明文远端密钥。
6. Go 1.27 将 encoding/json 底层换为 v2，错误文案与 v1 不同，前端若依赖错误字符串需改按状态码处理。

## 13 实测数据来源

本机 linux/amd64。早期测量用 Go 1.25.0，最终版本复核用 Go 1.27.4；ffmpeg 7.1.5。

| 项 | 数值 |
|---|---|
| Go 1.27 HTTP + SQLite 二进制 | 10,264,736 字节，RSS 14,572KB |
| Go 1.27 SQLite + Argon2id 最小程序 | 8,183,968 字节，运行正常，SQLite 3.54.1 |
| Go 1.27 minio-go 最小程序 | 6,607,008 字节，间接依赖 231 个模块 |
| 空 HTTP 服务二进制（Go 1.25） | 5.3MB，RSS 1936KB |
| 纯 Go SQLite 进程 RSS（Go 1.25） | 11.0MB |
| minio-go 增量（Go 1.25） | 2.4MB |
| aws-sdk-go-v2/s3 增量（Go 1.25） | 4.2MB |
| 自研 SigV4 增量（Go 1.25） | 0.04MB |
| 10 分钟 128k 音频 fMP4 分片 | 9.4MB |
| 同上 mpegts 分片 | 11MB |
| 重编码峰值 RSS | 约 58MB |
| hls.min.js 1.7.4 | 623,915 字节 |
| hls.light.min.js 1.7.4 | 388,933 字节 |
| SortableJS 1.15.7 解压 | 625.1KB |
