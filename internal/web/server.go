package web

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"btsj-crawler/internal/crawler"
	"btsj-crawler/internal/model"
	"btsj-crawler/internal/storage"
)

//go:embed templates/*.html static/*
var embeddedFS embed.FS

// Config 定义 Web 服务所需参数与依赖。
type Config struct {
	Store      *storage.SQLiteStore
	HTTPClient *crawler.Client
	TorrentDir string
	BTTimeout  time.Duration
}

// Server 提供首页列表、搜索、详情页与种子文件下载接口。
type Server struct {
	store      *storage.SQLiteStore
	httpClient *crawler.Client
	torrentDir string
	btTimeout  time.Duration

	dlMu       sync.Mutex
	downloader *crawler.TorrentDownloader
	dlSem      chan struct{} // 限制同时进行的 DHT/缓存种子下载并发度

	inflightMu sync.Mutex
	inflight   map[int64]*inflightDownload // 同 torrentID 并发下载合并

	metaMu       sync.RWMutex
	metaCachedAt time.Time
	cachedStats  storage.DBStats
	cachedCats   []string

	indexTmpl *template.Template
	movieTmpl *template.Template
	errorTmpl *template.Template
	staticFS  http.Handler
}

type inflightDownload struct {
	done chan struct{}
	path string
	err  error
}

const (
	webMetaCacheTTL   = 15 * time.Second
	maxConcurrentDLs  = 3
)

// 预置筛选选项
var (
	primaryCategories = []string{
		"动作片", "战争片", "犯罪片", "悬疑片", "爱情片",
		"喜剧片", "恐怖片", "灾难片", "科幻片", "动画片", "剧情片",
	}
	regionOptions = []string{
		"内地", "美国", "香港", "台湾", "日本",
		"韩国", "英国", "泰国", "法国", "德国", "印度",
	}
	ratingOptions = []struct {
		Value float64
		Label string
	}{
		{5, "豆瓣5分以上"},
		{6, "豆瓣6分以上"},
		{7, "豆瓣7分以上"},
		{8, "豆瓣8分以上"},
		{9, "豆瓣9分以上"},
	}
	sortOptions = []struct {
		Value string
		Label string
	}{
		{"updated", "更新时间"},
		{"added", "添加时间"},
		{"rating", "豆瓣评分"},
	}
)

type filterGroup struct {
	Categories []string
	Regions    []string
	Years      []int
	Ratings    []struct {
		Value float64
		Label string
	}
	Sorts []struct {
		Value string
		Label string
	}
}

func buildQueryURL(q storage.MovieListQuery, page int) string {
	v := url.Values{}
	if q.Keyword != "" {
		v.Set("q", q.Keyword)
	}
	if q.Category != "" {
		v.Set("category", q.Category)
	}
	if q.Region != "" {
		v.Set("region", q.Region)
	}
	if q.Year > 0 {
		v.Set("year", strconv.Itoa(q.Year))
	}
	if q.MinRating > 0 {
		v.Set("rating", strconv.FormatFloat(q.MinRating, 'f', -1, 64))
	}
	if q.Sort != "" && q.Sort != "updated" {
		v.Set("sort", q.Sort)
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	if enc := v.Encode(); enc != "" {
		return "/?" + enc
	}
	return "/"
}

// NewServer 初始化模板与路由。
func NewServer(cfg Config) (*Server, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("sqlite store is required for web server")
	}
	if cfg.BTTimeout <= 0 {
		cfg.BTTimeout = 20 * time.Second
	}

	funcMap := template.FuncMap{
		"join": strings.Join,
		"add":  func(a, b int) int { return a + b },
		"sub":  func(a, b int) int { return a - b },
		"safeURL": func(raw string) bool {
			l := strings.ToLower(strings.TrimSpace(raw))
			return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
		},
		"safeMagnet": func(raw string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "magnet:?")
		},
		"formatTime": func(t time.Time) string {
			if t.IsZero() {
				return "-"
			}
			return t.Local().Format("2006-01-02 15:04")
		},
		"shortTime": func(raw string) string {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				return t.Local().Format("01-02 15:04")
			}
			if len(raw) >= 10 {
				return raw[:10]
			}
			return raw
		},
		"pageURL": func(q storage.MovieListQuery, page int) string {
			return buildQueryURL(q, page)
		},
		"withCategory": func(q storage.MovieListQuery, cat string) string {
			q.Category = cat
			return buildQueryURL(q, 1)
		},
		"withRegion": func(q storage.MovieListQuery, reg string) string {
			q.Region = reg
			return buildQueryURL(q, 1)
		},
		"withYear": func(q storage.MovieListQuery, year int) string {
			q.Year = year
			return buildQueryURL(q, 1)
		},
		"withRating": func(q storage.MovieListQuery, minR float64) string {
			q.MinRating = minR
			return buildQueryURL(q, 1)
		},
		"withSort": func(q storage.MovieListQuery, sort string) string {
			q.Sort = sort
			return buildQueryURL(q, 1)
		},
		"hasActiveFilter": func(q storage.MovieListQuery) bool {
			return q.Category != "" || q.Region != "" || q.Year > 0 || q.MinRating > 0
		},
		"hasAnyQuery": func(q storage.MovieListQuery) bool {
			return q.Keyword != "" || q.Category != "" || q.Region != "" || q.Year > 0 || q.MinRating > 0
		},
	}

	parsePage := func(name string) (*template.Template, error) {
		return template.New("layout").Funcs(funcMap).ParseFS(embeddedFS, "templates/layout.html", "templates/"+name)
	}

	indexTmpl, err := parsePage("index.html")
	if err != nil {
		return nil, err
	}
	movieTmpl, err := parsePage("movie.html")
	if err != nil {
		return nil, err
	}
	errorTmpl, err := parsePage("error.html")
	if err != nil {
		return nil, err
	}

	subStatic, err := fs.Sub(embeddedFS, "static")
	if err != nil {
		return nil, err
	}

	return &Server{
		store:      cfg.Store,
		httpClient: cfg.HTTPClient,
		torrentDir: cfg.TorrentDir,
		btTimeout:  cfg.BTTimeout,
		dlSem:      make(chan struct{}, maxConcurrentDLs),
		inflight:   make(map[int64]*inflightDownload),
		indexTmpl:  indexTmpl,
		movieTmpl:  movieTmpl,
		errorTmpl:  errorTmpl,
		staticFS:   http.StripPrefix("/static/", http.FileServer(http.FS(subStatic))),
	}, nil
}

