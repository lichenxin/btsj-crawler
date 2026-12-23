package storage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"btsj-crawler/internal/model"
)

func TestSQLiteStore_SaveQueryAndPreserveTorrentFile(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer st.Close()

	m1 := &model.Movie{
		PostID:       "174761",
		URL:          "https://www.btsj6.com/subject/i0mta2o.html",
		Title:        "罗摩衍那：传奇崛起-HD1080P",
		Category:     "动作片",
		PublishDate:  "2026-12-21",
		DoubanRating: "8.5",
		Directors:    []string{"涅提·蒂瓦里"},
		Stars:        []string{"兰比尔·卡普尔"},
		Aliases:      []string{"Ramayana"},
		RawInfo:      map[string]string{"语言": "印地语"},
		Synopsis:     "神魔大战故事。",
		Torrents: []model.TorrentItem{
			{
				Tag:         "1080P种子",
				Name:        "罗摩衍那.mp4",
				DownPageURL: "https://www.btsj6.com/down.php?abc",
				Magnet:      "magnet:?xt=urn:btih:49771042D6A7367A54F6F608749EB306601C5F46",
				InfoHash:    "49771042d6a7367a54f6f608749eb306601c5f46",
				Trackers:    []string{"http://t1.com/announce"},
				TorrentURL:  "https://itorrents.net/torrent/49771042D6A7367A54F6F608749EB306601C5F46.torrent",
				TorrentFile: "/tmp/local_1080p.torrent",
			},
		},
		CrawledAt: time.Now().UTC(),
	}

	if err := st.SaveMovie(ctx, m1); err != nil {
		t.Fatalf("SaveMovie 1 failed: %v", err)
	}

	// 再次保存同 URL 但本次未携带 TorrentFile（模拟不带 --download 刷新），应保留旧文件路径
	m1Refresh := *m1
	m1Refresh.Torrents = []model.TorrentItem{
		{
			Tag:         "1080P种子",
			Name:        "罗摩衍那.mp4",
			DownPageURL: "https://www.btsj6.com/down.php?abc",
			Magnet:      "magnet:?xt=urn:btih:49771042D6A7367A54F6F608749EB306601C5F46",
			InfoHash:    "49771042d6a7367a54f6f608749eb306601c5f46",
		},
	}
	if err := st.SaveMovie(ctx, &m1Refresh); err != nil {
		t.Fatalf("SaveMovie 2 failed: %v", err)
	}

	items, total, err := st.ListMovies(ctx, MovieListQuery{Keyword: "罗摩", Page: 1, PageSize: 10})
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("ListMovies got total=%d len=%d err=%v", total, len(items), err)
	}
	if !items[0].HasMagnet || !items[0].HasTorrentFile || items[0].DoubanRating != "8.5" {
		t.Fatalf("unexpected item: %+v", items[0])
	}

	detail, err := st.GetMovieDetail(ctx, items[0].ID)
	if err != nil {
		t.Fatalf("GetMovieDetail failed: %v", err)
	}
	if len(detail.Torrents) != 1 || detail.Torrents[0].TorrentFile != "/tmp/local_1080p.torrent" {
		t.Fatalf("expected preserved torrent_file, got %+v", detail.Torrents)
	}

	dlRec, err := st.GetTorrentForDownload(ctx, detail.Torrents[0].ID)
	if err != nil {
		t.Fatalf("GetTorrentForDownload failed: %v", err)
	}
	if dlRec.Torrent.TorrentFile != "/tmp/local_1080p.torrent" || dlRec.Movie.PostID != "174761" {
		t.Fatalf("unexpected download rec: %+v", dlRec)
	}

	// 测试失败队列与成功后自动清理
	m2URL := "https://www.btsj6.com/subject/fail1.html"
	if err := st.MarkFailed(ctx, model.FailedRecord{URL: m2URL, Error: "timeout"}); err != nil {
		t.Fatalf("MarkFailed 1 failed: %v", err)
	}
	if err := st.MarkFailed(ctx, model.FailedRecord{URL: m2URL, Error: "502"}); err != nil {
		t.Fatalf("MarkFailed 2 failed: %v", err)
	}
	seen, err := st.LoadSeenURLs(ctx)
	if err != nil {
		t.Fatalf("LoadSeenURLs failed: %v", err)
	}
	failedList, err := st.LoadFailedURLs(ctx, seen)
	if err != nil || len(failedList) != 1 || failedList[0] != m2URL {
		t.Fatalf("LoadFailedURLs got %v err=%v", failedList, err)
	}

	if err := st.SaveMovie(ctx, &model.Movie{
		PostID:    "999",
		URL:       m2URL,
		Title:     "恢复成功片",
		CrawledAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveMovie m2 failed: %v", err)
	}
	stats, err := st.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats failed: %v", err)
	}
	if stats.Movies != 2 || stats.FailedPending != 0 || stats.Torrents != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestSQLiteStore_ImportJSONLAndCrawlRun(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	jsonlPath := filepath.Join(dir, "torrents.jsonl")
	content := `{"post_id":"10","url":"https://www.btsj6.com/subject/a.html","title":"电影A","category":"科幻片","torrents":[{"tag":"1080P","name":"A.mp4","magnet":"magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","info_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}` + "\n"
	if err := os.WriteFile(jsonlPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := OpenSQLite(filepath.Join(dir, "import.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	n, err := st.ImportJSONL(ctx, jsonlPath)
	if err != nil || n != 1 {
		t.Fatalf("ImportJSONL n=%d err=%v", n, err)
	}
	if err := st.RecordCrawlRun(ctx, CrawlRunRecord{
		CycleNo:    1,
		StartedAt:  time.Now().UTC(),
		FinishedAt: time.Now().UTC(),
		Discovered: 1,
		NewMovies:  1,
		OKCount:    1,
	}); err != nil {
		t.Fatalf("RecordCrawlRun failed: %v", err)
	}

	cats, err := st.ListCategories(ctx)
	if err != nil || len(cats) != 1 || cats[0] != "科幻片" {
		t.Fatalf("ListCategories got %v err=%v", cats, err)
	}
}

func TestSQLiteStore_FiltersSortAndYearMigration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// 模拟无 year 列的旧库
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`
CREATE TABLE movies (
	id INTEGER PRIMARY KEY, post_id TEXT, url TEXT NOT NULL UNIQUE, title TEXT NOT NULL,
	category TEXT, source TEXT, publish_date TEXT, douban_url TEXT, douban_rating REAL, poster_url TEXT,
	directors TEXT NOT NULL DEFAULT '[]', writers TEXT NOT NULL DEFAULT '[]', stars TEXT NOT NULL DEFAULT '[]',
	genres TEXT NOT NULL DEFAULT '[]', regions TEXT NOT NULL DEFAULT '[]', languages TEXT NOT NULL DEFAULT '[]',
	release_date TEXT, runtime TEXT, season TEXT, episodes TEXT, aliases TEXT NOT NULL DEFAULT '[]', imdb_id TEXT,
	raw_info TEXT NOT NULL DEFAULT '{}', synopsis TEXT, screenshots TEXT NOT NULL DEFAULT '[]',
	torrent_count INTEGER NOT NULL DEFAULT 0, crawled_at TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
INSERT INTO movies (post_id, url, title, category, publish_date, douban_rating, regions, release_date, crawled_at, created_at, updated_at)
VALUES ('1', 'https://www.btsj6.com/subject/1.html', '旧片内地', '剧情片', '2020-05-01', 7.2, '["中国大陆"]', '2019-10-01(中国大陆)', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
CREATE TABLE torrents (
	id INTEGER PRIMARY KEY, movie_id INTEGER NOT NULL, tag TEXT, name TEXT NOT NULL,
	down_page_url TEXT, magnet TEXT, info_hash TEXT, trackers TEXT NOT NULL DEFAULT '[]',
	torrent_url TEXT, torrent_file TEXT, magnet_error TEXT, download_error TEXT,
	crawled_at TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
INSERT INTO torrents (movie_id, tag, name, magnet, info_hash, crawled_at, created_at, updated_at)
VALUES (1, '1080P', 'old.mp4', 'magnet:?xt=urn:btih:1111111111111111111111111111111111111111', '1111111111111111111111111111111111111111', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`)
	if err != nil {
		t.Fatal(err)
	}
	rawDB.Close()

	st, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite migrate failed: %v", err)
	}
	defer st.Close()

	// 再插入 2 部用于组合筛选与排序
	if err := st.SaveMovie(ctx, &model.Movie{
		PostID:       "2",
		URL:          "https://www.btsj6.com/subject/2.html",
		Title:        "印度大片2026",
		Category:     "动作片",
		Regions:      []string{"印度"},
		ReleaseDate:  "2026-11-05(印度)",
		DoubanRating: "8.8",
		Torrents: []model.TorrentItem{
			{Tag: "1080P", Name: "ind.mp4", Magnet: "magnet:?xt=urn:btih:2222222222222222222222222222222222222222", InfoHash: "2222222222222222222222222222222222222222"},
		},
		CrawledAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMovie(ctx, &model.Movie{
		PostID:       "3",
		URL:          "https://www.btsj6.com/subject/3.html",
		Title:        "美国低分动作",
		Category:     "动作片",
		Regions:      []string{"美国"},
		PublishDate:  "2026-02-01",
		DoubanRating: "5.4",
		Torrents: []model.TorrentItem{
			{Tag: "1080P", Name: "us.mp4", Magnet: "magnet:?xt=urn:btih:3333333333333333333333333333333333333333", InfoHash: "3333333333333333333333333333333333333333"},
		},
		CrawledAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 回填尚未计算 year 的旧库并校验 primary_hash 自动回填与索引去重
	items, total, err := st.ListMovies(ctx, MovieListQuery{Region: "内地", Year: 2019})
	if err != nil || total != 1 || items[0].Title != "旧片内地" || items[0].PrimaryHash != "1111111111111111111111111111111111111111" {
		t.Fatalf("region+year filter failed: total=%d items=%+v err=%v", total, items, err)
	}

	// 验证类别 + 年份 + 最低评分
	items, total, err = st.ListMovies(ctx, MovieListQuery{Category: "动作片", Year: 2026, MinRating: 8})
	if err != nil || total != 1 || items[0].Title != "印度大片2026" {
		t.Fatalf("cat+year+rating filter failed: total=%d items=%+v err=%v", total, items, err)
	}

	// 验证按评分排序（默认更新时间放最后测试对比）
	items, total, err = st.ListMovies(ctx, MovieListQuery{Sort: "rating"})
	if err != nil || total != 3 || items[0].Title != "印度大片2026" || items[2].Title != "美国低分动作" {
		t.Fatalf("rating sort failed: total=%d items=%+v err=%v", total, items, err)
	}
	if items[0].PrimaryHash != "2222222222222222222222222222222222222222" {
		t.Fatalf("expected PrimaryHash populated, got %q", items[0].PrimaryHash)
	}
	byHash, err := st.GetMovieDetailByHash(ctx, "2222222222222222222222222222222222222222")
	if err != nil || byHash.Title != "印度大片2026" {
		t.Fatalf("GetMovieDetailByHash failed: m=%+v err=%v", byHash, err)
	}
}

func TestSQLiteStore_TorrentDeduplicationAndMerge(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "dedup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hashA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hashB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	// 1. 电影1 入库种子 A
	if err := st.SaveMovie(ctx, &model.Movie{
		PostID: "101",
		URL:    "https://www.btsj6.com/subject/101.html",
		Title:  "电影1",
		Torrents: []model.TorrentItem{
			{
				Tag:         "1080P",
				Name:        "movie1.mp4",
				DownPageURL: "https://www.btsj6.com/down.php?101",
				Magnet:      "magnet:?xt=urn:btih:" + hashA,
				InfoHash:    hashA,
				TorrentFile: "/tmp/a.torrent",
			},
		},
		CrawledAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 电影1 刷新仅传回新种子 B（模拟种子 A 被跳过采集），旧种子 A 应保留且 torrent_count=2
	if err := st.SaveMovie(ctx, &model.Movie{
		PostID: "101",
		URL:    "https://www.btsj6.com/subject/101.html",
		Title:  "电影1",
		Torrents: []model.TorrentItem{
			{
				Tag:         "2160P",
				Name:        "movie1-4k.mp4",
				DownPageURL: "https://www.btsj6.com/down.php?101b",
				Magnet:      "magnet:?xt=urn:btih:" + hashB,
				InfoHash:    hashB,
			},
		},
		CrawledAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	m1, err := st.GetMovieDetail(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1.Torrents) != 2 || m1.Torrents[0].TorrentFile != "/tmp/a.torrent" {
		t.Fatalf("expected 2 merged torrents preserving a.torrent, got %+v", m1.Torrents)
	}

	// 3. 电影2 尝试写入与电影1相同的 hashA，应被全局去重跳过
	if err := st.SaveMovie(ctx, &model.Movie{
		PostID: "102",
		URL:    "https://www.btsj6.com/subject/102.html",
		Title:  "电影2（重复种子）",
		Torrents: []model.TorrentItem{
			{
				Tag:      "1080P",
				Name:     "dup.mp4",
				Magnet:   "magnet:?xt=urn:btih:" + hashA,
				InfoHash: hashA,
			},
		},
		CrawledAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	m2, err := st.GetMovieDetail(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Torrents) != 0 {
		t.Fatalf("expected 0 torrents on m2 due to global dedup, got %+v", m2.Torrents)
	}

	keys, err := st.LoadExistingTorrentKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["ih:"+hashA]; !ok {
		t.Errorf("missing ih:%s in LoadExistingTorrentKeys", hashA)
	}
	if _, ok := keys["dp:https://www.btsj6.com/down.php?101b"]; !ok {
		t.Errorf("missing dp key for 101b")
	}
}

func BenchmarkSQLiteStore_SaveMovie(b *testing.B) {
	ctx := context.Background()
	st, err := OpenSQLite(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()

	// 先预置 1000 部历史电影，校验新增写入不随全表增大而出现 O(N^2) 退化
	for i := 0; i < 1000; i++ {
		h := fmt.Sprintf("%040x", i+1)
		if err := st.SaveMovie(ctx, &model.Movie{
			PostID: fmt.Sprintf("%d", i+1),
			URL:    fmt.Sprintf("https://www.btsj6.com/subject/pre-%d.html", i+1),
			Title:  fmt.Sprintf("Pre Movie %d", i+1),
			Torrents: []model.TorrentItem{
				{Tag: "1080P", Name: "pre.mp4", Magnet: "magnet:?xt=urn:btih:" + h, InfoHash: h},
			},
			CrawledAt: time.Now().UTC(),
		}); err != nil {
			b.Fatal(err)
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h := fmt.Sprintf("%040x", 100000+i)
		if err := st.SaveMovie(ctx, &model.Movie{
			PostID: fmt.Sprintf("%d", 100000+i),
			URL:    fmt.Sprintf("https://www.btsj6.com/subject/bench-%d.html", i),
			Title:  fmt.Sprintf("Bench Movie %d", i),
			Torrents: []model.TorrentItem{
				{Tag: "1080P", Name: "bench.mp4", Magnet: "magnet:?xt=urn:btih:" + h, InfoHash: h},
			},
			CrawledAt: time.Now().UTC(),
		}); err != nil {
			b.Fatal(err)
		}
	}
}
