package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"btsj-crawler/internal/crawler"
	"btsj-crawler/internal/model"
	"btsj-crawler/internal/storage"
	"btsj-crawler/internal/web"

	"github.com/urfave/cli/v2"
)

type taskMode string

const (
	modeAll         taskMode = "all"
	modeNew         taskMode = "new"
	modeList        taskMode = "list"
	modeRetryFailed taskMode = "retry-failed"
	modeImportJSONL taskMode = "import-jsonl"
)

type crawlConfig struct {
	outDir        string
	dbPath        string
	torrentDir    string
	btTimeout     time.Duration
	concurrency   int
	delay         time.Duration
	timeout       time.Duration
	retries       int
	limit         int
	refreshLatest bool
	listURL       string
}

type cycleResult struct {
	discovered      int
	newMovies       int
	refreshedMovies int
	ok              int64
	fail            int64
	magnets         int64
	skippedTorrents int64
	err             error
}

func main() {
	app := buildApp()
	if err := app.Run(os.Args); err != nil {
		log.Fatal(err)
	}
}

func buildApp() *cli.App {
	return &cli.App{
		Name:  "btsj-crawler",
		Usage: "BT 世界网种子采集与本地 Web 浏览下载服务",
		Commands: []*cli.Command{
			httpdCommand(),
			taskCommand(),
		},
	}
}

func commonCrawlFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:     "db",
			Usage:    "SQLite 数据库路径（如 ./output/btsj.db）",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "out",
			Value: "./output",
			Usage: "JSONL/失败日志等输出目录路径",
		},
		&cli.IntFlag{
			Name:  "limit",
			Value: 0,
			Usage: "每次最多采集条数（0 表示不限）",
		},
		&cli.IntFlag{
			Name:  "concurrency",
			Value: 3,
			Usage: "并发采集 worker 数量",
		},
		&cli.DurationFlag{
			Name:  "delay",
			Value: 200 * time.Millisecond,
			Usage: "单 worker 每次请求间隔",
		},
		&cli.DurationFlag{
			Name:  "timeout",
			Value: 20 * time.Second,
			Usage: "单次 HTTP 请求超时时间",
		},
		&cli.IntFlag{
			Name:  "retries",
			Value: 3,
			Usage: "单次请求失败最大重试次数",
		},
		&cli.BoolFlag{
			Name:  "refresh-latest",
			Usage: "采集 /new 时同时刷新已入库影片（同步新增集数/种子）",
		},
	}
}

func httpdCommand() *cli.Command {
	flags := append([]cli.Flag{
		&cli.StringFlag{
			Name:  "addr",
			Value: ":8080",
			Usage: "HTTP Web 服务监听地址（如 127.0.0.1:8080）",
		},
		&cli.StringFlag{
			Name:  "torrent-dir",
			Value: "",
			Usage: "Web 按需下载 .torrent 的保存目录（默认 <out>/torrents）",
		},
		&cli.DurationFlag{
			Name:  "bt-timeout",
			Value: 35 * time.Second,
			Usage: "Web 按需下载种子时 P2P/DHT 拉取元数据的超时时间",
		},
	}, commonCrawlFlags()...)

	return &cli.Command{
		Name:  "httpd",
		Usage: "启动 Web 服务；启动后立即采集一次 /new，之后每天本地 09:00 定时更新",
		Flags: flags,
		Action: func(c *cli.Context) error {
			cfg := parseCrawlConfig(c)
			addr := c.String("addr")
			return runHTTPD(c.Context, cfg, addr)
		},
	}
}

func taskCommand() *cli.Command {
	flags := append(commonCrawlFlags(),
		&cli.BoolFlag{
			Name:  "all",
			Usage: "全量采集（拉取全站 sitemap.xml 所有未入库条目）",
		},
		&cli.BoolFlag{
			Name:  "new",
			Usage: "增量采集最近更新（https://www.btsj6.com/new）",
		},
		&cli.BoolFlag{
			Name:  "list",
			Usage: "采集指定列表页（需配合 --url 使用，遍历全部分页）",
		},
		&cli.StringFlag{
			Name:  "url",
			Usage: "列表页 URL（仅 --list 模式使用，如 https://www.btsj6.com/category/zainan）",
		},
		&cli.BoolFlag{
			Name:  "retry-failed",
			Usage: "仅重试失败队列中尚未成功的 URL",
		},
		&cli.BoolFlag{
			Name:  "import-jsonl",
			Usage: "将 <out>/torrents.jsonl 导入到 --db 数据库后退出",
		},
	)

	return &cli.Command{
		Name:  "task",
		Usage: "执行单次采集任务（全量 --all / 最近更新 --new / 指定列表 --list --url）",
		Flags: flags,
		Action: func(c *cli.Context) error {
			mode, listURL, err := resolveTaskMode(
				c.Bool("all"),
				c.Bool("new"),
				c.Bool("list"),
				c.Bool("retry-failed"),
				c.Bool("import-jsonl"),
				c.String("url"),
			)
			if err != nil {
				return err
			}
			cfg := parseCrawlConfig(c)
			cfg.listURL = listURL
			return runTask(c.Context, cfg, mode)
		},
	}
}

