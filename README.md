# btsj-crawler

基于 Go 开发的 `https://www.btsj6.com/` 影视种子信息采集器与本地 Web 资源站，支持全站/增量/指定列表采集、种子指纹去重、SQLite 持久化、每日定时更新、多条件筛选搜索以及按需生成 `.torrent` 种子文件下载。

## 功能特性

- **多种采集模式（`task`）**
  - 全量采集（`--all`）：解析站内 `sitemap.xml` 全部分片获取全站详情页。
  - 最近更新采集（`--new`）：抓取 `/new` 页面最新更新条目。
  - 指定列表采集（`--list --url`）：支持分类/年份等列表页全分页遍历，自动从第 1 页起顺序翻页；设定 `--limit > 0` 时收集到足够候选自动提前停页。
  - 失败重试（`--retry-failed`）与历史 JSONL 回填入库（`--import-jsonl`）。
- **双重断点续传与种子去重**
  - 影片级断点续传：自动合并读取 SQLite `movies.url` 与 `output/torrents.jsonl`，跳过已采集页面。
  - 种子级指纹去重：按 `info_hash` / `magnet` / `down_page_url` 全局判重，跳过已存在种子的磁力解析与重复入库；刷新影片时按指纹增量合并并保留已有本地 `.torrent` 路径。
- **内置 Web 服务与定时调度（`httpd`）**
  - 单二进制部署：前端模板与 CSS/JS 通过 `go:embed` 内嵌，无需额外静态文件。
  - 启动服务后立即执行一次 `/new` 采集，之后每天系统本地时间 **09:00** 自动执行一次最近更新采集。
  - **首页 `/`**：每页 30 条，支持关键词搜索（片名、又名、导演、主演、IMDb、PostID、剧情）及「类型 / 地区 / 时间 / 评分 / 排序」组合筛选，默认按更新时间倒序。
  - **详情页 `/movie/{info_hash}`**：严格使用 40 位十六进制种子 `info_hash` 作为路由标识，展示完整影视元数据、剧情截图与种子列表。
  - **按需种子下载 `/download/{id}`**：本地已缓存 `.torrent` 直接作为附件返回；本地缺失时按需尝试公共缓存镜像（`itorrents.net` / `itorrents.org`）或通过 BitTorrent DHT/Tracker 拉取 BEP-9 元数据保存并回写数据库。

## 环境要求与编译

- Go `1.22+`（纯 Go SQLite 驱动 `modernc.org/sqlite`，无需 CGO）

```bash
git clone git@github.com:lichenxin/btsj-crawler.git
cd btsj-crawler

# 编译当前平台二进制
go build -o btsj-crawler .

# 交叉编译 Linux amd64 版本（示例）
GOOS=linux GOARCH=amd64 go build -o btsj-crawler-linux .
```

## 快速使用

### 1. 采集任务（`task`）

```bash
# 首次全量采集（不加 --limit 则采集全站所有未入库条目）
./btsj-crawler task --db ./output/btsj.db --all --limit 20

# 单次采集最近更新（https://www.btsj6.com/new）
./btsj-crawler task --db ./output/btsj.db --new --limit 20

# 采集指定列表页的所有分页（--limit 0 时遍历全部分页）
./btsj-crawler task --db ./output/btsj.db --list --url https://www.btsj6.com/category/zainan --limit 20

# 重试失败队列中的 URL
./btsj-crawler task --db ./output/btsj.db --retry-failed

# 将已有的 ./output/torrents.jsonl 回填导入到 SQLite
./btsj-crawler task --db ./output/btsj.db --import-jsonl
```

### 2. 启动 Web 服务与每日定时采集（`httpd`）

```bash
# 启动 Web 服务（同时立即采一次 /new，并每天本地 09:00 自动定时采集 /new）
./btsj-crawler httpd --db ./output/btsj.db --addr 127.0.0.1:8080

# 限制每次定时采集最多条数
./btsj-crawler httpd --db ./output/btsj.db --addr 127.0.0.1:8080 --limit 20
```

启动后浏览器访问 `http://127.0.0.1:8080/`。

### 3. 后台常驻运行（Linux / macOS）

```bash
nohup ./btsj-crawler httpd --db ./output/btsj.db --addr :8080 >> crawler.log 2>&1 &
```

### 4. 使用 HTTP 代理

采集客户端通过 `http.ProxyFromEnvironment` 自动读取环境变量：

```bash
HTTP_PROXY=http://127.0.0.1:7890 HTTPS_PROXY=http://127.0.0.1:7890 \
  ./btsj-crawler httpd --db ./output/btsj.db --addr 127.0.0.1:8080
```

## 命令行参数说明

### `task` 参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--db` | 必填 | SQLite 数据库文件路径 |
| `--all` | `false` | 全量采集 `sitemap.xml` |
| `--new` | `false` | 增量采集 `/new` 最近更新 |
| `--list` | `false` | 采集指定列表页（需配合 `--url`） |
| `--url` | `""` | 列表页地址（仅允许 `www.btsj6.com` / `btsj6.com`） |
| `--retry-failed` | `false` | 仅重试失败队列中尚未成功的 URL |
| `--import-jsonl` | `false` | 将 `<out>/torrents.jsonl` 导入 `--db` 后退出 |
| `--limit` | `0` | 每次最多采集条数（`0` 表示不限） |
| `--concurrency` | `3` | 并发采集 worker 数量 |
| `--delay` | `200ms` | 单 worker 每次请求间隔（带随机抖动） |
| `--timeout` | `20s` | 单次 HTTP 请求超时时间 |
| `--retries` | `3` | 单次请求失败最大重试次数 |
| `--out` | `./output` | `torrents.jsonl` 与 `failed.jsonl` 输出目录 |
| `--refresh-latest` | `false` | `--new` 时同时刷新已入库影片（增量合并新种子） |