// Routes 返回注册好路由的 HTTP Handler。
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /movie/{hash}", s.handleMovie)
	mux.HandleFunc("GET /download/{id}", s.handleDownload)
	mux.Handle("GET /static/", s.staticFS)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// Close 释放内部懒加载创建的下载器（若由 Server 自行初始化）。
func (s *Server) Close() {
	s.dlMu.Lock()
	dl := s.downloader
	s.downloader = nil
	s.dlMu.Unlock()
	if dl != nil {
		dl.Close()
	}
}

func (s *Server) ensureDownloader() (*crawler.TorrentDownloader, error) {
	s.dlMu.Lock()
	defer s.dlMu.Unlock()
	if s.downloader != nil {
		return s.downloader, nil
	}
	if s.torrentDir == "" {
		return nil, fmt.Errorf("torrent directory not configured")
	}
	hc := s.httpClient
	if hc == nil {
		hc = crawler.NewClient(15*time.Second, 0, 2)
	}
	dl, err := crawler.NewTorrentDownloader(hc, s.torrentDir, s.btTimeout)
	if err != nil {
		return nil, err
	}
	s.downloader = dl
	return dl, nil
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	qp := r.URL.Query()
	page, _ := strconv.Atoi(qp.Get("page"))
	if page <= 0 {
		page = 1
	}

	sortBy := normalizeSort(qp.Get("sort"))
	yearVal, _ := strconv.Atoi(strings.TrimSpace(qp.Get("year")))
	if yearVal < 0 {
		yearVal = 0
	}
	minRating, _ := strconv.ParseFloat(strings.TrimSpace(qp.Get("rating")), 64)
	if minRating < 0 {
		minRating = 0
	}

	query := storage.MovieListQuery{
		Keyword:   strings.TrimSpace(qp.Get("q")),
		Category:  strings.TrimSpace(qp.Get("category")),
		Region:    strings.TrimSpace(qp.Get("region")),
		Year:      yearVal,
		MinRating: minRating,
		Sort:      sortBy,
		Page:      page,
		PageSize:  30,
	}

	items, total, err := s.store.ListMovies(ctx, query)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "查询失败", err.Error(), "", "/")
		return
	}
	stats, dbCats := s.getCachedMeta(ctx)

	totalPages := (total + query.PageSize - 1) / query.PageSize
	if totalPages == 0 {
		totalPages = 1
	}
	pageNumbers := buildPageNumbers(query.Page, totalPages)

	data := struct {
		Query       storage.MovieListQuery
		Filters     filterGroup
		Stats       storage.DBStats
		Items       []storage.MovieListItem
		Total       int
		TotalPages  int
		PageNumbers []int
	}{
		Query:       query,
		Filters:     buildFilterGroup(dbCats),
		Stats:       stats,
		Items:       items,
		Total:       total,
		TotalPages:  totalPages,
		PageNumbers: pageNumbers,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.indexTmpl.ExecuteTemplate(w, "layout", data); err != nil {
		log.Printf("[web] render index err: %v", err)
	}
}