func parseCrawlConfig(c *cli.Context) crawlConfig {
	outDir := c.String("out")
	torrentDir := c.String("torrent-dir")
	if torrentDir == "" {
		torrentDir = filepath.Join(outDir, "torrents")
	}
	conc := c.Int("concurrency")
	if conc <= 0 {
		conc = 1
	}
	return crawlConfig{
		outDir:        outDir,
		dbPath:        c.String("db"),
		torrentDir:    torrentDir,
		btTimeout:     c.Duration("bt-timeout"),
		concurrency:   conc,
		delay:         c.Duration("delay"),
		timeout:       c.Duration("timeout"),
		retries:       c.Int("retries"),
		limit:         c.Int("limit"),
		refreshLatest: c.Bool("refresh-latest"),
	}
}

func resolveTaskMode(allFlag, newFlag, listFlag, retryFlag, importFlag bool, rawURL string) (taskMode, string, error) {
	var modes []taskMode
	if allFlag {
		modes = append(modes, modeAll)
	}
	if newFlag {
		modes = append(modes, modeNew)
	}
	if listFlag {
		modes = append(modes, modeList)
	}
	if retryFlag {
		modes = append(modes, modeRetryFailed)
	}
	if importFlag {
		modes = append(modes, modeImportJSONL)
	}

	if len(modes) == 0 {
		return "", "", fmt.Errorf("必须指定一种采集模式：--all、--new、--list、--retry-failed 或 --import-jsonl")
	}
	if len(modes) > 1 {
		return "", "", fmt.Errorf("模式参数冲突，--all / --new / --list / --retry-failed / --import-jsonl 不能同时使用")
	}

	mode := modes[0]
	if mode == modeList {
		norm, err := crawler.NormalizeListURL(rawURL)
		if err != nil {
			return "", "", fmt.Errorf("--list 参数 --url 无效: %w", err)
		}
		return mode, norm, nil
	}
	if rawURL != "" {
		return "", "", fmt.Errorf("--url 参数仅支持与 --list 一起使用")
	}
	return mode, "", nil
}

func runTask(parentCtx context.Context, cfg crawlConfig, mode taskMode) error {
	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	sqliteStore, err := storage.OpenSQLite(cfg.dbPath)
	if err != nil {
		return fmt.Errorf("初始化 SQLite 失败: %w", err)
	}
	defer sqliteStore.Close()
	log.Printf("SQLite 已就绪: %s (WAL)", sqliteStore.Path())

	if mode == modeImportJSONL {
		jsonlPath := filepath.Join(cfg.outDir, "torrents.jsonl")
		n, err := sqliteStore.ImportJSONL(ctx, jsonlPath)
		if err != nil {
			return fmt.Errorf("导入 JSONL 失败: %w", err)
		}
		st, _ := sqliteStore.Stats(ctx)
		log.Printf("导入完成: 本次导入 %d 条 | 数据库影片=%d 种子=%d 有磁力=%d 已存种子=%d",
			n, st.Movies, st.Torrents, st.WithMagnet, st.WithFile)
		return nil
	}

	store, err := storage.NewStore(cfg.outDir)
	if err != nil {
		return fmt.Errorf("初始化 JSONL 存储失败: %w", err)
	}
	defer store.Close()

	client := crawler.NewClient(cfg.timeout, cfg.delay, cfg.retries)
	res := executeDiscoveryCycle(ctx, cfg, mode, 1, client, store, sqliteStore)

	if st, err := sqliteStore.Stats(context.Background()); err == nil {
		log.Printf("SQLite 最终统计: 文件=%s | 影片=%d | 种子=%d | 有磁力=%d | 已存种子文件=%d | 待重试失败=%d",
			sqliteStore.Path(), st.Movies, st.Torrents, st.WithMagnet, st.WithFile, st.FailedPending)
	}

	if res.err != nil && !errors.Is(res.err, context.Canceled) {
		return res.err
	}
	return nil
}

