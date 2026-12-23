# AGENTS.md

本文件为在本仓库中进行开发/维护的编码代理提供指引。

## 项目概览

`btsj-crawler` 是使用 Go（1.22+）编写的 `https://www.btsj6.com/` 影视种子信息采集器与本地 Web 资源站：

- CLI 框架：`github.com/urfave/cli/v2`，包含 `httpd` 与 `task` 两个子命令（`main.go`）。
- 存储：SQLite（`modernc.org/sqlite` 纯 Go 驱动，WAL 模式，无 CGO）+ 流式 JSONL（`internal/storage`）。
- 抓取：`goquery` 解析详情页/列表页；HTTP 客户端带连接池、随机抖动限速与指数退避重试（`internal/crawler`）。
- 种子文件：公共缓存镜像（`itorrents.net`/`itorrents.org`）优先，失败回退 `anacrolix/torrent` DHT BEP-9 元数据（`CGO_ENABLED=0` 时使用纯 Go uTP）。
- Web：标准库 `net/http` + `html/template`，模板与 CSS/JS 通过 `go:embed` 内嵌（`internal/web`）。
- 容器：`Dockerfile` + `docker-entrypoint.sh` 构建 `linux/amd64` 镜像 `lichenxin11/btsj-crawler:latest`，容器默认端口 `80`，镜像内置 `data.db`。

## 常用命令

```bash
# 运行测试与静态检查（提交前必须执行）
go test -count=1 ./...
go vet ./...

# 构建本机二进制
go build -o btsj-crawler .

# 构建 linux/amd64 静态二进制
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o btsj-crawler-linux-amd64 .

# 单次全量/增量/列表采集
./btsj-crawler task --db ./output/btsj.db --all --limit 20
./btsj-crawler task --db ./output/btsj.db --new --limit 20
./btsj-crawler task --db ./output/btsj.db --list --url https://www.btsj6.com/category/zainan --limit 20

# 启动 Web 服务（启动后立即采集一次 /new，之后每天本地 09:00 定时采集）
./btsj-crawler httpd --db ./output/btsj.db --addr 127.0.0.1:8080

# 构建并推送 Docker 镜像（需在当前目录存在 data.db；Docker daemon 不可用时先 colima start）
DOCKER_BUILDKIT=0 docker build --platform linux/amd64 -t lichenxin11/btsj-crawler:latest .
docker push lichenxin11/btsj-crawler:latest

# 本地运行容器（宿主机 8080 被占用时更换左侧端口，容器端口固定 80）
docker run -d --name btsj-crawler -p 18080:80 lichenxin11/btsj-crawler:latest
curl http://127.0.0.1:18080/healthz
```

## 目录结构

```text
main.go                         # CLI 定义、调度器、采集主流程、优雅退出
main_test.go                    # nextDailyRun / 调度器 / task 模式校验测试
internal/model/movie.go         # Movie / TorrentItem 模型与 TorrentKeys 指纹
internal/crawler/
  client.go                     # HTTP 客户端（重试、退避、抖动延迟、ProxyFromEnvironment）
  sitemap.go                    # sitemap.xml 全站 URL 拉取
  discovery.go                  # /new 与列表页全分页解析、CollectListCandidates
  parser.go                     # 详情页 DOM 解析
  magnet.go                     # down.php -> callfile.php 磁力解析、TorrentDeduper 去重
  torrent_dl.go                 # 镜像/DHT 元数据获取 .torrent、文件名生成、合法性校验
internal/storage/
  jsonl.go                      # JSONL 追加、断点 seen、失败日志
  sqlite.go                     # SQLite schema/迁移、SaveMovie 合并去重、Web 查询
internal/web/
  server.go                     # 路由、首页筛选、详情页、/download/{id}、meta 缓存与下载并发控制
  templates/ static/            # 内嵌 HTML/CSS/JS
Dockerfile / docker-entrypoint.sh / .dockerignore
```

## 关键设计约束（修改时务必保持）

1. **详情页路由严格基于种子 `info_hash`**
   - 路由为 `GET /movie/{hash}`，校验 `^[0-9a-f]{40}$`；旧的数字影片 ID 路由应拒绝（400）。
   - `movies.primary_hash` 为冗余索引列（取影片首个有效种子 `info_hash`），`ListMovies` 只返回 `primary_hash` 非空的影片。
   - `GetMovieDetailByHash` 可通过该影片任意一个种子的 `info_hash` 定位到同一部影片。
2. **种子去重**
   - 指纹优先级：`ih:<info_hash>`、`mag:<magnet>`、`dp:<down_page_url>`（`model.TorrentKeys`）。
   - 采集期 `TorrentDeduper` 跳过已存在种子（`down.php` 命中 `dp` 时不发请求）；入库期 `SaveMovie` 按指纹增量合并，跨影片重复种子不入库，刷新时保留已有 `torrent_file`/`torrent_url`。
   - 依赖部分索引：`idx_torrents_info_hash_lower`、`idx_torrents_down_page_url`、`idx_torrents_magnet`。
