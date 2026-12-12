# MusicBot-Go MCP

多平台音乐解析的 **MCP（Model Context Protocol）服务端**。给它一个链接、一个分享短链、一个平台 ID 或一句搜索词，它就能返回曲目信息、直链、歌词，或者把整首歌下载到磁盘——覆盖网易云、QQ 音乐、酷狗、酷我、汽水、咪咕、千千、5sing、Jamendo、JOOX、哔哩哔哩、Apple Music、YouTube Music、Spotify、抖音原声等 15+ 平台。

本项目 fork 自 [liuran001/MusicBot-Go](https://github.com/liuran001/MusicBot-Go)，保留了全部平台适配器、音质匹配、防试听校验、下载落盘与 ID3 写入能力，**移除了 Telegram 传输层**，把原来 `/music`、`/search`、`/lyric` 这些聊天命令改写成 MCP tools。

## 平台支持

| 平台 | 下载 | 搜索 | 歌词 | Hi-Res / 无损 | 识曲 | 说明 |
|:---|:---:|:---:|:---:|:---:|:---:|:---|
| **网易云音乐** | ✓ | ✓ | ✓ | ✓ | ✓ | 支持 VIP 无损、听歌识曲 |
| **QQ 音乐** | ✓ | ✓ | ✓ | ✓ | — | 支持 Cookie 鉴权及 Hi-Res 解析 |
| **酷狗音乐** | ✓ | ✓ | ✓ | ✓ | — | 支持移动端备用无会话降级与扫码登录 |
| **酷我音乐** | ✓ | ✓ | ✓ | ✓ | — | 自动支持移动端无损备用入口 |
| **汽水音乐** | ✓ | ✓ | ✓ | ✓ | — | 支持匿名访问与完整解析 |
| **咪咕音乐** | ✓ | ✓ | ✓ | 依音源 | — | 移植自 music-lib，增加 PC v2/H5 备用入口 |
| **千千音乐** | ✓ | ✓ | ✓ | 依音源 | — | 移植自 music-lib |
| **5sing 原创** | ✓ | ✓ | ✓ | — | — | 移植自 music-lib |
| **Jamendo** | ✓ | ✓ | — | 依音源 | — | 移植自 music-lib（上游无独立歌词） |
| **JOOX** | 受限 | ✓ | ✓ | — | — | 仅在官方页面提供完整音频时允许下载，杜绝片段 |
| **哔哩哔哩** | ✓ | ✓ | ✓ | ✓ | — | 提取 Dash 流的 FLAC / Dolby 优质音轨 |
| **Apple Music** | ✓ | ✓ | ✓ | ✓ | — | AAC 256k 开箱即用；Hi-Res/Atmos 需搭配解密服务 |
| **YouTube Music** | ✓ | ✓ | ✓ | — | — | 支持匿名解析；配置 Cookie 可解锁 256k 并降低风控 |
| **Spotify** | ✓ | ✓ | ✓ | — | — | 需配置 `sp_dc` 与 Widevine L3 设备文件（`.wvd`） |
| **抖音原声** | ✓ | — | — | — | — | 支持原声与分享短链，提供 128k MP3（过滤片段） |

所有平台都内置**试听拦截**：下载完成后用 `ffprobe` 逐包累加真实音频时长，与目录声明时长比对，短于预期或超过容差的文件会被删除并向调用方报错，绝不会把 30 秒试听片段当成歌曲交出去。

## MCP 工具

| 工具 | 作用 |
|:---|:---|
| `list_platforms` | 列出已启用的平台及其能力（下载/搜索/歌词/识曲、Hi-Res、Atmos）与默认平台 |
| `platform_status` | 各平台登录/凭证健康度、账号身份、过期时间、自动续期状态 |
| `search_music` | 关键词搜索，返回曲目列表（标题、艺人、专辑、时长、封面） |
| `get_track` | 把一个或多个链接/短链/裸 ID 解析成完整曲目元数据，不下载（多输入上限 50） |
| `get_artist` | 解析艺人页，返回名称、头像、主页链接与作品数 |
| `get_download_info` | 返回一条或多条直链、格式、码率、体积、需要的请求头——不落盘，适合自己流式取用（多输入上限 32） |
| `download_music` | 解析 → 下载最优可用音质 → 校验完整性 → 写标签与封面（能取到歌词的平台一并内嵌歌词），返回绝对路径；输出目录由**必填**的 `output_dir` 指定 |
| `get_lyrics` | 取一个或多个曲目的歌词，按 15 种格式渲染后**写成文件**（`output_dir` 必填），只回路径与元数据；多输入上限 32。格式：`lrc`/`spl`/`ass`/`yrc`/`qrc`/`krc`/`lys`/`elrc`/`lqe`/`ttml`/`amjson`/`srt`/`txt`/`trans`/`roma`，外加 `raw` |
| `get_playlist` | 解析专辑/歌单链接，列出其中曲目（支持条数上限） |
| `list_episodes` | 列出多 P 资源的可选分集（B 站 P1/P2…），拿到 `track_id` 后可直接下载指定分集 |
| `get_settings` | 读当前运行时设置、配置重载次数，以及哪些项需要重启 |
| `update_settings` | 改运行时设置，**下一次调用立即生效**，可选写回 `config.ini` |
| `recognize_audio` | 读取本机音频文件做听歌识曲（netease 提供纯 Go 的 wazero + wasm 指纹实现） |
| `batch_lyrics` | 一个歌单（`source`）或一串曲目（`inputs`）→ 逐条取词、按模板落成 `<output_dir>/<filename>.<ext>`，逐条写 manifest |
| `batch_download` | 同上，但逐首解析、下载、校验、打标签；服务端限并发，长任务返回 `job_id` |
| `batch_status` | 按 `job_id` 查进度、最近条目、失败项与 manifest，可等待、可取消 |

输入解析顺序：**先跟随短链**（`v.douyin.com`、`b23.tv`、`bili2233.cn` 等按平台自己声明的 `ShortLinkHosts`），再按平台 URL 规则匹配，然后当作裸 ID，最后才降级为搜索；不指定平台时先让所有平台认领 URL，再尝试平台自有文本匹配（分享口令），最后按默认平台→回退平台搜索。`resolved_by` 字段会告诉你这次到底是 `url`、`text`、`id` 还是 `search`，避免把搜索猜测当成精确命中。

音质按 `standard → high → lossless → hires` 逐级尝试，`atmos` 单独起始。某档位不支持（`ErrUnsupported`）或拿到的不是完整音频时自动降级，全部失败才报错，并在结果的 `warnings` 里列出降级过程。

平台若声明了 `SerialDownloadGate`（Apple Music 的 FairPlay wrapper 就是），同一平台的下载会被串行化——这类平台共用一条解密通道，并发下载会互相污染音频。

### 歌词格式

`get_lyrics` 的 `format` 字段接受下面 15 种格式（外加 `raw`）。不带单词时间轴的格式在平台只给了普通 LRC 时会自动降级成逐行输出，不会报错。

| 格式 | 说明 |
|:---|:---|
| `lrc` | 逐行时间轴，最通用；默认不合并翻译 |
| `spl` | **Salt Player Lyrics**，逐词 `<mm:ss.cc>` 标记；**默认合并翻译轨** |
| `ass` | ASS 字幕，带卡拉 OK 逐字效果；默认合并翻译 |
| `yrc` | 网易云逐词歌词 |
| `qrc` | QQ 音乐逐词歌词（加密格式，会解密后重新编码） |
| `krc` | 酷狗逐词歌词（二进制，返回的是可直接落盘的字节） |
| `lys` | 逐词文档格式，带 iTunes metadata |
| `elrc` | 增强 LRC，逐词 tag 内嵌在行内 |
| `lqe` | 歌词增强格式；默认合并翻译 |
| `ttml` | Apple Music 时间轴字幕 |
| `amjson` | Apple Music 歌词 JSON |
| `srt` | 字幕文件 |
| `txt` | 纯文本，去掉所有时间轴 |
| `trans` | 只输出翻译轨 |
| `roma` | 只输出罗马音轨 |
| `raw` | 平台原始 LRC，**永远不合并** |

`include_translation` 是**三态**的：不传时按格式自身的默认走（`spl`/`ass`/`ttml`/`lqe`/`amjson` 合并翻译，其余不合并），显式传 `true`/`false` 才会强制覆盖。返回结果里的 `extension` 字段对应真实扩展名（`spl` 就是 `.spl`，不是 `.lrc`）。

想在服务端固定「翻译行 / 罗马音」的默认开关，配 `DefaultLyricIncludeTranslation` 和 `DefaultLyricIncludeRoma`（取值 `auto` / `on` / `off`，默认 `auto`）。`auto` 表示沿用各格式自己的行为；`on`/`off` 会作用到所有**没有显式传参**的调用，调用方传了参数仍然以调用方为准。这对应旧 Bot 里按用户保存的「翻译:开/关、罗马音:开/关」设置，只是从按人改成了按服务。

`has_translation` / `has_roma` 回答的是「**能不能真的渲染出一份侧轨文档**」，而不是「平台原始字段是否非空」——有些平台会把「暂无翻译」这类没有时间轴的文本塞进翻译轨，`trans` 会渲染为空，此时字段就是 `false`。

有些平台（酷我、酷狗的部分曲目）只返回**没有时间轴的纯文本歌词**，这时 `spl`/`ass`/`srt`/`yrc` 这些依赖时间轴的格式会渲染为空并报错，错误信息会明确提示改用 `txt` / `raw` / `lrc`。

## 批量输入与歌词落盘

`get_track` / `get_download_info` / `get_lyrics` 的 `input` 都接受**多个曲目**：用换行、分号或逗号分隔（全角的 `；` `，` 也行），单次上限分别是 **50 / 32 / 32**。任何一条解析失败都只记在它自己的结果里（`status: failed` + `error`），不会让整次调用失败。

```json
{
  "input": "https://music.163.com/song?id=123\nhttps://music.163.com/song?id=456",
  "format": "spl",
  "output_dir": "D:\\Music\\lyrics"
}
```

**歌词和音频一样落盘。** `get_lyrics` 不再把歌词正文放进工具返回：它把每首歌写成 `<output_dir>/<filename>.<ext>`，返回每条的状态（`saved` / `skipped` / `failed`）、绝对路径、格式、行数与体积，调用方的脚本直接读文件——模型不用再把返回结果转写一遍。

- `output_dir` 必填且必须是绝对路径；服务端先探测可写（低完整性进程写不进用户目录时会提前报错）。
- `filename` 默认 `{artist} - {title}`，支持 `{artist}` `{title}` `{album}` `{track}` `{disc}` `{year}` `{platform}` `{id}` `{index}`。
- 文件已存在时默认跳过（`status: skipped`，不再发请求）；`overwrite: true` 强制重新取词并重写。
- 同一批里两首歌撞名（同 `Artist - Title`）时，后到的那首带 `[platform:id]` 后缀，不会互相覆盖。
- 写入是原子操作（先写临时文件再改名），读文件的脚本不会看到半截歌词。

> ⚠️ 破坏性变更：旧版 `get_lyrics` 返回 `{format, content, ...}`，现在只返回文件路径与元数据，且 `output_dir` 必填。需要正文的旧调用方请改为读文件。`get_track` / `get_download_info` 的返回也从单个对象变成 `{count, results: [...]}`（每条带 `input` 与 `status`），单条输入时同样如此。

### 超过上限：走后台批量任务

单次调用有上限是为了不撑爆客户端超时；整张歌单或整库请用 `batch_lyrics` / `batch_download`，它们在服务端后台执行：

| 工具 | 作用 |
|:---|:---|
| `batch_lyrics` | 歌单/专辑 URL（`source`）或曲目列表（`inputs`）→ 逐条取词、按模板落盘，逐条写 manifest |
| `batch_download` | 同上，但逐首解析、下载、时长校验、打标签；服务端限并发 |
| `batch_status` | 按 `job_id` 看进度、最近条目、失败项与 manifest；可等待、可取消 |

`wait_seconds`（默认 20，上限 300）内跑完就直接返回终态；跑不完返回 `job_id`（`state=running`），之后用 `batch_status` 轮询。工作协程用服务端自己的 context，**客户端超时不会把任务带走**。每完成一条就往 `<CacheDir>/jobs/<job_id>/items.jsonl` 追加一行 JSON；`skip_existing`（默认 true）让重跑只补缺口；`concurrency` 默认 2（1–8）。

任务记录本身也能用：`request.json` 是当次入参，`items.jsonl` 是逐条结果（含失败原因与 `resolved_by`，能看出是 URL 命中还是搜索猜的）。

## 安装

三种方式，按省事程度排序。

### 方式一：下载预编译包（推荐）

到 [Releases](https://github.com/uncle647/musicbot-mcp/releases) 下载对应平台的压缩包，解压即用，**不需要安装 Go**：

| 系统 | 架构 | 文件 |
|:---|:---|:---|
| Windows | x86-64 | `musicbot-mcp-windows-amd64.zip` |
| Linux | x86-64 | `musicbot-mcp-linux-amd64.tar.gz` |
| Linux | ARM64 | `musicbot-mcp-linux-arm64.tar.gz`（树莓派、ARM 服务器） |
| macOS | Intel | `musicbot-mcp-darwin-amd64.tar.gz` |
| macOS | Apple Silicon | `musicbot-mcp-darwin-arm64.tar.gz`（M 系列） |

每个包里是三个文件：平台对应的可执行文件（`musicbot-mcp-<os>-<arch>`，Windows 带 `.exe`）、`README.md`、`config_example.ini`。

Windows：

```powershell
Expand-Archive musicbot-mcp-windows-amd64.zip -DestinationPath musicbot-mcp
cd musicbot-mcp
.\musicbot-mcp-windows-amd64.exe -c config.ini   # 首次运行会生成 config.ini 并退出
# 编辑 config.ini（填平台凭证、默认音质等）后再次启动
```

Linux / macOS：

```bash
tar -xzf musicbot-mcp-linux-amd64.tar.gz
chmod +x musicbot-mcp-linux-amd64
./musicbot-mcp-linux-amd64 -c config.ini
```

> 预编译包**不含 ffmpeg/ffprobe**，需要自备（`ffprobe` 在 PATH 里即可）。没有它下载仍能完成，但会跳过完整性时长校验，并在结果 `warnings` 里标注。

### 方式二：Docker

镜像由 CI 发布在 GHCR，**已内置精简版 ffmpeg/ffprobe**，零外部依赖：

```bash
docker pull ghcr.io/uncle647/musicbot-mcp:latest

docker run -i --rm \
  -v "$PWD/musicbot-data:/app/workdir" \
  ghcr.io/uncle647/musicbot-mcp:latest \
  -c /app/workdir/config.ini
```

第一次跑会在挂载目录生成 `config.ini` 然后退出；填好后重新执行上面的 `docker run` 即为服务模式。

支持 `linux/amd64` 和 `linux/arm64`。MCP 客户端里可以直接用 Docker 当命令：

```json
{
  "mcpServers": {
    "musicbot": {
      "command": "docker",
      "args": ["run", "-i", "--rm",
               "-v", "D:/musicbot-data:/app/workdir",
               "ghcr.io/uncle647/musicbot-mcp:latest",
               "-c", "/app/workdir/config.ini"]
    }
  }
}
```

### 方式三：从源码编译

需要 **Go 1.26.7+**（依赖 `go.mod` 的版本要求），`ffprobe` 同上。

```bash
git clone https://github.com/uncle647/musicbot-mcp.git
cd musicbot-mcp
go build -o musicbot-mcp .
```

### 准备配置

```bash
./musicbot-mcp -c config.ini      # 首次运行会生成默认配置并退出
# 编辑 config.ini：填平台凭证（可选）、DefaultPlatform、DefaultQuality
```

MCP 模式不再需要 `BOT_TOKEN`；旧 Bot 配置可以直接复用，Telegram 相关键会被忽略。

### 运行

stdio（桌面客户端默认方式）：

```bash
./musicbot-mcp -c config.ini
```

streamable HTTP：

```bash
./musicbot-mcp -c config.ini -transport http -addr 127.0.0.1:8080
# MCP 端点: http://127.0.0.1:8080/mcp
# 健康检查: http://127.0.0.1:8080/healthz
```

**stdio 模式下 stdout 专供 JSON-RPC**，日志全部走 stderr 并镜像到 `./log/<date>.log`。不要在 stdio 模式里往 stdout 打印任何东西，否则协议帧会被破坏。

## 客户端接入

Claude Desktop / Cursor / 任何读取 `mcpServers` 的客户端：

```json
{
  "mcpServers": {
    "musicbot": {
      "command": "/absolute/path/to/musicbot-mcp",
      "args": ["-c", "/absolute/path/to/config.ini"],
      "env": {}
    }
  }
}
```

走 HTTP 的客户端填 `http://127.0.0.1:8080/mcp` 即可。

## 运行时改默认值（不用重启）

默认平台、音质、歌词格式、翻译/罗马音开关、缓存目录这几项**不需要重启**，有两条路：

**方式一：调用 `update_settings`**

```json
{"default_quality": "lossless", "include_translation": "off"}
```

- 立即生效——**下一次**工具调用就用新值，当前进程不用重启
- 默认同时按原格式写回 `config.ini`（保留注释和排版），所以重启后依然在；传 `"persist": false` 只改内存
- 参数先校验后应用：平台不存在、音质拼错、三态写了非法值，都会整体拒绝，不会留下改了一半的状态
- 返回 `changed` 列表，告诉你这次到底动了哪几项

**方式二：直接改 `config.ini`**

保存后**下一次工具调用**自动生效，同样不用重启。实现上是每次调用做一次 `os.Stat`，只有 mtime/大小变了才重新解析，所以既没有常驻的文件监听协程，也没有额外开销。改坏了（比如把 `DefaultPlatform` 留空）不会被应用：服务保留上一份设置，把错误写进日志，并在 `get_settings` 的 `last_reload_error` 里暴露出来。

`get_settings` 会列出当前值、`config_reloads`（已重载次数）以及两份清单：

| 热重载（改完立即生效） | 需重启 |
|---|---|
| `default_platform`、`fallback_platform`、`default_quality`、`default_lyric_format`、`include_translation`、`include_roma`、`cache_dir` | 日志级别/格式、`DownloadProxy`、`EnableRecognize`、`[plugins.*]` 凭证、分片下载与重试参数 |

右列这些在启动时就构建成了长生命周期对象（logger、HTTP 客户端、平台客户端），中途换值只会让半个进程用新值、半个用旧值，所以刻意不支持热改。

> ⚠️ 手改配置时，**顶层键必须写在第一个 `[section]` 之前**。INI 是按小节解析的，把 `DefaultQuality = lossless` 追加到文件末尾（落在 `[plugins.xxx]` 里面）不会报错，但也不会生效。`update_settings` 的写回已经处理了这一点。

## 文件布局
```
<output_dir>/<platform>/<quality>/<Artist> - <Title>.<ext>   # 下载产物（output_dir 每次必填）
<output_dir>/<Artist> - <Title>.<ext>                         # 歌词文件（get_lyrics / batch_lyrics）
<CacheDir>/.meta/<platform>/<sha1>.json                       # 缓存 sidecar
<CacheDir>/jobs/<job_id>/status.json                          # 批量任务状态（计数、时间、入参）
<CacheDir>/jobs/<job_id>/request.json                         # 当次批量调用入参
<CacheDir>/jobs/<job_id>/items.jsonl                          # 逐条结果（JSONL manifest）
<CacheDir>/...                                                # 临时文件
```

sidecar 记录「这个文件是哪个 track、哪档音质下的」。有了它，重复调用 `download_music` 会直接命中缓存（`cached_file: true`）而不重新下载；同名不同曲（比如原版与翻唱）也不会互相覆盖——后到的那首会带上 `[trackID]` 后缀。**不要手动删 sidecar**，否则文件会被当作来源不明的旧文件，只有体积与平台声明一致时才会被复用。

批量任务目录可以直接删（删掉只是查不到历史进度，已写的文件不受影响）。

## 配置要点

| 键 | 说明 |
|:---|:---|
| `DefaultPlatform` / `SearchFallbackPlatform` | 关键词搜索的首选与回退平台 |
| `DefaultQuality` | `standard` / `high` / `lossless` / `hires` / `atmos` |
| `DefaultLyricFormat` | 默认歌词格式，如 `lrc` |
| `DefaultLyricIncludeTranslation` | `auto`（默认）/ `on` / `off`，服务端级翻译行开关 |
| `DefaultLyricIncludeRoma` | `auto`（默认）/ `on` / `off`，服务端级罗马音开关 |
| `CacheDir` | 临时目录、sidecar 与批量任务记录存放地（默认 `./cache`） |
| `DownloadProxy` | 下载/封面走的 HTTP 代理 |
| `DownloadTimeout` / `DownloadMaxRetries` | 下载超时与重试 |
| `EnableMultipartDownload` / `MultipartConcurrency` | 分片下载开关与并发 |
| `EnableRecognize` | 是否启动识曲运行时 |
| `[plugins.<平台>]` | 各平台凭证，例如 `[plugins.netease]` 的 `music_u`、`[plugins.qqmusic]` 的 `cookie`、`[plugins.spotify]` 的 `sp_dc` 与 `wvd_path` |

完整键位与注释见 `config_example.ini`。

## 架构

```
main.go                     # 参数解析、配置引导、传输选择
bot/core/                   # Telegram-free 装配：配置、日志、插件注册表、下载服务、ID3、识曲
bot/mcpserver/engine.go     # 输入 → 平台+曲目 的路由，音质阶梯
bot/mcpserver/download.go   # 下载、完整性校验、封面/标签、缓存复用
bot/mcpserver/lyrics.go     # 歌词 Payload 组装与格式转换
bot/mcpserver/batch.go      # 批量任务：歌单展开、限并发执行、落盘、manifest、job 状态
bot/mcpserver/batchinput.go # 多输入解析（换行/分号/逗号）与单次上限
bot/mcpserver/lyricfiles.go # 歌词文件名模板、跳过/覆盖、原子写入
bot/mcpserver/tools.go      # 16 个 MCP tool 的入参/出参与处理函数
bot/mcpserver/server.go     # MCP server 构建、stdio / streamable HTTP 传输
bot/mcpserver/sidecar.go    # 下载缓存 sidecar 读写
bot/platform/               # 平台抽象层（Platform / Manager / Quality / 类型）
plugins/*/                  # 各平台适配器，plugins/all 决定编译进哪些平台
```

数据流：`Engine.Resolve` 把任意输入变成 `(platform, trackID)` → `Platform.GetTrack` 取元数据 → `Platform.GetDownloadInfo` 取直链 → `download.DownloadService` 落盘（分片、去重、体积硬校验）→ `download.VerifyFullAudio` 用 ffprobe 复核时长 → `id3.ID3Service` 写入标签与封面。

## 开发

- **静态插件**：在 `plugins/` 下实现 `platform.Platform`，在 `register.go` 里调用 `platformplugins.Register`，再在 `plugins/all/all.go` 中空白导入。
- **动态脚本插件**：放到 `plugins/scripts/<name>/`，在 `config.ini` 里加 `[plugins.<name>]` 段；本分支没有 `/reload` 命令，重启进程即重新加载。
- **测试**：`go test ./...`。`bot/mcpserver` 的测试用 SDK 的内存传输跑真实协议往返，`stubPlatform` 用来隔离网络。

## 与上游的差异

- 删除 `bot/telegram/`（112 个文件）、`bot/app/`、`bot/admincmd/`，以及 `github.com/mymmrac/telego` 依赖。
- 新增 `bot/core/`、`bot/mcpserver/`，重写 `main.go` 为 MCP 入口。
- 新增批量任务层（`batch_lyrics` / `batch_download` / `batch_status`）：歌单在服务端展开，逐条落盘并追加 manifest，长任务用 `job_id` 轮询、可取消。批量工具直接复用 `downloadResolved` / `lyricsResolved`，避免歌单曲目再走一次解析。
- `get_track` / `get_download_info` / `get_lyrics` 支持多输入（换行/分号/逗号，上限 50/32/32），单条失败只落在自己的结果里；`get_lyrics` 改为把歌词写成文件、返回路径而不是正文。
- `bot/config`：`BOT_TOKEN` 不再必填，Telegram 队列相关键不再参与校验。
- `bot/logger`：新增 `NewWithWriter`，让日志可以整体改道 stderr，避免污染 stdio 协议流。
- `bot/lyric`：`FileExtension("spl")` 之前会落进 `default` 分支返回 `lrc`，现在返回 `spl`。
- `bot/platform`：新增 `ArtistDetailsProvider` 接口（原先声明在被删掉的 handler 层），让 `get_artist` 能拿到作品数。
- 短链跟随、Apple Music 串行闸门、艺人/分集/账号状态这些原本只存在于 handler 的能力，已下沉到 `bot/mcpserver` 并以 tool 形式暴露。
- `bot/id3`：新增 `LyricsTagProvider`，下载时用平台自己的 `GetLyrics` 把 LRC 写进 `LYRICS` 标签；网易云、QQ 音乐、酷狗、酷我、汽水、B 站、Apple Music、YouTube Music、Spotify 与 music-lib 系（咪咕/千千/5sing/JOOX）已接入，取词失败不影响下载。
- `plugins/netease`：下载文件不再默认写「163 key」注释（那是只有官方客户端能读的加密块），需要旧行为时在 `[plugins.netease]` 设 `write_163key = true`；歌词内嵌不受影响。

需要找回原 Bot 功能时，从上游 `liuran001/MusicBot-Go` 取回 `bot/telegram`、`bot/app`、`bot/admincmd` 三个目录即可。

## 功能对照（相对上游 Telegram Bot）

上游能力逐项对照，避免「看起来都搬过来了」的错觉：

| 上游能力 | MCP 对应 | 状态 |
|:---|:---|:---|
| `/music` 下载（链接、关键词、音质降级、防试听、ID3） | `download_music` | ✅ 完整 |
| `/search` 搜索 | `search_music` | ✅ 完整 |
| `/lyric` 15 种格式、翻译/罗马音开关、默认格式 | `get_lyrics` + `DefaultLyric*` | ✅ 完整（默认值从「按人」改为「按服务」） |
| 分享短链解析（`v.douyin.com`、`b23.tv`…） | `Resolve` 内部自动跟随 | ✅ 已补齐 |
| Apple Music 串行解密闸门（`SerialDownloadGate`） | 下载路径内加锁 | ✅ 已补齐 |
| `/status` 账号与系统状态 | `platform_status` | ✅ 账号部分完整；系统负载/队列无对应概念 |
| `/settings` 默认平台/音质/歌词格式 | `config.ini` | ✅ 全局生效 |
| 专辑/歌单分页浏览 | `get_playlist`（`limit` 取代分页） | ✅ 等价 |
| 艺人详情 | `get_artist` | ✅ 元数据 + 作品数 |
| B 站多 P 选集 | `list_episodes` | ✅ 列表 + 按 `track_id` 下载指定分集 |
| `/recognize` 听歌识曲 | `recognize_audio` | ✅ 已有（你说不需要，但顺手留着） |
| `/fav` 收藏夹 | — | ⏭ 按需求跳过 |
| `/queue` `/cancel` 队列查看与取消 | — | ⏭ 同步调用没有队列概念 |
| Inline / Guest 模式 | — | ⏭ Telegram 专属 |
| 白名单、`/rmcache`、`/reload`、April Fools | — | ⏭ Telegram 专属或已被替代（重启即重载配置） |
| 搜索过滤器（`SearchFilterProvider`） | — | ⚠️ 未暴露；多数平台的过滤器是给 Bot 按钮用的 UI 开关 |
| 平台分区/分类解析（`TrackCategoryResolver`） | — | ⚠️ 未暴露；原本用于 Telegram 标题栏展示 |

## 常见问题

**搜索返回 0 条 / 突然 `resource not found`**
网易云的接口会按 IP 限流：连续几十次请求之后，搜索会返回空、曲目详情会报 not found，但进程本身没有坏。等几分钟或换出口 IP 即可恢复，配置 `music_u` Cookie 能明显提高阈值。MCP 服务端没有按调用方限流（它没有用户身份的概念），高频调用请自己在客户端侧节流。

**下载回来的文件比平台声明的大小多几 KB**
这是正常的：写 ID3/封面之后容器变大了，`size_bytes` 报的是**落盘后的真实大小**，缓存判定用的是 sidecar 里记录的传输大小。

**`cached_file` 一直是 false**
检查 `<CacheDir>/.meta/` 下的 sidecar 是否还在；被删掉后文件会被当作来源不明的旧文件，只有体积与平台声明完全一致时才会复用。

## 来源与许可

本项目是 [liuran001/MusicBot-Go](https://github.com/liuran001/MusicBot-Go) 的派生作品，遵循 **GPL-3.0**（见 `LICENSE`）。其中 `plugins/musiclib/internal` 移植自 [guohuiyuan/music-lib](https://github.com/guohuiyuan/music-lib)，遵循 **AGPL-3.0**。

原始版权归上游作者所有。二次分发请保留同样的许可证，并注明来源；如需商用或闭源分发，请先确认 GPL-3.0 / AGPL-3.0 的传染性条款对你是可接受的。

平台适配器只做协议对接，不托管、不分发任何音频内容；请自行确认所在地区的版权法规与各平台服务条款。