func runHTTPD(parentCtx context.Context, cfg crawlConfig, addr string) error {
	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	sqliteStore, err := storage.OpenSQLite(cfg.dbPath)
	if err != nil {
		return fmt.Errorf("初始化 SQLite 失败: %w", err)
	}
	defer sqliteStore.Close()
	log.Printf("SQLite 已就绪: %s (WAL)", sqliteStore.Path())

	store, err := storage.NewStore(cfg.outDir)
	if err != nil {
		return fmt.Errorf("初始化 JSONL 存储失败: %w", err)
	}
	defer store.Close()

	client := crawler.NewClient(cfg.timeout, cfg.delay, cfg.retries)

	webSrv, err := web.NewServer(web.Config{
		Store:      sqliteStore,
		HTTPClient: client,
		TorrentDir: cfg.torrentDir,
		BTTimeout:  cfg.btTimeout,
	})
	if err != nil {
		return fmt.Errorf("初始化 Web 服务失败: %w", err)
	}
	defer webSrv.Close()

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           webSrv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	webDone := make(chan error, 1)
	go func() {
		log.Printf("Web 服务已启动: http://%s (Ctrl+C 停止)", displayAddr(addr))
		err := httpSrv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			webDone <- err
		} else {
			webDone <- nil
		}
	}()

	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		startDailyNewScheduler(ctx, 9, 0, time.Now, func(runCtx context.Context, cycle int) {
			if cycle == 1 {
				log.Printf("httpd 启动立即执行一次最近更新采集 (/new)...")
			} else {
				log.Printf("触发每日 09:00 定时采集 (/new) [第 %d 次]...", cycle)
			}
			res := executeDiscoveryCycle(runCtx, cfg, modeNew, cycle, client, store, sqliteStore)
			if res.err != nil && !errors.Is(res.err, context.Canceled) {
				log.Printf("定时 /new 采集异常: %v", res.err)
			}
		})
	}()

	var serveErr error
	select {
	case err := <-webDone:
		if err != nil {
			serveErr = err
			stop()
		}
	case <-ctx.Done():
		log.Printf("收到退出信号，正在关闭 Web 与采集服务...")
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		log.Printf("Web 服务关闭超时: %v", err)
	}
	cancel()

	<-schedDone

	if st, err := sqliteStore.Stats(context.Background()); err == nil {
		log.Printf("SQLite 最终统计: 文件=%s | 影片=%d | 种子=%d | 有磁力=%d | 已存种子文件=%d | 待重试失败=%d",
			sqliteStore.Path(), st.Movies, st.Torrents, st.WithMagnet, st.WithFile, st.FailedPending)
	}
	return serveErr
}

// nextDailyRun 计算严格晚于 now 的下一个本地时区 hour:minute 时刻。
func nextDailyRun(now time.Time, hour, minute int) time.Time {
	loc := now.Location()
	target := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
	if !target.After(now) {
		target = target.AddDate(0, 0, 1)
	}
	return target
}

func startDailyNewScheduler(
	ctx context.Context,
	hour, minute int,
	nowFn func() time.Time,
	runFn func(context.Context, int),
) {
	if ctx.Err() != nil {
		return
	}
	cycle := 1
	runFn(ctx, cycle)

	for {
		if ctx.Err() != nil {
			return
		}
		now := nowFn()
		next := nextDailyRun(now, hour, minute)
		wait := next.Sub(now)
		log.Printf("下次定时采集时间: %s (约 %s 后)", next.Format("2006-01-02 15:04:05 MST"), wait.Round(time.Second))

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			cycle++
			runFn(ctx, cycle)
		}
	}
}

func executeDiscoveryCycle(
	ctx context.Context,
	cfg crawlConfig,
	mode taskMode,
	cycle int,
	client *crawler.Client,
	store *storage.Store,
	sqliteStore *storage.SQLiteStore,
) cycleResult {
	startedAt := time.Now().UTC()
	res := runSingleCycle(ctx, cfg, mode, client, store, sqliteStore)
	finishedAt := time.Now().UTC()

	if sqliteStore != nil {
		errMsg := ""
		if res.err != nil {
			errMsg = res.err.Error()
		}
		_ = sqliteStore.RecordCrawlRun(context.Background(), storage.CrawlRunRecord{
			CycleNo:         cycle,
			StartedAt:       startedAt,
			FinishedAt:      finishedAt,
			Discovered:      res.discovered,
			NewMovies:       res.newMovies,
			RefreshedMovies: res.refreshedMovies,
			OKCount:         int(res.ok),
			FailCount:       int(res.fail),
			Magnets:         int(res.magnets),
			TorrentsSkipped: int(res.skippedTorrents),
			Error:           errMsg,
		})
	}

	return res
}