3. **SQLite 迁移**
   - `OpenSQLite` 自动迁移（当前 `PRAGMA user_version = 4`）：补齐 `movies.year`、`movies.primary_hash` 并回填、`crawl_runs.torrents_skipped` 以及上述索引。
   - 新增 schema 变更时必须向后兼容已有 `data.db`，不要在 `OpenSQLite` 中清空数据。
   - 写事务由 `SQLiteStore.mu` 串行化；连接池 WAL 支持并发读。
4. **断点续传与 JSONL**
   - 启用 SQLite 时 `loadCombinedSeen`/`loadCombinedFailed` 直接读 SQLite（不再每轮扫描 `torrents.jsonl`）。
   - 已入库影片在 `--refresh-latest` 刷新时不再重复追加整条 JSON 到 `torrents.jsonl`，避免文件膨胀。
5. **Web 服务**
   - `handleIndex` 每页 30 条，筛选参数：`q`、`category`、`region`、`year`、`rating`、`sort`（默认 `updated` 更新时间，可选 `added`/`rating`）、`page`。
   - `Stats`/`ListCategories` 使用 15s 内存缓存（`getCachedMeta`）；采集写入成功或按需生成种子后调用 `InvalidateMetaCache()`。
   - `/download/{id}`：本地合法 `.torrent` 直接 `http.ServeContent` 返回；否则合并同 ID 并发请求并限制最多 3 个并发 DHT/镜像抓取；成功后更新 `torrent_file`/`torrent_url`。
   - 页面按钮/文案：详情页不包含「原下载页」「查看原站页面」「豆瓣页面」「打开磁力」；页脚为 `种子资源库`。
6. **CLI 默认值（`main.go`）**
   - `--db` 必填；`--concurrency` 默认 `3`；`--delay` 默认 `200ms`；`--timeout` 默认 `20s`；`--retries` 默认 `3`；`--out` 默认 `./output`。
   - `task` 模式参数 `--all`/`--new`/`--list`（需 `--url`）/`--retry-failed`/`--import-jsonl` 互斥，必须恰好一个。
   - `--list` 仅接受 `www.btsj6.com`/`btsj6.com`，自动去除 `/page/N` 归一化；`--limit > 0` 凑够未采集候选后提前停页，`--limit 0` 遍历全部分页。
   - `httpd` 无 `--new` 开关：启动固定立即采集一次 `/new`，之后每天本地时区 09:00 定时采集。

## 测试与质量要求

- 每次改动后运行 `go test -count=1 ./...` 与 `go vet ./...`。
- 涉及数据库查询/迁移改动时，补充/更新 `internal/storage/sqlite_test.go`（含旧库迁移测试 `TestSQLiteStore_FiltersSortAndYearMigration`、去重合并测试 `TestSQLiteStore_TorrentDeduplicationAndMerge`、基准 `BenchmarkSQLiteStore_SaveMovie`）。
- 涉及爬虫解析/去重时，更新 `internal/crawler/*_test.go`；涉及 Web 路由/筛选/下载时更新 `internal/web/server_test.go`。

## Git 与 Docker 注意事项

- 仓库不提交以下内容（见 `.gitignore`）：`data.db*`（但 `data.db.zip` 已单独提交，供镜像构建使用）、`/output/`、`/btsj-crawler*`、`/vendor/`、`.idea/`、`.DS_Store`、`*.log`。
- **`Dockerfile` 从仓库内的 `data.db.zip` 解压生成 `/app/data.db`**（`.dockerignore` 通过 `!data.db.zip` 保留该文件），因此可直接由 cloady 等平台从 GitHub 仓库克隆后构建镜像；无需本地存在 `data.db`。构建阶段安装了 `unzip`，仅解压压缩包内的 `data.db`，不会把 `__MACOSX` 垃圾打进镜像。
- 镜像固定 `linux/amd64`，容器默认监听 `0.0.0.0:80`；`docker-entrypoint.sh` 逻辑：`BTSJ_DB` 指定路径 > 挂载 `/data`（存在 `/data/data.db` 则用，空卷则从 `/app/data.db` 拷贝初始化）> 默认 `/app/data.db`。
- 本机 Git 远程：`origin` 为 `git@github.com:lichenxin/btsj-crawler.git`，主分支 `main`。
- 本机 Docker Hub 登录账号为 `lichenxin11`，镜像名 `lichenxin11/btsj-crawler:latest`；本机 Docker daemon 由 colima 提供（不可用时执行 `colima start`；`docker build` 如遇 buildx 缺失使用 `DOCKER_BUILDKIT=0`）。
