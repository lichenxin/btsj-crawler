package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"btsj-crawler/internal/model"
	"btsj-crawler/internal/storage"
)

func setupTestWebServer(t *testing.T) (*Server, *storage.SQLiteStore, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.OpenSQLite(filepath.Join(dir, "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	validTorrent := filepath.Join(dir, "sample.torrent")
	// 合法的最小 bencode 种子文件
	torrentBytes := []byte("d4:infod4:name4:test12:piece lengthi16384e6:pieces20:12345678901234567890ee")
	if err := os.WriteFile(validTorrent, torrentBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	err = st.SaveMovie(context.Background(), &model.Movie{
		PostID:       "174761",
		URL:          "https://www.btsj6.com/subject/i0mta2o.html",
		Title:        "罗摩衍那：传奇崛起-HD1080P",
		Category:     "动作片",
		Regions:      []string{"印度"},
		ReleaseDate:  "2026-11-05(印度)",
		PublishDate:  "2026-12-21",
		DoubanRating: "8.5",
		Directors:    []string{"涅提·蒂瓦里"},
		Synopsis:     "神魔大战测试简介。",
		Torrents: []model.TorrentItem{
			{
				Tag:         "1080P种子",
				Name:        "罗摩衍那.1080P.mp4",
				DownPageURL: "https://www.btsj6.com/down.php?abc",
				Magnet:      "magnet:?xt=urn:btih:49771042d6a7367a54f6f608749eb306601c5f46",
				InfoHash:    "49771042d6a7367a54f6f608749eb306601c5f46",
				TorrentFile: validTorrent,
			},
		},
		CrawledAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.SaveMovie(context.Background(), &model.Movie{
		PostID:       "174762",
		URL:          "https://www.btsj6.com/subject/second.html",
		Title:        "内地喜剧2025",
		Category:     "喜剧片",
		Regions:      []string{"中国大陆"},
		ReleaseDate:  "2025-01-29(中国大陆)",
		DoubanRating: "6.4",
		Torrents: []model.TorrentItem{
			{
				Tag:      "1080P种子",
				Name:     "内地喜剧2025.mp4",
				Magnet:   "magnet:?xt=urn:btih:5555555555555555555555555555555555555555",
				InfoHash: "5555555555555555555555555555555555555555",
			},
		},
		CrawledAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(Config{
		Store:      st,
		TorrentDir: dir,
		BTTimeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv, st, dir
}

func TestWebServer_IndexSearchDetailAndDownload(t *testing.T) {
	srv, _, _ := setupTestWebServer(t)
	handler := srv.Routes()

	// 1. 首页
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "罗摩衍那：传奇崛起") || !strings.Contains(rec.Body.String(), "/movie/49771042d6a7367a54f6f608749eb306601c5f46") {
		t.Errorf("GET / missing movie title or hash detail link")
	}

	// 2. 搜索命中与未命中
	req = httptest.NewRequest(http.MethodGet, "/?q=涅提", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "罗摩衍那") {
		t.Errorf("search by director failed: code=%d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/?q=不存在的片名XYZ", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "暂无符合条件的影片数据") {
		t.Errorf("empty search failed: code=%d", rec.Code)
	}

	// 3. 详情页（严格使用种子 info_hash）
	req = httptest.NewRequest(http.MethodGet, "/movie/49771042d6a7367a54f6f608749eb306601c5f46", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /movie/{hash} status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "/download/1") || !strings.Contains(body, "49771042d6a7367a54f6f608749eb306601c5f46") {
		t.Errorf("detail page missing download link or infohash")
	}
	if strings.Contains(body, "原下载页") || strings.Contains(body, "查看原站页面") || strings.Contains(body, "豆瓣页面") || strings.Contains(body, "打开磁力") {
		t.Errorf("detail page should not contain external page links or open magnet button")
	}
	if !strings.Contains(body, "种子资源库") || strings.Contains(body, "BT 世界网本地采集库") {
		t.Errorf("footer text mismatch")
	}

	// 非 hash 路由（旧数字 ID）应拒绝返回 400
	req = httptest.NewRequest(http.MethodGet, "/movie/1", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("GET /movie/1 status = %d, want 400", rec.Code)
	}

	// 4. 下载本地种子文件
	req = httptest.NewRequest(http.MethodGet, "/download/1", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /download/1 status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-bittorrent" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if !strings.HasPrefix(rec.Body.String(), "d4:info") {
		t.Errorf("unexpected torrent body: %q", rec.Body.String())
	}

	// 5. 不存在的种子返回 404
	req = httptest.NewRequest(http.MethodGet, "/download/999", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /download/999 status = %d, want 404", rec.Code)
	}

	// 6. 筛选面板与多条件筛选（类型 + 地区 + 年份 + 评分 + 排序）
	req = httptest.NewRequest(http.MethodGet, "/?category=%E5%96%9C%E5%89%A7%E7%89%87&region=%E5%86%85%E5%9C%B0&year=2025&rating=6&sort=added", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered GET status = %d", rec.Code)
	}
	fbody := rec.Body.String()
	if !strings.Contains(fbody, "内地喜剧2025") || strings.Contains(fbody, "罗摩衍那：传奇崛起") {
		t.Errorf("filter result mismatch")
	}
	if !strings.Contains(fbody, `name="category" value="喜剧片"`) || !strings.Contains(fbody, `name="year" value="2025"`) {
		t.Errorf("search form missing hidden filter inputs")
	}
	if !strings.Contains(fbody, "清除筛选") {
		t.Errorf("missing clear filter button")
	}

	// 7. 验证 Stats 缓存与 InvalidateMetaCache 生效
	st0, _ := srv.getCachedMeta(context.Background())
	if st0.Movies != 2 {
		t.Fatalf("cached stats movies = %d, want 2", st0.Movies)
	}
	srv.InvalidateMetaCache()
	st1, _ := srv.getCachedMeta(context.Background())
	if st1.Movies != 2 {
		t.Fatalf("reloaded stats movies = %d, want 2", st1.Movies)
	}
}