func runSingleCycle(
	ctx context.Context,
	cfg crawlConfig,
	mode taskMode,
	client *crawler.Client,
	store *storage.Store,
	sqliteStore *storage.SQLiteStore,
) cycleResult {
	var res cycleResult

	seen, err := loadCombinedSeen(ctx, store, sqliteStore)
	if err != nil {
		res.err = fmt.Errorf("load seen urls: %w", err)
		return res
	}
	log.Printf("已加载断点记录: %d 条", len(seen))

	var deduper *crawler.TorrentDeduper
	if sqliteStore != nil {
		existingKeys, err := sqliteStore.LoadExistingTorrentKeys(ctx)
		if err != nil {
			res.err = fmt.Errorf("load existing torrent keys: %w", err)
			return res
		}
		deduper = crawler.NewTorrentDeduper(existingKeys)
		log.Printf("已加载数据库种子去重指纹: %d 个", len(existingKeys))
	} else {
		deduper = crawler.NewTorrentDeduper(nil)
	}

	var candidates []string
	candSet := make(map[string]struct{})
	addCandidate := func(u string, isRefresh bool) {
		if _, exists := candSet[u]; exists {
			return
		}
		candSet[u] = struct{}{}
		candidates = append(candidates, u)
		if isRefresh {
			res.refreshedMovies++
		} else {
			res.newMovies++
		}
	}

	switch mode {
	case modeRetryFailed:
		failedList, err := loadCombinedFailed(ctx, store, sqliteStore, seen)
		if err != nil {
			res.err = fmt.Errorf("load failed urls: %w", err)
			return res
		}
		for _, u := range failedList {
			addCandidate(u, false)
		}
		log.Printf("待重试失败 URL 数量: %d", len(candidates))

	case modeNew:
		if failedList, err := loadCombinedFailed(ctx, store, sqliteStore, seen); err == nil && len(failedList) > 0 {
			for _, u := range failedList {
				addCandidate(u, false)
			}
			log.Printf("附带重试失败队列: %d 条", len(failedList))
		}
		latestURLs, err := crawler.FetchLatestURLs(ctx, client)
		if err != nil {
			res.err = err
			return res
		}
		log.Printf("/new 列表发现 %d 个条目", len(latestURLs))
		for _, u := range latestURLs {
			if _, ok := seen[u]; ok {
				if cfg.refreshLatest {
					addCandidate(u, true)
				}
				continue
			}
			addCandidate(u, false)
		}

	case modeAll:
		log.Printf("正在拉取 %s/sitemap.xml 全量索引...", crawler.BaseURL)
		allURLs, err := crawler.FetchAllSubjectURLs(ctx, client)
		if err != nil {
			res.err = fmt.Errorf("fetch sitemap: %w", err)
			return res
		}
		log.Printf("Sitemap 共发现详情页: %d 个", len(allURLs))
		for _, u := range allURLs {
			if _, ok := seen[u]; ok {
				continue
			}
			addCandidate(u, false)
		}

	case modeList:
		log.Printf("开始抓取列表页（所有分页）: %s", cfg.listURL)
		listRes, err := crawler.CollectListCandidates(ctx, client, cfg.listURL, seen, cfg.limit)
		if err != nil {
			res.err = err
			return res
		}
		log.Printf("列表采集准备完成：共访问 %d 页，去重影片 %d 条，过滤已采后候选 %d 条（提前停止=%v）",
			listRes.PagesVisited, listRes.TotalFound, len(listRes.Candidates), listRes.StoppedEarly)
		for _, u := range listRes.Candidates {
			addCandidate(u, false)
		}
	}

	res.discovered = len(candidates)
	log.Printf("过滤已采集条目后本轮待采: %d 个（新增=%d, 刷新=%d）", len(candidates), res.newMovies, res.refreshedMovies)

	if cfg.limit > 0 && len(candidates) > cfg.limit {
		candidates = candidates[:cfg.limit]
		log.Printf("已启用 --limit=%d，本轮将采集 %d 个", cfg.limit, len(candidates))
	}

	if len(candidates) == 0 {
		log.Printf("本轮没有需要采集的新任务。")
		return res
	}

	jobs := make(chan string, cfg.concurrency*2)
	var (
		wg           sync.WaitGroup
		okCount      atomic.Int64
		failCount    atomic.Int64
		doneCount    atomic.Int64
		magCount     atomic.Int64
		skippedCount atomic.Int64
		total        = int64(len(candidates))
		startAt      = time.Now()
	)

	progressDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-progressDone:
				return
			case <-ticker.C:
				done := doneCount.Load()
				elapsed := time.Since(startAt).Seconds()
				speed := float64(done) / maxFloat(elapsed, 0.1)
				log.Printf("进度: %d/%d (成功=%d, 失败=%d, 已解析磁力=%d, 跳过重复种子=%d, 速率=%.2f 条/秒)",
					done, total, okCount.Load(), failCount.Load(), magCount.Load(), skippedCount.Load(), speed)
			}
		}
	}()

	recordFailure := func(u string, err error) {
		failCount.Add(1)
		doneCount.Add(1)
		rec := model.FailedRecord{
			URL:       u,
			Error:     err.Error(),
			Timestamp: time.Now().UTC(),
		}
		_ = store.WriteFailed(rec)
		if sqliteStore != nil {
			_ = sqliteStore.MarkFailed(context.Background(), rec)
		}
	}

	for i := 0; i < cfg.concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range jobs {
				if ctx.Err() != nil {
					return
				}
				movie, cStats, err := crawler.CrawlSubjectWithDeduper(ctx, client, u, deduper)
				if err != nil {
					if errors.Is(err, context.Canceled) {
						return
					}
					recordFailure(u, err)
					continue
				}

				if err := store.WriteMovie(movie); err != nil {
					recordFailure(u, fmt.Errorf("write jsonl: %w", err))
					continue
				}
				if sqliteStore != nil {
					if err := sqliteStore.SaveMovie(context.Background(), movie); err != nil {
						recordFailure(u, fmt.Errorf("write sqlite: %w", err))
						continue
					}
				}

				var mCnt int64
				for _, t := range movie.Torrents {
					if t.Magnet != "" {
						mCnt++
					}
				}
				magCount.Add(mCnt)
				if cStats.SkippedTorrents > 0 {
					skippedCount.Add(int64(cStats.SkippedTorrents))
				}
				okCount.Add(1)
				doneCount.Add(1)
			}
		}()
	}