> `--all`、`--new`、`--list`、`--retry-failed`、`--import-jsonl` 五个模式参数互斥，每次必须恰好指定其中之一。

### `httpd` 参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--db` | 必填 | SQLite 数据库文件路径 |
| `--addr` | `:8080` | HTTP 监听地址 |
| `--torrent-dir` | `<out>/torrents` | Web 按需下载 `.torrent` 的保存目录 |
| `--bt-timeout` | `35s` | P2P/DHT 拉取单个种子元数据的超时时间 |
| `--limit` | `0` | 启动及每日定时采集每次最多条数（`0` 表示不限） |
| `--concurrency` | `3` | 并发采集 worker 数量 |
| `--delay` | `200ms` | 单 worker 每次请求间隔 |
| `--timeout` | `20s` | 单次 HTTP 请求超时时间 |
| `--retries` | `3` | 单次请求失败最大重试次数 |
| `--out` | `./output` | `torrents.jsonl` 与 `failed.jsonl` 输出目录 |
| `--refresh-latest` | `false` | 采集 `/new` 时同时刷新已入库影片 |

## 目录结构

```text
btsj-crawler/
├── main.go                       # CLI 入口（httpd / task）、调度器与优雅退出
├── main_test.go                  # 定时调度与 CLI 参数校验测试
├── go.mod / go.sum
└── internal/
    ├── model/
    │   └── movie.go              # Movie / TorrentItem / 指纹提取模型
    ├── crawler/
    │   ├── client.go             # HTTP 客户端（连接池、抖动限速、退避重试）
    │   ├── sitemap.go            # sitemap.xml 全站索引拉取
    │   ├── discovery.go          # /new 与分类列表全分页解析
    │   ├── parser.go             # 详情页 DOM 元数据解析
    │   ├── magnet.go             # down.php / callfile.php 磁力解析与种子去重
    │   └── torrent_dl.go         # 缓存镜像与 DHT BEP-9 种子文件生成
    ├── storage/
    │   ├── jsonl.go              # JSONL 流式写入与失败日志
    │   └── sqlite.go             # SQLite WAL 存储、自动迁移、筛选查询与增量合并
    └── web/
        ├── server.go             # Web 路由、列表筛选与种子按需下载
        ├── templates/            # 内嵌 HTML 模板
        └── static/               # 内嵌 CSS / JS 静态资源
```

## SQLite 表结构概览

数据库默认开启 `WAL` 模式并设置 `busy_timeout=5000`、`foreign_keys=ON`：

- `movies`：影片/剧集完整元数据（含提取后的 `year` 列及数组 JSON 列）。
- `torrents`：种子明细，包含 `tag`、`name`、`down_page_url`、`magnet`、`info_hash`、`trackers`、`torrent_url`、`torrent_file` 等。
- `failed_pages`：采集失败队列（记录重试次数与最后错误，成功入库后自动清理）。
- `crawl_runs`：每次采集运行的统计记录（发现数、新增/刷新数、成功/失败数、磁力数、跳过重复种子数）。
- `v_torrent_downloads`：关联 `movies` 与 `torrents` 的便捷查询视图。

## Docker 部署

镜像名：`lichenxin11/btsj-crawler:latest`（架构 `linux/amd64`），镜像内已内置 `data.db`，容器默认监听端口 **80**，拉取运行后即可访问。

```bash
# 构建镜像（仓库中已包含 data.db.zip，Dockerfile 会在构建阶段解压为 /app/data.db）
docker build --platform linux/amd64 -t lichenxin11/btsj-crawler:latest .

# 推送到 Docker Hub
docker login
docker push lichenxin11/btsj-crawler:latest

# 默认运行：使用镜像内置 data.db，立即可访问 http://127.0.0.1:18080/
# （宿主机 8080 被占用时可用任意空闲端口替换 18080，容器端口固定为 80）
docker run -d --name btsj-crawler -p 18080:80 lichenxin11/btsj-crawler:latest
curl http://127.0.0.1:18080/healthz

# 挂载外部数据卷：存在 /data/data.db 时使用外部库，空卷则首次启动自动从内置库初始化
docker run -d --name btsj-crawler -p 18080:80 \
  -v /path/to/btsj-data:/data \
  lichenxin11/btsj-crawler:latest

# 也可通过环境变量覆盖数据库/输出目录/端口（PORT 不传默认 80）
docker run -d --name btsj-crawler -p 18080:8080 \
  -e BTSJ_DB=/data/data.db -e BTSJ_OUT=/data -e PORT=8080 \
  -v /path/to/btsj-data:/data \
  lichenxin11/btsj-crawler:latest
```

说明：
- 容器默认监听 `0.0.0.0:80`，可通过 `-e PORT=xxxx` 覆盖；
- 镜像内已设置 `TZ=Asia/Shanghai`，每日 `09:00` 定时采集按北京时间执行；
- 容器启动会立即执行一次 `/new` 最近更新采集（需要出站访问 `www.btsj6.com`）；
- 健康检查路径：`/healthz`；容器默认端口：`80`（cloady 等平台配置容器端口 `80` 即可）；
- 使用外部挂载卷时，`data.db` 的 SQLite WAL 文件、JSONL 与 `.torrent` 缓存都会持久化在 `/data` 下。

## 测试

```bash
go test -count=1 ./...
go vet ./...
```