func (s *Server) getCachedMeta(ctx context.Context) (storage.DBStats, []string) {
	s.metaMu.RLock()
	if !s.metaCachedAt.IsZero() && time.Since(s.metaCachedAt) < webMetaCacheTTL {
		st, cats := s.cachedStats, s.cachedCats
		s.metaMu.RUnlock()
		return st, cats
	}
	s.metaMu.RUnlock()

	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if !s.metaCachedAt.IsZero() && time.Since(s.metaCachedAt) < webMetaCacheTTL {
		return s.cachedStats, s.cachedCats
	}

	st, err := s.store.Stats(ctx)
	if err != nil {
		log.Printf("[web] stats err: %v", err)
	}
	cats, err := s.store.ListCategories(ctx)
	if err != nil {
		log.Printf("[web] list categories err: %v", err)
	}
	s.cachedStats = st
	s.cachedCats = cats
	s.metaCachedAt = time.Now()
	return st, cats
}

// InvalidateMetaCache 主动使统计与分类缓存失效，便于采集完成或下载完种子后立即反映最新数字。
func (s *Server) InvalidateMetaCache() {
	s.metaMu.Lock()
	s.metaCachedAt = time.Time{}
	s.metaMu.Unlock()
}

func normalizeSort(raw string) string {
	switch strings.TrimSpace(raw) {
	case "added", "created":
		return "added"
	case "rating":
		return "rating"
	case "updated", "latest", "publish", "":
		return "updated"
	default:
		return "updated"
	}
}

func buildFilterGroup(dbCats []string) filterGroup {
	cats := make([]string, 0, len(primaryCategories)+len(dbCats))
	seen := make(map[string]struct{}, len(primaryCategories)+len(dbCats))
	for _, c := range primaryCategories {
		cats = append(cats, c)
		seen[c] = struct{}{}
	}
	for _, c := range dbCats {
		if _, ok := seen[c]; !ok && c != "" {
			cats = append(cats, c)
			seen[c] = struct{}{}
		}
	}

	maxYear := time.Now().Year()
	if maxYear < 2026 {
		maxYear = 2026
	}
	years := make([]int, 0, maxYear-2001+1)
	for y := maxYear; y >= 2001; y-- {
		years = append(years, y)
	}

	return filterGroup{
		Categories: cats,
		Regions:    regionOptions,
		Years:      years,
		Ratings:    ratingOptions,
		Sorts:      sortOptions,
	}
}

var reInfoHash40 = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (s *Server) handleMovie(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(strings.TrimSpace(r.PathValue("hash")))
	if !reInfoHash40.MatchString(hash) {
		s.renderError(w, http.StatusBadRequest, "无效参数", "详情页仅支持 40 位十六进制种子 InfoHash", "", "/")
		return
	}

	movie, err := s.store.GetMovieDetailByHash(r.Context(), hash)
	if errors.Is(err, sql.ErrNoRows) {
		s.renderError(w, http.StatusNotFound, "未找到影片", "数据库中不存在该种子对应的影片记录", "", "/")
		return
	}
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "读取失败", err.Error(), "", "/")
		return
	}

	data := struct {
		Query       storage.MovieListQuery
		Movie       *model.Movie
		CurrentHash string
	}{
		Query:       storage.MovieListQuery{Sort: "updated"},
		Movie:       movie,
		CurrentHash: hash,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.movieTmpl.ExecuteTemplate(w, "layout", data); err != nil {
		log.Printf("[web] render movie err: %v", err)
	}
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	torrentID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || torrentID <= 0 {
		s.renderError(w, http.StatusBadRequest, "无效参数", "种子 ID 不合法", "", "/")
		return
	}

	rec, err := s.store.GetTorrentForDownload(r.Context(), torrentID)
	if errors.Is(err, sql.ErrNoRows) {
		s.renderError(w, http.StatusNotFound, "未找到种子", "数据库中不存在该种子记录", "", "/")
		return
	}
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "查询失败", err.Error(), "", "/")
		return
	}

	backURL := "/"
	if h := strings.ToLower(strings.TrimSpace(rec.Torrent.InfoHash)); h != "" {
		backURL = "/movie/" + h
	} else if rec.PrimaryHash != "" {
		backURL = "/movie/" + rec.PrimaryHash
	}
	filePath := rec.Torrent.TorrentFile

	// 1. 本地已有合法 .torrent 文件则直接返回
	if filePath != "" && crawler.IsValidTorrentFile(filePath) {
		s.serveTorrentFile(w, r, filePath, crawler.BuildTorrentFilename(&rec.Movie, &rec.Torrent))
		return
	}

	// 2. 没有本地文件时，若有磁力/InfoHash 则按需实时抓取生成（合并同 ID 并发请求并限制总并发数）
	if rec.Torrent.Magnet == "" && rec.Torrent.InfoHash == "" {
		s.renderError(w, http.StatusNotFound, "暂无可用种子", "该条目未解析出磁力链接或本地种子文件。", "", backURL)
		return
	}

	savedPath, err := s.fetchTorrentWithCoalescing(r.Context(), torrentID, rec)
	if err != nil {
		status := http.StatusGatewayTimeout
		msg := fmt.Sprintf("缓存镜像或 DHT 元数据拉取超时（%v），建议直接复制磁力链接使用迅雷/qBittorrent 下载。", err)
		if errors.Is(err, errDownloaderUnavailable) {
			status = http.StatusServiceUnavailable
			msg = err.Error()
		}
		s.renderError(w, status, "种子实时生成失败", msg, rec.Torrent.Magnet, backURL)
		return
	}
	s.InvalidateMetaCache()
	s.serveTorrentFile(w, r, savedPath, crawler.BuildTorrentFilename(&rec.Movie, &rec.Torrent))
}