enqueueLoop:
	for _, u := range candidates {
		select {
		case <-ctx.Done():
			log.Printf("收到中断信号，停止派发新任务，等待在途任务完成...")
			break enqueueLoop
		case jobs <- u:
		}
	}
	close(jobs)
	wg.Wait()
	close(progressDone)

	res.ok = okCount.Load()
	res.fail = failCount.Load()
	res.magnets = magCount.Load()
	res.skippedTorrents = skippedCount.Load()

	log.Printf("本轮采集完成: %d/%d (成功=%d, 失败=%d, 解析磁力=%d, 跳过已存在种子=%d, 耗时=%s)",
		doneCount.Load(), total, res.ok, res.fail, res.magnets, res.skippedTorrents, time.Since(startAt).Round(time.Millisecond))
	log.Printf("结果文件: %s | 失败日志: %s", store.JSONLPath(), store.FailedPath())
	return res
}

func loadCombinedSeen(ctx context.Context, store *storage.Store, sqliteStore *storage.SQLiteStore) (map[string]struct{}, error) {
	seen, err := store.LoadSeenURLs()
	if err != nil {
		return nil, err
	}
	if sqliteStore != nil {
		dbSeen, err := sqliteStore.LoadSeenURLs(ctx)
		if err != nil {
			return nil, err
		}
		for u := range dbSeen {
			seen[u] = struct{}{}
		}
	}
	return seen, nil
}

func loadCombinedFailed(ctx context.Context, store *storage.Store, sqliteStore *storage.SQLiteStore, seen map[string]struct{}) ([]string, error) {
	dedup := make(map[string]struct{})
	var out []string

	if sqliteStore != nil {
		dbFailed, err := sqliteStore.LoadFailedURLs(ctx, seen)
		if err != nil {
			return nil, err
		}
		for _, u := range dbFailed {
			if _, ok := dedup[u]; !ok {
				dedup[u] = struct{}{}
				out = append(out, u)
			}
		}
	}

	jsonlFailed, err := store.LoadFailedURLs(seen)
	if err != nil {
		return nil, err
	}
	for _, u := range jsonlFailed {
		if _, ok := dedup[u]; !ok {
			dedup[u] = struct{}{}
			out = append(out, u)
		}
	}
	return out, nil
}

func displayAddr(addr string) string {
	if len(addr) > 0 && addr[0] == ':' {
		return "127.0.0.1" + addr
	}
	return addr
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
