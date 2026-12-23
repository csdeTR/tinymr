# Tiny MusicRadio 设计说明

服务端持续播放一个队列，听众通过浏览器随时打开即可收听，每次进入听到的内容与位置随机，无法控制播放进度，无法提前切换。项目目标是在 512MB 内存的机器上稳定运行。

核心结构参考 [cheatsnake/airstation](https://github.com/cheatsnake/airstation)（MIT）：上传后转码、资料库、播放列表、队列与 HLS 推流沿用相同形态。当前实现已扩展出多层资料库目录、原始文件管理、远端存储与迁移、传输历史、缓存流与本地缓存、History 路由与响应式布局等能力，功能范围不再与该参考项目一致，本文以当前实现为准。

本文仅记录已确定的方案与判据，关键实测结论见文末，完整数据保存在项目内部记录。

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

各 Go 依赖要求的最低 Go 版本均为 1.26.0，1.27.4 满足要求。Go 1.27 的 encoding/json 底层已更换为 v2 实现，v1 API 保留，错误文案可能变化。

不采用 MySQL/MariaDB：单实例、写入仅发生在曲目边界，SQLite WAL 足够，且可节省一个 200 至 400MB 的数据库进程。

不采用 Python：CPU 消耗主要在 ffmpeg 子进程，Python 的 GIL 影响较小，但空闲常驻内存为 80 至 120MB，与轻量目标冲突。

不采用 Rust：没有 CPU 密集热点，节省的约 10MB 不足以抵消 async 与编译成本。

## 2 目录结构

```
tinymr/
  cmd/tinymr/main.go
  internal/
    config/      配置文件读写，权限 0600
    store/       SQLite 打开、迁移、事务
    catalog/     资料库目录与音频元数据
    library/     音频与目录的物理文件联动、批量删除与移动
    transcode/   ffmpeg 调用、任务状态机与原始文件管理
    timeline/    全局播放头与队列，纯逻辑
    settings/    设置结构与校验
    remote/      远端存储接口与 s3、webdav 实现
    transfer/    远端原始文件上传与迁移队列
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
  source_sha256 TEXT,                    -- 原始文件校验值，保存原始文件时才有
  original_path  TEXT NOT NULL DEFAULT '',
  original_kept INTEGER NOT NULL DEFAULT 0,
  remote_synced INTEGER NOT NULL DEFAULT 0,
  size_bytes         INTEGER NOT NULL DEFAULT 0,  -- HLS 文件总大小
  original_size_bytes INTEGER NOT NULL DEFAULT 0, -- 原始文件大小
  original_storage   TEXT NOT NULL DEFAULT 'local',
  original_key       TEXT NOT NULL DEFAULT '',     -- 远端对象键
  original_name      TEXT NOT NULL DEFAULT '',
  remote_state  TEXT NOT NULL DEFAULT '',  -- pending、done、failed
  remote_error  TEXT NOT NULL DEFAULT '',
  library_path  TEXT NOT NULL,
  segments_json TEXT NOT NULL,
  segment_count INTEGER NOT NULL,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

-- 虚拟目录，支持多层嵌套；system 目录不允许重命名或删除
CREATE TABLE dirs (
  id         INTEGER PRIMARY KEY,
  parent_id  INTEGER REFERENCES dirs(id),
  name       TEXT NOT NULL,
  system     INTEGER NOT NULL DEFAULT 0,
  UNIQUE (parent_id, name)
);

CREATE TABLE playlists (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL,
  show_artist INTEGER NOT NULL DEFAULT 1,
  show_album  INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL
);

-- 同一音频可重复出现在一个播放列表内，是否跳过重复由请求参数决定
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
  show_album    INTEGER NOT NULL DEFAULT 0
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

-- 转码任务。dir_id 为空时回退默认目录，目录删除时由外键置空
CREATE TABLE import_jobs (
  id            TEXT PRIMARY KEY,
  source_path   TEXT NOT NULL,
  original_name TEXT NOT NULL,
  status        TEXT NOT NULL,
  progress      REAL NOT NULL DEFAULT 0,
  size_bytes    INTEGER NOT NULL DEFAULT 0,
  track_id      TEXT,
  dir_id        INTEGER REFERENCES dirs(id) ON DELETE SET NULL,
  metadata_json TEXT NOT NULL DEFAULT '',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  error         TEXT NOT NULL DEFAULT '',
  bitrate       INTEGER NOT NULL DEFAULT 0,  -- 0 表示使用全局设置
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

-- 媒体时间轴。每开始一次播放写一行，seq_base 为该次播放第 0 个分片的媒体序号
CREATE TABLE timeline_items (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id      TEXT NOT NULL,
  duration_ms   INTEGER NOT NULL,
  segment_count INTEGER NOT NULL,
  seq_base      INTEGER NOT NULL,
  deleted       INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL
);

-- 更换原始文件时的待提交文件，24 小时后清理
CREATE TABLE originals_staging (
  token         TEXT PRIMARY KEY,
  track_id      TEXT NOT NULL,
  path          TEXT NOT NULL,
  original_name TEXT NOT NULL,
  sha256        TEXT NOT NULL,
  size_bytes    INTEGER NOT NULL,
  metadata_json TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL
);

-- 远端原始文件传输队列，每个曲目最多一条；state 为 pending、running、failed 或 done
CREATE TABLE original_transfers (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id          TEXT NOT NULL UNIQUE,
  kind              TEXT NOT NULL CHECK (kind IN ('upload', 'migrate', 'move')),
  source_storage    TEXT NOT NULL DEFAULT '',
  source_key        TEXT NOT NULL DEFAULT '',
  source_path       TEXT NOT NULL DEFAULT '',
  source_sha256     TEXT NOT NULL DEFAULT '',
  target_storage    TEXT NOT NULL,
  target_key        TEXT NOT NULL,
  state             TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'failed', 'done')),
  attempts          INTEGER NOT NULL DEFAULT 0,
  next_attempt_at   INTEGER NOT NULL DEFAULT 0,
  size_bytes        INTEGER NOT NULL DEFAULT 0,
  transferred_bytes INTEGER NOT NULL DEFAULT 0,
  last_error        TEXT NOT NULL DEFAULT '',
  cleanup_storage   TEXT NOT NULL DEFAULT '',
  cleanup_key       TEXT NOT NULL DEFAULT '',
  cancel_requested  INTEGER NOT NULL DEFAULT 0,
  started_at        INTEGER NOT NULL DEFAULT 0,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL
);

CREATE INDEX idx_original_transfers_claim ON original_transfers(state, next_attempt_at, created_at);
CREATE INDEX idx_original_transfers_target ON original_transfers(target_storage);
CREATE INDEX idx_original_transfers_source ON original_transfers(source_storage);

-- 浏览器分片上传会话；received_bitmap 按分片序号记录已接收分片
CREATE TABLE upload_sessions (
  id              TEXT PRIMARY KEY,
  fingerprint     TEXT NOT NULL,
  file_name       TEXT NOT NULL,
  size_bytes      INTEGER NOT NULL,
  chunk_size      INTEGER NOT NULL,
  total_chunks    INTEGER NOT NULL,
  received_bitmap BLOB NOT NULL,
  received_chunks INTEGER NOT NULL DEFAULT 0,
  received_bytes  INTEGER NOT NULL DEFAULT 0,
  expected_sha256 TEXT NOT NULL DEFAULT '',
  state           TEXT NOT NULL CHECK (state IN ('open', 'completing', 'done')),
  final_name      TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  expires_at      INTEGER NOT NULL
);

CREATE INDEX idx_upload_sessions_fingerprint ON upload_sessions(fingerprint, state);
CREATE INDEX idx_upload_sessions_expiry ON upload_sessions(expires_at);

-- 迁移完成后待删除的存储配置，避免在迁移尚未结束时就移除连接信息
CREATE TABLE storage_retirements (
  storage_id TEXT PRIMARY KEY,
  target_id  TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

-- 远端原始文件删除失败的待清理记录，不设外键，曲目删除后仍保留
CREATE TABLE pending_remote_deletes (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id   TEXT NOT NULL,
  title      TEXT NOT NULL,
  storage_id TEXT NOT NULL,
  object_key TEXT NOT NULL,
  last_error TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
```

迁移 0003 重建 `playlist_items` 以移除旧唯一约束，保留主键、字段与排序索引。迁移 0004 重建 `import_jobs`，把 `dir_id` 外键改为 `ON DELETE SET NULL`，保留状态索引与目录索引。迁移 0005 新增媒体时间轴，0006 增加播放列表显示字段，0007 增加转码任务与曲目的远端状态，0008 增加目录系统标记，0009 新增待清理远端删除记录表，0010 新增远端传输队列表，0011 重建 `import_jobs` 以移除远端状态列，0012 新增待删除存储配置表，0013 为传输类型加入 `move`，0014 重建 `original_transfers` 把成功完成的记录保留为 `done`，0015 为曲目增加 `audio_version`（默认 1，重转码自增）用于分片地址版本化，0016 新增浏览器分片上传会话表，0017 新增文件操作日志 `fs_jobs` 与待删除文件表，并补充队列、历史与上传会话查询索引。迁移 0007 的远端列保留在曲目表中，任务列表通过曲目关联展示。新列均带默认值，可对现有数据库原地执行；程序启动时若数据库迁移版本高于当前二进制支持的版本会拒绝启动。

`settings` 至少包含：默认比特率、缓存流时长（60 到 600，默认 180，开启扩展后放宽到 3600）、缓存流可用方式（延迟可用默认，或立即可用）、播放页密码开关、播放页密码哈希、管理员用户名与密码哈希、自动打乱开关、增删队列时是否重置打乱进度（默认开启）、打乱间隔（0 到 9999，0 表示跟随当前队列长度）、是否保存原始文件、原始文件存放存储、存储列表（始终含本机存储）、品牌名、顶部显示顺序（四种）、资料库行与列显示（作曲家、专辑、比特率、时长、添加时间，默认全开）、底栏设置、侧栏宽度、外观模式与深色及浅色两套主题色和背景、字体来源与配置、全局专辑图片、界面语言、服务端时区（IANA 名称，默认 UTC）、界面动画开关、页面信息 Markdown、是否显示管理入口、指针移动唤醒阈值（100 到 2000，默认 500）与低占用六项开关。低占用开关存于 `lowMemory`，包括 `sequentialImport`、`weakPasswordHash`、`limitGoMemory`、`ffmpegSingleThread`、`serialUploads` 与 `compactSqlite`，默认全部关闭；低占用模式下接口按全开返回并忽略写入，但保留用户为将来标准模式保存的偏好。播放列表的显示字段单独存于 `playlists` 表。资料库列设置存于 `libraryColumns`，格式版本为 3；作曲家、专辑、比特率、时长与添加时间默认开启，原始文件存储默认关闭。

底栏设置分为活跃状态与隐藏状态。两种状态各自包含背景不透明度、整体不透明度与显示尺寸；隐藏状态另有下移距离。原型默认活跃状态为 0.72、1、1，隐藏状态为 0.34、0.55、0.88，下移 12px。隐藏状态以底边为基准缩放并下移，不再围绕中心缩放。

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
  originals/                保存到本机时的原始文件
  assets/                   上传的字体与背景
  tmp/
    orig/                   更换原始文件的待提交文件
    transfers/              远端传输临时文件
    upload-sessions/        浏览器分片上传暂存文件
    trash/                  删除与恢复出厂的待清理文件
  tinymr.db
  config.json               权限 0600
```

数据根目录及 incoming、library、originals、assets、tmp 使用 0700；SQLite 主文件与 WAL/SHM 在打开后尝试设为 0600。systemd 单元同时设置 `StateDirectoryMode=0700` 与 `UMask=0077`。数据库保存管理员与收听密码哈希、会话哈希及明文远端密钥，目录不可被其它本机用户读取。

选择远端存储保存原始文件时，导入完成后本机先保留副本，后台上传并校验大小成功后才删除；传输中断或校验失败时副本保留，可重试。对象键为 `originals/<uuid>/original.<ext>`。重新转码时临时下载到 `tmp/`，迁移与同步的临时文件位于 `tmp/transfers/`，由传输队列自行清理；更换原始文件的 staging 文件按 24 小时清理；浏览器分片上传的暂存文件位于 `tmp/upload-sessions/`，按 30 分钟滑动过期。服务启动时只清理其余 `tmp` 残留，不删除这三类目录中的在途文件。恢复出厂的本地文件先移入 `.reset-trash-<id>`，数据库清空成功后再删除。清空顺序先删播放头再删曲目，避免 `playhead.track_id` 外键阻止删除；同时清理待删除存储登记。

以数据库为准，禁止手工改动文件系统。启动时与资料库页打开时各执行一次核对，磁盘多出或数据库缺失的条目仅报告，不自动删除。

分片使用 fMP4，每片 4 秒。实测 10 分钟 128k 音频，fMP4 为 9.4MB，mpegts 为 11MB，fMP4 节省约 17% 磁盘空间。

## 5 导入与转码

### 5.1 状态机

```
pending -> probing -> transcoding -> ready
    ^          |            |
    |          v            v
  paused <- failed       paused
```

1. 文件出现在 `incoming/`，管理页点击「开始转码」后选择目标目录，再扫描整个收件目录。任务记录目标目录；目录被删除时，活跃任务置为失败并写入提示，已完成任务仅清空目标目录引用。
2. 生成 uuid，ffprobe 取标题、艺人、专辑、时长、采样率、声道与比特率。请求 `format_tags` 与 `stream_tags`，标签名不区分大小写，兼容 FLAC、Ogg Vorbis 与 MP3。比特率优先取音频流 `bit_rate`，缺失时取 `format.bit_rate`，缺失或为 N/A 时记 0。
3. 保存原始文件开启时计算 SHA-256，保留在 `originals/<uuid>/`，任务完成时与曲目一起进入文件列表。
4. ffmpeg 转 128k AAC（比特率可配，批量重转可带任务级比特率）并切 fMP4 分片到 `library/<目录>/<uuid>/`。探测到原始文件比特率且低于请求值时，实际目标比特率取原始文件值，最低保护 8kbps；请求参数的 64 到 320 只约束用户选择值。有效比特率写回任务与曲目，前端按曲目值显示。
5. 先写数据库并置 `ready`，再按设置处理原始文件。目标为本机时直接保留；目标为远端时把上传任务写入 `original_transfers` 并立即返回，任务保持 `ready`，由后台传输队列上传、校验大小，成功后删除本机副本并把曲目置为已同步。上传失败保留本机副本，任务与曲目写入 `remote_state=failed` 和原始错误。重试上传不重新转码，成功后清理本机副本。未勾选保存原始文件时，转码完成后直接删除输入文件。
6. 失败时记录原因，文件名添加 `.failed` 后缀并保留在收件目录，其余文件继续处理。管理页列出失败项，可重试。
7. 暂停支持等待当前文件完成与立即中断两种模式；立即中断会终止 ffmpeg、清理临时目录并把任务置 `paused`，恢复后从头转码。删除任务时已完成项只删记录，未完成项可选回收到收件目录或连同原始文件删除；回收目标已存在时返回 409，保留任务与两份文件，不覆盖。
8. 收件目录可多选删除磁盘文件。删除拒绝绝对路径、`..`、符号链接、非音频文件以及仍被任务引用的文件；扫描与删除共用互斥锁，避免并发插入任务。
9. 任务列表先显示处理中任务，再按 `created_at` 与行号稳定排序显示等待任务，最后显示暂停、完成与失败任务。等待与暂停任务显示队列序号，与后台先进先出顺序一致。暂停全部与恢复全部作用于所有可操作任务。

中途崩溃可恢复：`transcoding` 状态的记录在启动时重扫，目录不完整则删除重来；`paused` 状态保持不变。

### 5.2 采样率统一

不同曲目的 AAC 采样率可能不同，跨曲目拼接需要 `EXT-X-MAP` 与 `EXT-X-DISCONTINUITY`。为降低复杂度，导入时统一重采样到 44.1kHz 或 48kHz，具体值待实测确定。分片内的 init 段独立，跨曲目时仍写 `EXT-X-DISCONTINUITY`。

### 5.3 重转

管理页支持单曲与按目录批量重转，任务串行执行并显示进度。修改默认比特率仅影响新导入。重转依赖原始文件，未保存时直接提示，不调用接口。原始文件在本机时直接读取，在远端时临时下载；转码成功后把新原始文件写入本机 `originals/<uuid>/`，再按当前存储重新排队上传，目标对象键保持不变。重转前读取原始文件元数据与比特率，与当前曲目不同时并排展示两套值，可一键采用或手工修改，最终值写入任务并按值转码。单曲与批量重转都先弹窗选择目标比特率。该曲目存在等待或进行中的原始文件传输时拒绝重新转码，避免同一曲目同时存在多条传输记录。重新转码入队前与任务开始前检查活跃缓存窗口，替换音频前在时间轴锁内再次检查；当前曲目、待播队列以及已完成但仍在窗口内的曲目都拒绝重转，接口返回 409 `track_in_cache_window`。替换前若窗口因播放推进或设置变化覆盖该曲目，任务进入失败并清理临时目录与已替换文件，不写入新音频。批量与目录重转把被拒绝的曲目计入 `skipped`，前端提示排队与跳过数量。

原始文件操作与转码任务互斥：曲目存在 pending、paused、probing 或 transcoding 任务时，移动、补充、移除原始文件与重试上传都返回冲突，批量移动把此类曲目计为 `track_busy`。转码任务开始时与替换音频前都复核播放头，替换前还比对原始文件路径、存储与 SHA-256 快照，不一致则恢复旧分片并失败。重转码成功后把该曲目的时间轴记录标记失效。移动曲目或目录只刷新当前曲目快照，不重载播放位置。

删除与移除只在父目录正好是 `data/originals/<trackID>` 时清理整个目录；数据库中的原始路径指向其它位置时只删除该文件本身，避免连带删除用户目录。

每个曲目的原始文件信息包括校验值、大小、存放存储与对象键。资料库「更多」提供原始文件按钮：有原始文件时显示「原始文件信息」，打开独立子弹窗查看上述字段并可更换或移除；无原始文件时显示「添加原始文件」，直接进入补充流程。更换先写入 `tmp/orig/` 并计算新校验值，与当前值不同时要求二次确认；提交失败时保留原状。移除原始文件先删远端再删本机，远端失败时中止。删除音频与删除目录时原始文件随音频一起删除。

## 6 播放时间线

### 6.1 全局共享

服务端维护唯一播放头：当前曲目、曲目内偏移、曲目开始时间。服务启动后即持续推进，无人收听时也按时间推进。重启后从数据库中的断点恢复。

队列播完一首，该曲目移到队列末尾，队列长度不变，形成循环。

### 6.2 自动打乱

每播完一首计数加一。打乱间隔由 `shuffleAfter` 控制，范围 0 至 9999，0 表示使用当前队列长度（含回到队尾的当前曲目）；达到间隔时在曲目边界打乱剩余队列并清零计数，不含正在播放的曲目。`shuffleResetOnQueueChange` 默认开启，控制队列增删是否清零计数；手动打乱与清空队列始终清零。新增 `POST /api/admin/queue/reset-shuffle` 仅清零当前计数并持久化，不改变队列顺序、不打断播放，空队列或无当前曲目时幂等成功。队列状态接口返回当前计数，队列页自动打乱卡片按配置间隔与剩余曲目数显示倒计时；关闭自动打乱时显示已关闭。

### 6.3 随机性来源

听众从 live edge 加入，听到的曲目与位置由打开时刻决定，因此天然随机。同时打开的两个听众会听到同一位置，这与「服务端持续播放一个队列」一致。

### 6.4 实时流与缓存流

两种模式共用同一条媒体时间线，缓存流的目标是实时播放头向前回退固定媒体时长，而不是把未来内容提前缓存。

每次曲目开始播放（自然切换、循环、立即模式跳过、启动恢复）在 `timeline_items` 写入一行，记录该次播放第 0 个分片的媒体序号 `seq_base`。暂停只冻结播放头，不改变媒体位置。启动恢复时若当前曲目缺少记录，补一行 `seq_base = playhead.media_seq`。删除曲目时把相关行标记 `deleted`，保留时间轴位置。

缓存目标计算：当前曲目内偏移大于延迟时，目标就在当前曲目；否则用剩余秒数沿 `seq_base` 向前遍历历史行。历史不足时缓存未就绪，准备时间按缺少的媒体秒数计算；目标落在已删除行时回退到其后最近可播放曲目的起点并标记降级，单条历史删除不阻断整个缓存窗口，清单从可播放边界继续并保持序号连续。立即模式在开始播放时直接把实时播放头前移设定时长，被跳过的曲目同样留下时间轴行。缓存窗口保护按实时边缘与配置延迟扫描时间轴行，包含当前曲目、待播队列与窗口内已完成曲目；历史不足导致目标未就绪时，已覆盖的延迟区间同样受保护。

| 模式 | 播放列表窗口 | 前端配置 | 预期延迟 |
|---|---|---|---|
| 实时流 | 当前分片起至少 3 段 | maxBufferLength 30 秒 | 约 8 秒，不超过 15 秒 |
| 缓存流 | 缓存目标分片到实时边缘的完整窗口，约等于设定缓存时长 | startPosition 0；启用本地缓存时内存窗口为 30 至 60 秒，禁用时为整个缓存窗口，maxMaxBufferLength 再留 60 秒 | 固定媒体延迟，受 4 秒分片边界影响 |

缓存清单仍是 live 类型，不带 `EXT-X-ENDLIST`。清单从目标位置连续列到当前正在播放的分片，跨曲输出 `EXT-X-DISCONTINUITY` 与独立 `EXT-X-MAP`。缓存流清单支持可选 `fromSeq`：客户端已播放过分片后统一请求 `上次已播分片序号 + 1`，服务端从时间轴连续行生成到实时边缘；请求越界、起始或后续行已删除、分片数与记录不一致、相邻行不连续或超过分片上限时返回 410 `resume_unavailable`，客户端清空续播序号后回退到正常缓存窗口并一次性提示。缓存未就绪返回 409 `cache_not_ready`，无当前曲目返回 404 `no_current`，均不作为网络错误处理。进入缓存流后客户端会预取整个窗口，联网时随清单刷新继续追加新分片；断网时暂停预取，使用已缓冲内容继续播放，恢复网络后自动调用 `startLoad()` 并继续预取；续播清单含大量历史追赶分片时，只把已播位置之后且位于配置缓存时长内的分片加入预取。缓存超过 300 秒时，队列页保存前弹窗说明流量与内存代价，确认后仍可保存。

播放页默认启用本地缓存。预取分片写入 IndexedDB 的 `tmr-cache` 库，内存中的 MSE 缓冲只保留 30 至 60 秒，本地内容按需补入同一个缓冲，不重建播放器，也不改变播放进度。窗口滑动和播放序号推进时会删除窗口外及已播放的片段；单个浏览器的占用上限取存储配额的 60% 与 256MiB 中的较小值，配额不足时降级为仅内存并停止预取。勾选“禁用本地缓存”后不再写入或读取 IndexedDB，整个缓存窗口留在内存；长窗口会占用较多内存，界面与队列确认保留代价提示。暂停、切换实时流、刷新最后一个播放页或手动清空都会删除本地内容。旧版本保存的关闭状态在升级时统一迁移为默认启用。

只有传输失败、超时或浏览器离线事件进入断网状态；HTTP 401 弹出密码框，404 标记在线、销毁播放器、清空当前状态并提示无当前曲目，409 按短退避核对缓存就绪后重建，410 清空续播序号后回退当前窗口，均不显示网络中断。断网或清单探测连续失败后，播放页每秒检查 `currentTime` 是否增长。缓冲尚有余量时继续播放并重试，恢复网络后先调用 `startLoad()`，仍停滞且网络可用时才重建 HLS。状态条按断线时长、内存与本地剩余可播时长给出提示；缓冲耗尽前显示恢复倒计时，耗尽后提示流已中断。

跨曲时媒体序号连续，清单通过 `EXT-X-DISCONTINUITY` 与独立 `EXT-X-MAP` 表达换曲。分片分发按曲目 uuid 与不可变文件名缓存，不使用播放序号命名文件。

缓存流时长取管理页设置，默认 180 秒。滑块默认范围为 60 至 600 秒，超过 300 秒保存前确认；打开扩展开关后放宽到 3600 秒，关闭时超过 600 秒的值夹到 600。播放页可自行切换，默认为实时流。

缓存流可用方式由管理页设置，默认延迟可用。

- 延迟可用：开始播放后按媒体时间累计，满足缓存时长后播放页方可切换至缓存流。队列页显示剩余准备时间。
- 立即可用：开始播放时将播放头前移设定媒体秒数，跨曲时被跳过的曲目移至队尾且不写入历史记录，随后直接以缓存流播放。该模式将跳过相应队列内容。

队列变更时，已在播放的 HLS 窗口允许播放完毕，之后自动对齐至新队列，最多出现一次不连续。

缓存流已启用且可用时，队列页显示服务端计算出的缓存位置，即当前正在播放的曲目与曲内时间，以及相对实时播放头落后的媒体秒数。该位置按媒体时间轴计算，暂停时保持不变；跨曲时随实时播放头进入下一首而平滑前移。缓存未就绪时显示准备倒计时。

在线续期接口按客户端 IP 限流；收听令牌表有容量上限，满后返回 429；在线表按标签页 TTL 清理，清理扫描最多每 5 秒一次。开启收听密码时，当前曲目与历史接口和音频流使用同一套令牌校验。

### 6.5 分片分发

分片为静态文件，直接由 net/http 提供，支持 Range。清单中的 `EXT-X-MAP` 与分片地址附带 `?v=<audio_version>`，重转码时 `audio_version` 自增，旧地址返回 404，避免浏览器继续命中旧分片。分片响应设置 `Cache-Control: private, max-age=31536000, immutable`，只允许浏览器私有缓存，不允许共享缓存绕过收听密码。分片文件名序号接受 5 至 7 位，覆盖超长单曲。

## 7 接口

管理接口统一前缀 `/api/admin`，需会话。播放接口公开，播放页密码开启时需播放凭证。所有 5xx 响应在 `error.detail` 附带原始 `err.Error()`；前端遇到未覆盖的错误直接展示原始文本，已覆盖的错误也可在弹窗中查看原始报错。

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | /api/admin/setup | 首次设置管理员、时区、存储与原始文件保存方式，一次事务写入 |
| GET | /api/setup/env | 初始化阶段检测 ffmpeg 与 ffprobe，可传绝对路径 |
| POST | /api/setup/storage/test | 初始化阶段测试远端存储连接，限流 |
| POST | /api/admin/login | 登录，下发会话 cookie |
| POST | /api/admin/logout | 登出 |
| GET | /api/admin/session | 当前会话与在线听众 |
| GET/POST | /api/admin/dirs | 目录列表与新建；新建必须提供已存在的上级目录，不能创建根级目录 |
| PATCH/DELETE | /api/admin/dirs/{id} | 重命名与移动，或按 mode=delete/merge 递归删除目录；默认目录拒绝重命名、移动与删除，返回 409；移入根目录返回 400 |
| POST | /api/admin/dirs/batch-move | 批量移动目录，按最上层选中目录去重，先统一校验父目录、成环、系统目录与重名，再返回逐项结果 |
| POST | /api/admin/dirs/batch-delete | 批量删除目录，可带 mode 与 targetId |
| GET | /api/admin/tracks | 分页、按目录、全库搜索 |
| PATCH/DELETE | /api/admin/tracks/{id} | 改标题、删除（有引用时返回引用清单；远端失败返回 error.detail） |
| POST | /api/admin/tracks/batch-delete | 批量删除，未确认引用时返回 409 与引用清单 |
| POST | /api/admin/tracks/batch-move | 批量移动音频，保持 id 与引用 |
| POST | /api/admin/tracks/batch-copy | 批量复制音频，生成新 id 与目录 |
| POST | /api/admin/tracks/batch-retranscode | 按任务级比特率批量重新转码，返回 queued 与跳过的曲目 id 列表 |
| POST | /api/admin/tracks/{id}/retry-upload | 仅重试上传远端原始文件 |
| POST | /api/admin/import/{id}/retry-upload | 仅重试上传失败任务的远端原始文件 |
| GET/DELETE | /api/admin/tracks/{id}/original | 原始文件信息与移除 |
| POST | /api/admin/tracks/{id}/original/prepare | 上传待替换原始文件到 staging |
| POST | /api/admin/tracks/{id}/original/commit | 提交 staging 原始文件 |
| GET | /api/admin/tracks/{id}/original/metadata | 读取原始文件标题、艺人与专辑 |
| POST | /api/admin/import/scan | 选择目标目录并扫描收件目录转码 |
| GET | /api/admin/import/status | 任务进度与失败项 |
| GET | /api/admin/import/incoming | 收件目录中尚未生成任务的音频文件 |
| POST | /api/admin/import/incoming/delete | 多选删除收件目录文件，活跃任务返回 409 |
| POST | /api/admin/import/pause | 批量暂停，可选立即中断当前 ffmpeg |
| POST | /api/admin/import/resume | 批量恢复暂停任务 |
| POST | /api/admin/import/pause-all | 暂停全部可操作任务 |
| POST | /api/admin/import/resume-all | 恢复全部暂停任务 |
| POST | /api/admin/import/delete | 批量删除任务，mode=recycle/discard；回收目标已存在时返回 409 |
| POST | /api/admin/import/clear-finished | 清除已完成任务记录，不动音频 |
| POST | /api/admin/tracks/{id}/retranscode | 单曲重转，可带最终元数据与目标比特率；仍在缓存流窗口内时返回 409 `track_in_cache_window` |
| POST | /api/admin/dirs/{id}/retranscode | 目录批量重转，返回 queued 与 skipped 数量 |
| POST | /api/admin/upload | 浏览器上传到收件目录 |
| POST | /api/admin/upload/session | 创建或复用分片上传会话，可按指纹续传 |
| GET/DELETE | /api/admin/upload/session/{id} | 查询已收分片或删除会话 |
| PUT | /api/admin/upload/session/{id}/chunk?index=N | 上传单个分片，顺序不限，重复分片幂等 |
| POST | /api/admin/upload/session/{id}/complete | 校验完整性并移入收件目录，返回 SHA-256 |
| GET/POST | /api/admin/storages | 存储列表与新增，密钥字段返回时脱敏 |
| PATCH/DELETE | /api/admin/storages/{id} | 编辑或删除存储，id 不可改；默认删除在仍有引用时返回 409。DELETE 支持 mode=purge 清空该存储原始文件后删除，或 mode=migrate&target={id} 迁移完成后自动删除，迁移目标可为本机；改类型同样受限 |
| GET | /api/admin/storages/{id}/sources | 列出该存储当前保存的原始文件及对应曲目 |
| POST | /api/admin/storages/{id}/test | 测试远端连通性，8 秒超时，同一存储并发请求返回 429 |
| POST | /api/admin/storages/test-draft | 测试未保存的存储表单，空密钥按同 id 已保存配置回填 |
| POST | /api/admin/originals/move | 把选中的原始文件迁移到目标存储，body 传 trackIds 与 targetStorage，目标可为本机 |
| POST | /api/admin/originals/remove | 删除选中曲目的原始文件，返回删除数量与警告 |
| GET | /api/admin/transfers | 读取全部传输任务的计数（等待、进行、失败、完成）、暂停状态与明细，包含源存储与目标存储 |
| POST | /api/admin/transfers/pause | 暂停传输队列，运行中任务退回待处理 |
| POST | /api/admin/transfers/resume | 恢复传输队列 |
| POST | /api/admin/transfers/remove | 按 id 批量移除传输条目，运行中任务会先中断 |
| POST | /api/admin/transfers/retry | 重试全部失败传输 |
| POST | /api/admin/transfers/clear-failed | 清除全部失败传输记录 |
| POST | /api/admin/transfers/clear-done | 清除全部已完成传输记录，不改变曲目的远端状态 |
| GET | /api/admin/storage-cleanup | 列出远端删除失败的待清理记录 |
| POST | /api/admin/storage-cleanup/retry | 批量重试，body 传 ids，空数组表示全部；返回成功与失败数量 |
| POST | /api/admin/storage-cleanup/remove | 批量移除待清理记录，body 传 ids |
| POST | /api/admin/storage-cleanup/{id}/retry | 重试删除远端对象，成功则移除记录 |
| DELETE | /api/admin/storage-cleanup/{id} | 强制移除待清理记录，需用户确认远端对象已不存在 |
| GET | /api/admin/storages/{id}/list | 列出远端原始文件 |
| POST | /api/admin/assets/{kind} | 上传字体或背景，kind 为 font、bg-dark、bg-light |
| GET | /media/{kind}/{name} | 同源分发上传素材 |
| GET/POST | /api/admin/playlists | 列表与新建 |
| PATCH/DELETE | /api/admin/playlists/{id} | 重命名、删除，PATCH 可同时设置 showArtist 与 showAlbum |
| GET/POST | /api/admin/playlists/{id}/items | 条目与追加，追加支持 skipDuplicates |
| PATCH/DELETE | /api/admin/playlists/{id}/items/{itemId} | 改别名、移除、排序 |
| POST | /api/admin/playlists/{id}/items/remove | 批量移除条目 |
| POST | /api/admin/playlists/{id}/items/copy | 批量复制或移动到另一播放列表，支持 skipDuplicates |
| GET | /api/admin/queue | 当前队列与播放头 |
| POST | /api/admin/queue/append | 追加音频或播放列表 |
| POST | /api/admin/queue/shuffle | 打乱剩余队列 |
| PATCH | /api/admin/queue | 整体重排或移除待播项 |
| POST | /api/admin/queue/play | 开始或继续播放 |
| POST | /api/admin/queue/stop | 停止，当前曲目回到队尾；确实中断当前曲目时推进停止序号 |
| POST | /api/admin/queue/reset-shuffle | 仅重置打乱进度，不改变队列顺序与播放状态 |
| POST | /api/admin/queue/clear | 清空队列，需二次确认 |
| GET | /api/admin/listeners | 在线听众列表 |
| POST | /api/admin/listeners/{id}/disconnect | 断开在线标签页并吊销该标签页共享的收听令牌，同浏览器其它标签页随之失效 |
| POST | /api/admin/import/{id}/retry | 重试失败任务 |
| DELETE | /api/admin/import/{id} | 删除任务记录 |
| POST | /api/admin/account | 修改管理员用户名与密码，需当前密码 |
| POST | /api/admin/factory-reset | 完全恢复出厂，需密码与 RESET 确认 |
| POST/DELETE | /api/admin/play-password | 设置或清除收听密码 |
| GET | /api/admin/settings | 读取设置 |
| PATCH | /api/admin/settings | 修改设置 |
| GET | /api/bootstrap | 初始化状态、会话与公开设置 |
| GET | /api/now | 当前曲目（标题、艺人）与播放控制状态；开启收听密码时要求收听令牌 |
| POST | /api/listen/ping | 按 cookie 哈希与标签页 id 注册或续期在线，返回当前曲目、缓存状态与播放控制状态 |
| GET | /api/listen/events | SSE 停止事件推送，鉴权与收听接口一致；事件带 bootId 与 stopSeq，约 15 秒发注释心跳 |
| POST | /api/listen/leave | 立即移除当前播放标签页，不撤销同浏览器其他标签页 |
| GET | /api/history | 最近历史；开启收听密码时要求收听令牌 |
| POST | /api/listen/auth | 播放页密码校验 |
| GET | /api/stream/{mode}.m3u8 | 实时流或缓存流播放列表；缓存流支持 `fromSeq` 续播，未就绪返回 409，无当前曲目返回 404，续播历史不足返回 410 |
| GET | /api/segment/{trackId}/{name} | 分片文件 |

播放列表追加与复制移动接口接受 `skipDuplicates`，缺省为真。开启时目标列表已有的曲目跳过；关闭时按请求真实插入重复行。例如目标已有 bcde，从来源移入 adef，开启跳过得到 bcdeaf 六首，关闭得到 bcdeadef 八首。移动在两种情况下都会删除来源条目并重排。

删除目录的接口在事务内把活跃任务置为失败并写入提示，再把子树内所有任务的 `dir_id` 置空。迁移中的 `ON DELETE SET NULL` 作为第二道防线，避免外键错误中断目录删除。

## 8 前端

两个页面，同一套静态资源，无前端构建步骤。生产前端位于 `web/` 并由 `go:embed` 打包进二进制；纯静态交互原型保留在 `prototype/` 供视觉对照。前端 CSS 不使用任何渐变色。

### 8.1 播放页

- 全屏背景为动漫天空插画，界面叠加半透明遮罩，WebP 约 84KB。深浅两套主题各有一个播放页背景槽位，可上传或填写 URL。
- 顶部按设置显示曲目与作曲家：默认两行，也可切换为「作曲家 - 标题」「标题 - 作曲家」或「仅标题」。只要存在当前曲目，暂停时仍显示曲目信息。缓存流模式且缓存位置可用时，顶部显示缓存目标曲目，而不是超前于实际声音的实时播放头。切换实时流与缓存流后，顶部曲目与 Media Session 元数据立即按新模式更新，只替换页头，不重建播放区或刷新页面；轮询发现模式变化时同样补齐。
- 右上角小地球 SVG 加粗显示在线人数，点击后仅显示提示。
- 正中为裸 SVG 播放按钮，无圆形外框，桌面约 192px，移动端约 132px。播放中变为暂停图标。
- 页面 15 秒无交互后，中央按钮淡出，左上品牌、顶部曲目与右上在线入口缩小并降低透明度，底栏进入弱化的隐藏状态。累计指针移动达到设定阈值后恢复，默认 500px，也响应任意按键、点击或触摸；阈值可在外观页调整。首次操作仅唤醒页面，不触发其下方控件。
- 底部悬浮栏默认提供播放历史、播放设置、页面信息，管理入口可由外观页或账号页关闭。隐藏状态以底边为基准缩小并下移，活跃状态回到原位。两种状态的背景不透明度、整体不透明度与尺寸均可在外观页调整，并提供双场景预览。
- 页面信息以小问号弹窗展示，内容为 Markdown，可在管理页设置中编辑。
- 不显示进度条、剩余时间、未来列表。
- 播放页密码开启时，点击开始播放将弹出密码框，验证成功后下发长期 cookie。
- 播放页与管理页完全分离：离开播放路由时销毁 HLS 与音频元素、停止空闲计时器并发送在线离开；进入播放页时重新创建音频元素，但不自动播放。播放模式写入 `localStorage['tmr.player.mode']`，下次打开仍使用上次选择的实时流或缓存流。播放页与管理页之间使用整页跳转，管理页内部继续 SPA，页面切换不再播放跨区过渡动画。
- 同一浏览器会话只允许一个播放页实际出声。开始播放前先通过 Web Locks 获取独占播放所有权，并写入含标签页 id、播放模式与时间的本地记录；不支持 Web Locks 时退回带心跳与 TTL 的记录及存储事件。锁被其他标签页持有时弹出确认框，取消则本页不播放，确认后定向通知被踢标签页；被踢页立即递增启动序号、销毁 HLS 与音频、停止预取并轻提示，不弹确认框也不自动恢复。暂停、停止、离开页面、隐藏卸载时释放所有权，暂停页不占锁，另一标签页可直接开始播放。任一方选择缓存流发生冲突，或任一方切换实时流与缓存流时，立即停止预取并清空共享 `tmr-cache` 与内存清单状态，广播清理令牌；预取写入前后核对清理令牌与代次，避免旧请求写回。
- 当前播放曲目写入浏览器 Media Session，标题、作曲家与专辑显示在安卓锁屏通知和 Windows SMTC，外观页设置的全局专辑图片作为 artwork 一并写入。锁屏播放与暂停按钮映射到当前播放器，不注册上一首、下一首与进度跳转。页面隐藏时不暂停、不销毁，轮询降为约 15 秒一次，在线状态 90 秒后过期；恢复可见时立即补一次 ping 并刷新元数据。
- 缓存流播放时，顶部信息下方显示连接状态条。断线且缓冲尚有余量时提示「与服务端连接中断，正在播放缓存流预载内容，当前音频元数据可能存在延迟；若在 x 秒前未恢复连接，音频流将会中断。」，开启本地缓存时改为显示本地剩余可播时长；缓冲耗尽时提示流已中断，网络恢复后自动续播。页面进入空闲状态时状态条降低透明度。
- 播放设置默认启用本地缓存，提供“禁用本地缓存”开关与 30 至 60 秒的内存窗口滑块；禁用后滑块隐藏，整个缓存窗口保留在内存。切换实时流与缓存流时弹窗保持打开并原地刷新。实时流标签页只显示模式切换、缓存流准备提示和本地缓存用量，缓存时长、开关、滑块、清空与说明均隐藏；缓存流标签页显示完整设置。暂停后若本浏览器没有其它播放页，显示 15 秒清空倒计时，到点清空；切换实时流、刷新最后一个播放页时立即清空，缓存流设置内另提供手动清空。存在其它播放页时，暂停只停止本页预取，不清空共享的本地内容。
- 底部悬浮栏增加音量入口与弹窗，默认 100%，范围为 0 至 200%，只影响当前标签页，不写入服务端设置或系统音量。使用 Web Audio 为音频元素建立 `MediaElementSource -> GainNode -> destination` 链路，音频元素自身音量固定为 1，重建音频元素时重新挂接同一标签页音量；首次超过 100% 提示一次数字增益约 6 dB 与削波风险，提供恢复默认按钮。浏览器不支持增益或创建失败时退回元素音量并限制为 0 至 100%，同时提示增益不可用。
- 播放页鉴权完成后建立 `/api/listen/events` SSE 连接，离开页面或销毁播放器时关闭；首次连接、重连或 bootId 变化只记录基线。收到更大的 stopSeq，或 ping 发现本页仍在播放但服务端当前曲目已为空时，立即取消在途加载与重连、销毁 HLS 与音频元素、停止缓存预取与计时器并清空状态，随后弹出播放已停止提示；实时流与缓存流共用该清理路径，暂停、自然切歌或未播放的标签页不弹窗。隐藏标签页恢复可见时立即 ping 对账。
- 开始播放时递增启动序号、取消清空计时并申请播放所有权，缓存流未就绪时直接提示，不发起 HLS 请求。流地址先发 HEAD：401 弹出密码框并释放所有权，404 标记在线、销毁播放器、清空当前状态并提示无当前曲目，409 与 410 在缓存模式下进入有限退避核对与重建，410 清空续播序号并一次性提示回退窗口，其余状态再 GET 一次并解析服务端错误，失败时回退到通用提示。销毁旧播放器后创建音频元素并标记加载中，再初始化 HLS；HLS 必须先 `attachMedia` 再 `loadSource`。缓存流自定义清单与分片加载器保留 HTTP 状态码与错误码，仅传输失败或离线事件回退本地内容并标记断网；清单刷新与重建统一携带 `fromSeq = 上次已播分片序号 + 1`，重建成功后从原位置继续。暂停、切换模式、停止与离开页面递增启动序号并清理加载态，异步回调与探测在 await 后核对序号、模式、路由与播放意图；HLS fatal 提示带上 HTTP 状态码，音频元素错误输出控制台详情，属于旧实例的回调直接忽略，避免离开播放页后误报。

### 8.2 管理页

- 首次访问为五步初始化：语言选择、环境检测、品牌与管理员（含服务端时区）、远端存储、原始文件保存。时区默认取浏览器时区，可选项来自浏览器支持的 IANA 列表。第 3 步只暂存表单，最后一步一次提交；存储步骤可添加多个远端并单个测试连接，也可返回上一步保留已填内容。顶部只显示「初始化」，不显示品牌。环境检测展示 ffmpeg 与 ffprobe 版本并允许指定绝对路径重测，最低 7.0。
- 地址使用 History API 直接路径，播放页为 `/`，管理页为 `/admin/<page>`，不带 hash。旧 `#/...` 地址载入后以 `replaceState` 替换为对应路径；站内链接、浏览器前进后退与深链接均由前端接管，服务端对 `/admin` 及其子路径回退到同一入口，`/play` 永久重定向到 `/`。
- 未完成初始化时，访问首页或播放页会跳转至 `/admin/setup`；初始化完成后访问设置路由会回到队列页。
- 左侧可调宽侧栏，顺序为队列、播放列表、资料库、导入、原始文件管理、设置，队列为默认页。播放列表的列表面板由页头最左侧一个独立 SVG 按钮显示或隐藏，与右侧页面操作分开，所有宽度都生效，状态写入 localStorage。资料库不再有目录树，因此没有面板显隐按钮；窄屏保持原有抽屉布局。
- 窄屏时侧栏变为覆盖式抽屉，点击导航后自动关闭。正文不再被管理页背景遮罩覆盖。
- 队列：当前曲目单独显示，不列入待播列表。队列页只提供停止播放，停止需二次确认，停止后当前曲目立即回到待播队列末尾；无当前曲目时提供开始播放入口。暂停与继续仅保留在播放页，是本地音频暂停，不调用服务端队列接口。待播列表支持拖拽、上下移动与移除。标题为「当前队列」。自动打乱卡片读取服务端计数，开启时显示将在播放多少曲目后打乱，关闭时显示已关闭。
- 队列页提供「设置」弹窗，包含播放页显示顺序、缓存时长、缓存可用方式、收听密码与自动打乱，与导入设置弹窗、设置页共用同一份服务端设置。缓存时长超过 300 秒时，保存前弹窗说明预取流量与内存代价，取消则恢复打开弹窗时的值；扩展开关控制滑块上限为 600 或 3600 秒。缓存流可用时，队列页按服务端媒体时间轴显示缓存位置与落后秒数；延迟可用显示准备倒计时，立即可用开始播放时前移播放头并立即启用缓存流。自动打乱区域提供「增删队列时重置打乱进度」开关、自定义打乱间隔输入（0 表示跟随队列长度）与「重置打乱进度」按钮；重置调用独立接口，不关闭弹窗，不改变队列顺序，关闭自动打乱时自定义值保留但不生效。弹窗内修改不会自动保存，保存或明确放弃时才离开。
- 每个管理页页头分为通用工具与页面专属操作。通用工具含批量选择与刷新，页面专属操作按页面提供设置、新建、上传或清理。侧栏切换页面时按路由拉取所需数据，刷新按钮仅作兜底。
- 管理页轮询保留 listeners 请求用于更新在线人数，但不再整页重绘：同一管理壳只替换正文内容与导航高亮，侧栏、抽屉与滚动位置保留；队列页仅在队列结构、当前曲目、状态或打乱计数变化时更新，拖拽与弹窗打开时不覆盖输入，当前曲目播放中按本地进度推进并与服务端时间对齐；导入任务只按转码签名刷新，传输中心与设置页局部更新。侧栏切换页面时顶部显示细进度条并设置 `aria-busy`，旧路由响应不会关闭新加载态；登录提交禁用按钮并显示加载文案与转圈，失败后恢复。
- 长列表使用前端分页，页大小可选 10、20、50、100、200、不限，默认 20，按列表独立记忆。覆盖队列、播放列表条目、资料库、导入收件与任务、原始文件、传输中心、远端清理、历史与在线听众弹窗、曲目与播放列表选择弹窗；播放列表左侧栏不分页。资料库的文件夹行与上一级行不参与分页；资料库「不限」仍受 5000 首加载上限约束。批量选择在所有页面统一使用同一选择集合：点击行、行内复选框、Shift 连选与底栏全选、反选、清除结果一致，播放列表同时同步 Sortable 选中状态；资料库与原始文件表头以及播放列表条目、导入收件与任务、传输中心、远端清理的列表头在批量模式下显示全选复选框，只作用于当前页，全部选中才打勾，部分选中显示半选。所有批量移动按钮使用移入目录或列表的箭头图标。
- 播放列表页头最左侧为面板显隐按钮，使用侧栏轮廓图标，与右侧新建等操作分开。左侧播放列表直接显示全部条目，不参与前端分页；右侧条目继续使用独立分页，页大小与其他列表一致。播放列表行左侧显示 1 至 n 的序号。标题始终显示，「更多」只保留别名与移除。列表级「设置」控制作曲家与专辑是否单独换行显示。左侧列表条目提供主体选择按钮与更多按钮，更多按钮负责重命名与删除；右侧页头不再放重命名和删除。批量选择开启后，最左侧显示复选框，点击行任意位置选择单项，Shift 点击选中可见区间，选中多项后可整组拖拽排序；播放列表行选择只由拖拽组件切换一次，勾选、表头全选与 Shift 锚点保持同步；批量条提供移到另一播放列表、复制到另一播放列表与从当前列表移除。目标弹窗可当场新建列表，并提供跳过目标已有音频的开关。队列与播放列表的条目在触屏上需按住约 260ms 才开始拖动，鼠标仍可立即拖动。
- 资料库：多层目录，默认目录为系统目录，不允许重命名或删除，名称输入禁用，接口与界面双重拒绝。去掉左侧目录树，改为文件管理器式单一列表。面包屑与「上一级」行负责导航；子目录显示为文件夹行，点击进入，行右侧更多负责重命名、移动、新建子目录与删除。页头提供刷新、新建目录与上传到当前目录，当前目录也可从面包屑旁进入目录操作。
- 资料库音频行采用文件管理器式表格。标题始终显示，作曲家与专辑各自占一行，可在资料库设置中关闭；比特率、时长、原始文件存储与添加时间作为元数据列，可在资料库设置中分别隐藏，其中原始文件存储与添加时间默认关闭。表头支持点击切换升降序，比特率、时长与添加时间列可拖动右侧边界调整宽度，列宽保存在浏览器。排序下拉与计数固定在工具栏右侧。搜索框检索全库并显示目录路径。
- 资料库与队列的目录管理弹窗中，新建目录必须选择有效的上级目录，不提供根级选项；普通创建接口拒绝空父目录或不存在父目录，返回 `dir_parent_required` 或 `dir_parent_invalid`。移到根目录同样拒绝，已有根级目录仍可浏览、重命名与移出，目录弹窗只在编辑已有根级目录时提供保留顶层的根目录选项。批量移动在写入前校验全部目标、父子关系、系统目录与同名校验，校验失败不改动任何目录。默认目录作为系统根目录由初始化逻辑创建，不允许重命名、移动或删除。
- 音频支持批量选择，进入批量模式后行左侧显示复选框并禁用文本选择；批量条提供加入播放列表、加入队列、移动、复制、重新转码与移除音频。移动保持 id 与引用，复制生成新 id；移动与复制都通过目标目录弹窗选择。单曲与批量重新转码都弹窗选择目标比特率，只影响本次任务；仍在播放队列中的曲目会先提示并可从队列移除。转码任务运行期间，资料库与播放列表暂时置灰，完成后自动刷新解锁。单曲弹窗标题为「重新转码」，副标题说明原有分片完成后替换；元数据冲突时在正文先显示冲突说明与两套值对比。「更多」可修改元数据，并通过原始文件按钮管理原始文件。曲目行显示有效比特率，低比特率源按源值转码后显示源值。
- 删除音频时弹窗显示当前播放、待播队列与播放列表中的引用，可就地移除。批量删除前检查引用，确认后按每条曲目记录的原始文件存储删除远端对象，再以可回滚顺序删除文件与数据库记录；当前播放曲目被删时清空播放头并重载时间线。本地删除移动整个 `originals/<uuid>/` 目录；WebDAV 删除后清理空 collection。原始文件在本机时不访问任何远端。远端删除失败不阻塞本地删除，失败项写入待清理记录，弹窗列出具体存储、状态与截断的响应体，可重试或强制移除记录。
- 导入页分为收件目录与转码任务两个标签页，切换时淡入上移，轮询重绘不重复播放动画。「上传音频」与「开始转码」只出现在收件目录；页头提供刷新与转码设置弹窗。收件目录列出磁盘文件，可多选永久删除。转码任务按后台处理顺序显示，等待与暂停任务带队列序号；任务标签页只显示转码状态、进度、错误与重试转码，不显示远端上传状态或重试上传入口，远端上传失败在原始文件管理的传输中心处理。远端上传与重试的轮询不再驱动导入任务重绘。任务标签页提供全部暂停与全部恢复。网页上传逐个文件显示进度；文件数超过 100 个或总体积超过 325 MiB 时提示改用 FTP 或 SFTP。
- 原始文件与重转：资料库「更多」显示时长、HLS 总大小、原始文件大小、SHA-256 与存放存储。原始文件按钮在有文件时打开信息子弹窗，提供更换与移除；无文件时显示「添加原始文件」并直接进入补充流程。原始文件信息以叠加层显示在「更多操作」之上，关闭后回到原弹窗，输入不丢失；按 Esc 或点击遮罩只关闭最上层。带明确保存或应用按钮的草稿弹窗忽略遮罩点击，打开或压栈时记录表单控件与草稿基线，快照排除分页与选择辅助控件；点关闭、取消或按 Esc 时若已有改动，在其上叠加确认弹窗，提供继续编辑与放弃修改并退出，取消确认保留输入与焦点；保存成功后直接关闭当前层，不触发未保存提示，保存失败保持弹窗打开。实时生效或只读弹窗不锁定背景，关闭、Esc 或点击遮罩直接关闭，不触发未保存提示。确认框与编辑弹窗各层独立处理回调。更换时新校验值不同会二次确认；重新转码读取原始文件元数据与比特率，与当前值不同时并排展示两套值，可选用或手工修改。
- 队列、播放列表、资料库与导入四类列表使用紧凑行距，桌面行高约 49px，手机行高约 53px。批量栏在桌面单行，竖屏为双行：通用组与场景组分列，通用按钮在前。520px 以下通用组换行完整显示全选、反选、清除与取消，隐藏多余占位；场景组保持单行横向滚动并显示细滚动条，正文底部留白避让两行批量栏。
- 账号页的当前在线按在线时长从长到短排列，显示序号、设备、IP、流模式与进入时间。每个播放标签页独立计数，同一浏览器开 5 个播放标签页为 5 人；进入管理页或关闭标签页后立即离开。账号页另提供恢复初始状态，需当前密码与 RESET 文本。
- 管理入口关闭后，播放页底栏不再显示管理图标，仍可直接访问 `/admin`。该路径返回前端入口并按默认页进入队列，无需手工补 hash。
- 原始文件管理页分为文件列表、传输中心、远端清理与设置四个标签页。文件列表按存储筛选，支持标题、艺术家、原始文件名搜索，按标题、大小、目录与添加时间排序；名称列至少显示原始文件名，存放位置不再单列，改为可选的目录列，默认隐藏。行内显示原始文件大小与传输状态。名称列与各元数据列的显示开关集中在「原始文件管理」设置标签。单条与批量操作只提供迁移和删除，不提供播放、队列或转码。迁移目标可以是任意存储，包括本机；本机与远端使用同一队列与状态模型，传输成功后保留「已完成」记录与进度，可手动移除。传输中心统一显示来源、目标、类型、状态、进度与错误，工具栏提供暂停或恢复、批量选择与清除已完成，失败时提供重试与清除失败；进入批量选择后由底部批量条移除选中条目。远端清理按存储列出删除失败的对象，工具栏提供批量选择与重试全部，进入批量选择后可重试或移除选中记录。设置页保留默认存放策略与存储配置，存储行只保留测试连接、编辑与删除，不再提供单独的原始文件浏览入口。删除存储配置时，若仍有原始文件，弹窗提供「迁移后删除」与「删除原始文件后移除配置」两种选择，迁移目标同样可以是本机。存储 id 允许小写字母、数字与下划线，首字符必须为字母；编辑时 id 只读并以灰色显示。
- 设置页分为外观、转码、账号、关于四个子标签。播放相关设置移至队列页弹窗；原始文件存放位置只在原始文件管理页调整。账号标签提供管理员账号、服务端时区、在线听众与恢复初始状态；关于页显示仓库地址与技术栈，技术栈不列界面字体。
- 服务端时区保存在设置表，初始化账号步骤与设置页账号标签都可修改，初始化默认取浏览器时区。它用于日志时间、管理页时间与回收站目录名，通过进程内可热更新的位置对象生效，不修改系统时钟，也不依赖容器 `TZ`。时区数据库随二进制内置，极简宿主无需安装 zoneinfo。

### 8.3 外观与字体

- 主题支持深色、浅色、跟随系统。深色为基准，深浅两套分别保存主题色、播放页背景与管理页背景。
- 字体默认 `MiSans VF`，直连 `https://dist.csdetr.dpdns.org/MiSansVF.ttf`，约 20MB。该地址 GET 返回 `access-control-allow-origin: *` 并支持 Range。
- 字体支持 URL 直连、保存到服务端分发、本地上传与跟随系统。直连失败时回退系统字体并显示状态；镜像模式由 Go 同源分发。恢复默认需要二次确认。
- 界面文案抽离到语言包，默认简体中文，可在初始化第一步或外观设置切换为 English。服务端错误按稳定 code 在前端取英文文案，英文初始化生成英文默认关于页；技术 detail 保持原文。语言保存在服务端设置，刷新后继续生效。
- 页面切换与弹窗均带动画，外观设置可关闭，同时响应 `prefers-reduced-motion`。
- 底栏提供活跃状态与隐藏状态双场景预览。外观设置通过分段控件切换当前编辑的状态，每次显示该状态的背景不透明度、整体不透明度与尺寸三项参数。隐藏状态整体下移，以底边为缩放基准。
- 指针移动唤醒阈值在外观页调整，默认 500px，范围 100 到 2000px。
- 站点图标在外观页配置，提供 64、128、300 三档槽位，接受 PNG 或 ICO，不做自动裁剪与格式转换，只填一档也可生效。三个预览框固定为 48px 正方形，图片按原比例完整显示。上传文件存于 `/media/icon/` 并按内容版本长期缓存，前端按槽位写入带 `sizes` 的 `<link rel="icon">`；清除后恢复内置图标，`/favicon.ico` 返回 204 避免浏览器探测。
- 全局专辑图片在外观页配置，只接受 PNG 或 JPEG，宽高均不超过 1000，文件不超过 8MB。服务端读取图片头校验格式与尺寸后存入 `/media/artwork/`，设置保存图片地址；前端将其作为 Media Session artwork 的绝对地址，用于锁屏、通知栏与系统媒体控制。替换时生成新文件名，沿用长期不可变缓存。
- 弱文字在深浅主题与面板上不低于 4.5 对比度，自定义亮色主题色时按钮文字按亮度自动选择。

### 8.4 响应式与静态资源

- 竖屏下页头与操作栏按钮保持单行，超出宽度时横向滚动而不是换行或裁剪；播放列表、队列与资料库的操作组同样处理。待播、已播轮次、自动打乱与在线听众四张统计卡片固定为一行两张。导入页标签页不逐字换行。顶栏在线人数保持单行，品牌名在空间不足时省略。分页条在窄屏允许换行，保留上一页、下一页、范围与页大小选择。
- 原始文件列表工具栏在 521 至 1100px 固定为两行：存储筛选与搜索占第一行，排序、批量选择与计数在第二行右对齐并允许横向滚动。其他页面工具栏不受影响。
- 资料库与原始文件表格在 861 至 1100px 保持最小宽度 820px 并横向滚动；860px 及以下切换为卡片行，隐藏图标与目录列，名称、元数据与操作分列排布，表头不压缩。
- 静态资源在入口 HTML 注入基于内容摘要的 `?v=` 版本号，文本资源大于 1KB 时 gzip 压缩；带版本号的非 HTML 资源长期缓存，HTML 使用 ETag 与 `no-cache`。hls.js 不随首屏加载，开始播放时按需注入。

## 9 认证

- 管理员：首次访问引导设置。用户名 1 至 64 个字符，密码 8 至 256 个字符，使用 Argon2id 哈希。登录写入 `sessions` 表，下发 HttpOnly、SameSite=Lax 的 cookie，长期有效，可按设备断开连接。
- 播放页：可在管理页设置密码，长度 4 至 256 个字符，验证通过后下发长期 cookie。未设置密码时不校验。
- 服务仅使用 HTTP，cookie 不设置 Secure。公网部署需自行配置 TLS 反向代理。

## 10 远端存储

接口：

```go
type Client interface {
    Test(ctx context.Context) error
    Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error
    Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
    Stat(ctx context.Context, key string) (Object, error)
    List(ctx context.Context, prefix string) ([]Object, error)
    Delete(ctx context.Context, key string) error
}
```

- S3 兼容使用 minio-go，配置 region 填写 `auto` 即可适配 R2。界面提供 R2 选项，保存时与 S3 共用 `s3` 类型，仅端点与区域不同。端点只接受带 scheme 与主机名的 HTTP 或 HTTPS 地址，拒绝路径、查询参数与片段。
- WebDAV 使用标准库实现 PUT、GET、PROPFIND、DELETE；列目录按深度逐层递归，最多 32 层，兼容对象存储式与文件系统式服务。WebDAV URL 填根地址，Alist 一般为 `/dav/`。目录 PROPFIND 保留结尾斜杠，避免服务端 301 到 GET；对象 URL 以解码后的路径拼接，响应 href 只解码一次，避免空格或百分号被二次编码。PUT 前按需 MKCOL 并缓存已建目录；Stat 先 HEAD，服务端不支持 HEAD 时退回 PROPFIND；列目录采用流式解码，不设条目上限。删除对象后仅当父 collection 为空时尝试删除该 collection。测试连接会校验 PROPFIND 的 multistatus 是否包含 URL 指向的 collection，返回空列表、404，或探针 PUT 遇到 404、409 时按路径不存在处理，不再把不存在或不可写的目录当作连接成功。
- 存储改为列表配置，始终包含不可删除的本机存储。每项包含 id、显示名称、类型与连接配置。id 仅可使用小写字母、数字与下划线，首字符必须为小写字母，长度不超过 24，创建后不可修改；名称可留空，界面显示时回退至 id。
- 每个曲目的原始文件记录存放存储与对象键，可分别位于本机或任一无状态存储。删除被原始文件、待清理记录或未完成传输任务引用的存储会被拒绝，修改存储类型同样受限，需要先移除引用或迁移。
- 密钥存于 SQLite，数据库备份将包含明文密钥，文档需注明。TLS 使用系统根证书池，最低 TLS 1.2，不提供跳过校验的选项。配置为 HTTP 且带账号或密钥时，接口与界面给出明文传输警告。
- 原始文件传输统一进入 `original_transfers` 队列，每个曲目最多一条记录。队列在标准模式使用两个工作协程，低占用模式降为一个，按创建顺序领取任务；标准模式失败按指数退避与抖动重试，默认最多 5 次，4xx 等永久错误直接置为失败；逐条目导入使用固定 5 秒间隔、最多 5 次且总时长不超过 10 分钟的重试链。`attempts` 只在安排重试时递增，新建任务从 0 开始。任务类型为上传、迁移或用户发起的文件移动；移动支持本机到远端、远端到本机与远端到远端。上传采用稳定对象键，先 PUT 再查询大小，不一致时删除目标对象并报错，重复执行不会产生多份对象。远端到本机先下载并校验大小，再写入 `originals/<uuid>/` 并把曲目记录改为本机；远端源对象删除失败写入待清理记录。成功后任务保留为 `done`，清空进度以外的重试与错误字段，作为传输中心的完成记录，可手动移除。传输中心可暂停或恢复队列；暂停会取消运行中任务的上下文，任务回到 pending 且不计失败次数。按条目移除会先等待运行中任务停下，再删除任务并清空对应曲目的远端状态；已完成的记录被移除时只删历史，不改动曲目的远端同步状态。若存储配置正在迁移后删除，最后一条迁移完成时校验无剩余引用并移除配置。
- 上传成功后记录曲目的存放存储、对象键与远端同步标记，并删除本机副本。原始文件从旧远端换到新远端时，任务携带待清理的旧存储与对象键，新对象校验成功后再删除旧对象，旧对象清理失败写入待清理记录。
- 用户发起的文件移动统一进入 `original_transfers`，类型为 `move`，来源与目标可以是本机或远端。迁移与上传共用同一个队列，接口返回排队数量、跳过数量与跳过原因计数。原始文件管理页的传输中心统一显示全部任务的来源、目标、类型、状态、进度与错误，并提供开始/停止、批量移除、重试失败与清除失败记录入口。
- 删除音频时先停止并等待该曲目的运行中传输，重新读取曲目记录，收集远端对象与本地文件，把本地文件移入待清理目录，再在单个事务中删除曲目、传输任务并写入待清理记录；提交后才执行远端删除，避免不可逆分叉。远端删除使用 30 秒超时，失败项写入 `pending_remote_deletes`，保留曲目 id、标题、存储、对象键与原始错误。原始文件管理页的远端清理标签按存储分组列出待清理对象，支持单条与批量重试或移除；批量删除产生失败项时自动切换到该标签。重试成功移除记录，强制移除需二次确认，仅用于用户已确认远端对象不存在的情况。清理重试使用 2 分钟超时，存储配置缺失时返回明确错误，不阻塞其他记录。
- 测试连接统一 8 秒超时，WebDAV 与 S3 都在远端层套超时上下文，传输层另设连接、TLS 握手、响应头与空闲连接超时。测试会写入一个探针对象、两次读取其大小并删除，确认实际读写权限；探针失败时尽力清理。同一存储同一时间只允许一个测试请求，重复请求返回 429 `test_in_progress`。未保存的表单通过 `test-draft` 接口测试，空密钥或密码按同 id 的已保存配置回填。S3 在测试时先检查 Bucket 是否存在，Bucket 不存在返回明确错误；S3 没有目录概念，前缀缺失属于正常状态。WebDAV 路径不存在、认证失败与 S3 Bucket 不存在分别映射为中文提示，不再回落到播放页的通用加载错误。
- 转码后先入库再上传原始文件。上传失败保留本机原始文件与曲目，任务保持 `ready`，重试上传只重发原始文件，不重新转码；成功后清理本机副本。

## 11 构建与部署

Go 版本固定为 1.27.4。若系统未安装，可在 `go.mod` 写入 `toolchain go1.27.4`，构建时由 `GOTOOLCHAIN` 自动拉取对应工具链。

构建：

```
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tinymr ./cmd/tinymr
```

- 二进制定位自身所在目录时优先解析符号链接，默认数据目录为 `<二进制目录>/data`，默认配置为其中的 `config.json`。`-config`、`TINYMR_CONFIG` 可覆盖配置路径；配置中的相对 `data_dir` 与环境变量给出的相对路径以二进制目录为基准。配置优先级保持默认值 < JSON < 环境变量，配置不存在时自动生成。
- 命令行参数由二进制直接解析：`-config`、`-h`/`--help`/`help`、`--reset`、`--reset-access`、`-low-memory`、`-no-low-memory`、`-healthcheck`。帮助退出 0，未知参数与互斥的重置参数退出 2；`--reset` 与 `--reset-access` 调用 `maintenance.CheckStopped`，在服务运行或监听端口被占用时拒绝执行，服务停止后完成交互确认，不自动重启。模式冲突、非法环境变量与非交互环境内存不足未指定模式时退出 78。数据目录通过 `tinymr.lock` 实例锁避免同一目录被两个进程同时打开，第二个进程直接退出。`-healthcheck` 按配置监听地址访问 `/api/health` 并校验应用标识。
- `internal/maintenance` 提供恢复出厂、重置管理员与停止状态检测。网页恢复出厂与 CLI 共用同一套实现；CLI 的 reset-access 写入 `admin/admin123` 的 Argon2id 哈希，清除收听密码并删除全部管理会话，其他数据保留。
- 收到第一个终止信号后先取消绑定到 `http.Server.BaseContext` 的根上下文，中断在途请求，同时并行停止转码、传输、时间线与播放事件服务；HTTP `Shutdown` 与后台关停共享 15 秒预算，超时只记录警告并 `Close()`。第二个终止信号立即退出进程。关停超时不再作为致命错误退出，避免存储测试等慢请求拖住进程。
- `.build/` 加入 `.gitignore` 与 `.dockerignore`；不再提供 `start.sh` 与 `config.conf` 模板，本机配置由 `config.json` 与环境变量承担。

- 依赖锁定：`go.mod` 记录上表全部版本，`go.sum` 一并提交，构建可复现。
- Linux（Debian、Alpine）、Windows、macOS 交叉编译同一份代码。
- Linux 为完整支持目标。Docker 镜像发布 linux/amd64 与 linux/arm64；目前只有 linux/amd64 相关部分经过测试，arm64 镜像仅完成构建，未做运行验证，应用在 arm64 上会提示一次。Windows 与 macOS 保证可编译、核心流程可用，文档注明未完整测试。
- macOS 最低 13 Ventura，这是 Go 1.27 的要求。
- 默认监听 `0.0.0.0:6044`。
- `/admin` 与 `/admin/` 直接返回前端入口，前端按默认页进入 `/admin/queue`，保证关闭底栏管理入口后仍可进入管理页。
- 附 systemd 单元示例、Dockerfile 与 docker-compose.yml。运行镜像基于 Alpine 3.23，内装 ffmpeg，以 UID 10001 的非 root 用户运行，并提供 `tinymr -healthcheck` 健康检查。compose 为绑定 `./data`，默认以宿主 UID 与 GID 1000 运行，可通过环境变量覆盖；Docker 与 systemd 显式传入绝对数据目录与配置路径，容器内仍使用 `/data` 与 `/data/config.json`。镜像构建注入与 Release 相同的版本号。
- GitHub Release 为各平台预编译 zip：Linux、macOS、Windows 各含 amd64 与 arm64，共 6 个资产，文件名为 `tinymr-v<版本>-<os>-<arch>.zip`。zip 内放单个可执行文件与 `LICENSE`，Unix 统一命名 `tinymr`，Windows 命名为 `tinymr.exe`。workflow 使用 `CGO_ENABLED=0`、`-trimpath -ldflags="-s -w"` 交叉构建并注入版本号，移除旧源码运行时 zip；tag 推送同时更新双架构镜像、创建或更新 Release 并覆盖同名平台资产，Release 正文取自附注 tag 注释；手动触发 workflow 只更新镜像，同样构建 amd64 与 arm64。
- ffmpeg 最低 7.0，实际使用发行版自带版本，不锁定具体小版本。

内存预算（512MB 机器）：

| 项 | 占用 |
|---|---|
| Go 服务（Go 1.27，含 SQLite） | 实测 RSS 14.5MB |
| ffmpeg 导入峰值 | 约 58MB，同时最多 1 个 |
| 文件页缓存 | 内核按需回收 |

## 12 已知风险

1. 实时清单以当前分片起至少 3 段为窗口，hls.js 1.7.4 在 Chrome 154 中可正常加入与跨曲续播；极端网络下 live edge 回追策略仍取决于客户端。
2. 导入统一转为 48kHz 双声道，并在曲目边界写入 `EXT-X-DISCONTINUITY` 与独立 MAP；44.1kHz 与 48kHz 源混合队列已实测。
3. 缓存流清单从服务端媒体时间轴目标列到实时边缘，长度随缓存时长增长；实际听到的位置受 4 秒分片边界影响，允许不超过一个分片的误差。客户端预取整窗后，断网可继续播放已缓冲内容；本地缓存开启时可用 IndexedDB 延长离线时长，容量与写入速度受浏览器配额和移动端限制影响。
4. 假 WebDAV 服务已覆盖 PUT、GET、HEAD、PROPFIND、DELETE；真实 R2、MinIO、WebDAV 的连接与错误码需用户环境验证。
5. 数据库备份含明文远端密钥。
6. 前端按状态码与错误 code 处理，不依赖 Go 错误字符串。
7. 服务重启后 HLS 序号从数据库续接，跨重启仍打开的页面可能报错，需刷新页面。
8. 服务重启时只能恢复当前曲目的时间轴行；更早历史不足时缓存会重新等待，属于可接受降级。删除缓存窗口内旧曲目会使缓存降级或缩短。
9. 目录批量操作接口逐个执行，不是全局事务；已做前置校验并返回逐项结果，失败项不影响已成功项。资料库界面已移除目录批量入口，目录更多操作逐条执行。
10. 缓存流预取整窗会在进入时产生一次下行突发。128kbps 下 600 秒约 10MB，320kbps 下 1800 秒约 75MB、3600 秒约 150MB。内存缓冲固定为 30 至 60 秒，不随时长增长；开启本地缓存后受 IndexedDB 配额约束，配额不足时自动降级。低内存移动设备仍可能触发 MSE 配额错误或标签页回收。
11. 安卓后台播放取决于浏览器媒体策略。项目已提供 Media Session、完整缓存预取与后台心跳，真机后台时长与锁屏元数据仍需在目标设备验证。
12. 页面隐藏时浏览器会节流定时器，在线人数可能短暂下降；90 秒的在线状态保留时间用于缓解该现象，不代表播放中断。
13. 播放页增益依赖 Web Audio，不支持或创建失败时只能调整到 100%；Safari、iOS 后台播放与真实扬声器音量需在用户设备验证。SSE 停止推送在代理后需保留流式响应，前端仍以 ping 对账兜底；Windows 与 macOS 实机仅完成交叉构建验证。

## 13 实测结论

测试环境为 linux/amd64，最终版本使用 Go 1.27.4 与 ffmpeg 7.1.5。关键结果：

- 完整服务空闲 RSS 约 25MB，Go 1.27 最小 HTTP 与 SQLite 服务 RSS 14.5MB；重编码峰值约 58MB，导入并发固定为 1。
- 完整二进制裁剪后约 14.6MB。
- 10 分钟 128k 音频的 fMP4 分片为 9.4MB，mpegts 为 11MB，前者节省约 17% 磁盘空间。
- 以上数据支持 512MB 内存目标。完整测量环境与逐项数字保存在项目内部记录。

## 14 恢复出厂

账号页的恢复初始状态等价于回到首次初始化，会删除管理员、会话、设置、存储配置与全部内容。请求需当前密码与 `RESET` 文本，可选是否清理本机与远端原始文件。

执行顺序固定，前置步骤失败时不改动数据库：

1. 校验密码与确认文本。
2. 停止时间线、转码与传输队列，取消运行中的 ffmpeg 与远端传输。
3. 需要清理远端时，先逐个存储列出 `originals/` 前缀并快照对象清单；列表失败的存储记入警告，继续处理其他存储。
4. 把 `library`、`incoming`、`assets`、`tmp` 移入 `.reset-trash-<id>`，按选项一并移走 `originals`。
5. 单事务清空播放列表、队列、历史、任务、staging、传输任务、上传会话、待清理记录、音频、目录、会话、播放头与设置，再插入空播放头。事务失败时把第 4 步移走的文件移回原处。
6. 按第 3 步快照逐个删除远端对象，失败项计入警告与计数，不恢复本地数据；快照为空时表示未选择清理远端。
7. 删除待清理目录并重建空数据目录，按原状态重启服务。
8. 清除管理 cookie，前端清除本地缓存并进入初始化。

未选择清理远端时，存储配置仍会被删除，远端原始文件将成为孤儿，界面会明确警告。远端删除失败不中止恢复出厂，本地与数据库已清空，遗留对象需手工清理。设置页的待清理记录随数据库一起清空，不会保留恢复出厂前的删除失败项。

服务停止后也可执行 `./tinymr --reset`，走同一套清理实现，本机原始文件默认清理，远端清理交互选择。`./tinymr --reset-access` 只重置管理员凭据，清除收听密码并删除会话，不修改其他数据。两项操作都需通过 `maintenance.CheckStopped` 检查，已有监听时拒绝执行。

## 15 低占用模式

低占用模式由启动期判定，不写入配置或数据库。优先级为命令行 `-low-memory` / `-no-low-memory`、环境变量 `TINYMR_LOW_MEMORY`、内存探测。探测取 `/proc/self/cgroup` 所指 cgroup 及其各级父目录、cgroup v2/v1 根文件与 `/proc/meminfo` 的有效值中的最小值；小于 128MiB 且输入为终端时询问，非终端且未显式指定时退出 78。维护命令绕过该拒绝逻辑。

`internal/lowmem` 只承担与业务无关的启动逻辑：`mode.go` 负责探测、判定与 `debug.SetMemoryLimit`，`gate.go` 提供容量为 1 的共享资源闸门。闸门只包住 ffprobe、ffmpeg 与传输 worker 的实际上传段；逐条目导入等待传输结果时不持有闸门，避免死锁。转码服务在每个任务结束后按开关调用 `debug.FreeOSMemory`，ffmpeg 追加 `-threads 1`；传输队列低占用时降为 1 个 worker，S3 使用 8MiB 分片与单线程；SQLite 使用小缓存、关闭 mmap、临时表落盘并限制为 2 个连接。

低占用六项开关全部强制开启：逐条目导入、弱密码哈希、限制 Go 内存、ffmpeg 单线程、串行上传与 SQLite 紧凑配置。标准模式可在设置页单独开启并持久化，其中弱哈希重启生效。低占用模式返回的设置值按全开处理，PATCH 不覆盖数据库中的标准模式偏好。密码哈希参数由 `auth.Params` 描述，默认 `m=64MiB,t=2,p=2`，弱参数 `m=16MiB,t=3,p=1`；验证时从哈希串解析参数，新旧哈希可共存。启动时审计管理员与收听密码哈希：若管理员旧哈希超出当前预算，交互式选择重设登录信息或关闭弱哈希，非交互退出 78；超预算的收听密码在低占用模式下自动关闭。

浏览器上传采用 `MultipartReader` 流式落盘，素材与待替换原始文件同样不整包读入内存。前端以 8MiB 为阈值，大文件按 4MiB 分片，按 1MiB 增量计算 SHA-256，并以 `name:size:lastModified:SHA-256` 指纹在 localStorage 保存会话；关闭上传窗口视为取消，会中止请求并删除服务端会话与本地续传记录。服务端以 `upload_sessions` 表与 `tmp/upload-sessions/<id>.part` 稀疏文件保存进度，分片写入用会话锁串行化，位图保证重复分片幂等，活动会话指纹由部分唯一索引约束。会话 TTL 30 分钟滑动，配额 4GiB，并发上限标准 4、低占用 1；完成时校验分片齐全、文件大小与可选 SHA-256，再原子移入收件目录，重复完成返回既有结果。