var errDownloaderUnavailable = errors.New("downloader unavailable")

func (s *Server) fetchTorrentWithCoalescing(ctx context.Context, torrentID int64, rec *storage.TorrentDownloadRecord) (string, error) {
	s.inflightMu.Lock()
	if in, ok := s.inflight[torrentID]; ok {
		s.inflightMu.Unlock()
		select {
		case <-in.done:
			return in.path, in.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	in := &inflightDownload{done: make(chan struct{})}
	s.inflight[torrentID] = in
	s.inflightMu.Unlock()

	defer func() {
		s.inflightMu.Lock()
		delete(s.inflight, torrentID)
		s.inflightMu.Unlock()
		close(in.done)
	}()

	select {
	case s.dlSem <- struct{}{}:
		defer func() { <-s.dlSem }()
	case <-ctx.Done():
		in.err = ctx.Err()
		return "", in.err
	}

	dl, err := s.ensureDownloader()
	if err != nil {
		in.err = fmt.Errorf("%w: %v", errDownloaderUnavailable, err)
		return "", in.err
	}

	dlCtx, cancel := context.WithTimeout(ctx, s.btTimeout+10*time.Second)
	defer cancel()

	savedPath, srcURL, err := dl.DownloadTorrent(dlCtx, &rec.Movie, &rec.Torrent)
	if err != nil {
		_ = s.store.UpdateTorrentFile(context.Background(), torrentID, "", "", err.Error())
		in.err = err
		return "", err
	}

	if err := s.store.UpdateTorrentFile(context.Background(), torrentID, srcURL, savedPath, ""); err != nil {
		log.Printf("[web] update torrent file db err: %v", err)
	}
	in.path = savedPath
	return savedPath, nil
}

func (s *Server) serveTorrentFile(w http.ResponseWriter, r *http.Request, filePath, downloadName string) {
	cleanPath := filepath.Clean(filePath)
	f, err := os.Open(cleanPath)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "文件不存在", "无法读取本地种子文件。", "", "/")
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		s.renderError(w, http.StatusNotFound, "文件无效", "种子路径无效。", "", "/")
		return
	}

	if downloadName == "" {
		downloadName = filepath.Base(cleanPath)
	}
	asciiFallback := "torrent_" + filepath.Base(cleanPath)
	if len(asciiFallback) > 80 {
		asciiFallback = "download.torrent"
	}
	encodedName := url.PathEscape(downloadName)
	w.Header().Set("Content-Type", "application/x-bittorrent")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFallback, encodedName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, downloadName, info.ModTime(), f)
}

func (s *Server) renderError(w http.ResponseWriter, status int, title, message, magnet, backURL string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	data := struct {
		Query   storage.MovieListQuery
		Status  int
		Title   string
		Message string
		Magnet  string
		BackURL string
	}{
		Query:   storage.MovieListQuery{Sort: "updated"},
		Status:  status,
		Title:   title,
		Message: message,
		Magnet:  magnet,
		BackURL: backURL,
	}
	if err := s.errorTmpl.ExecuteTemplate(w, "layout", data); err != nil {
		log.Printf("[web] render error err: %v", err)
	}
}

func buildPageNumbers(current, total int) []int {
	start := current - 3
	if start < 1 {
		start = 1
	}
	end := start + 6
	if end > total {
		end = total
		start = end - 6
		if start < 1 {
			start = 1
		}
	}
	nums := make([]int, 0, end-start+1)
	for i := start; i <= end; i++ {
		nums = append(nums, i)
	}
	return nums
}
