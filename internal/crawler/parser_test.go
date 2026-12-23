package crawler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"btsj-crawler/internal/model"
)

func TestParseSubjectHTML_MovieWithDownPHP(t *testing.T) {
	sample := `<!DOCTYPE html><html><head><title>测试电影</title></head><body>
<h1 class="postli-1">罗摩衍那：传奇崛起-HD1080P-MP4-中文字幕</h1>
<div class="entry-meta clearfix">
  <span class="meta-author">类型：<a href="https://www.btsj6.com/category/dongzuo">动作片</a></span>
  <span class="meta-sep">|</span>
  <span class="meta-author">来源：磁力天堂影迷投稿</span>
  <span class="meta-sep">|</span>
  <span class="meta-date" title="2026-12-21">发布：2026-12-21</span>
  <span class="meta-sep">|</span>
  <span class="meta-comments"><a href="https://movie.douban.com/subject/36899714/">豆瓣影评</a></span>
</div>
<div id="mainpic"><img src="https://imgb.anycip.com/2026/12/p2936898259.jpg"/><p class="entry-rating">豆 8.5</p></div>
<div id="info">导演: <a href="#">涅提·蒂瓦里</a><br /> 编剧: <a href="#">什里达·拉加万</a> / <a href="#">蚁垤</a><br /> 主演: <a href="#">兰比尔·卡普尔</a> / <a href="#">亚什</a><br /> 类型: 剧情 / 动作<br /> 制片国家/地区: <a href="#">印度</a><br /> 语言: 印地语<br /> 上映日期: 2026-11-05(印度)<br /> 片长: 193分钟<br /> 又名: 罗摩衍那：神起(台) / Ramayana: Part One<br /> IMDb: tt27988879</div>
<div id="link-report">魔王罗波那作恶多端。</div>
<div id="zdownload"><a href="https://www.btsj6.com/down.php?abc123" class="download-link"><span>1080P种子</span>罗摩衍那：传奇崛起-HD1080P-MP4-中文字幕-7.80GB.torrent 下载页面</a></div>
<ul class="moviepic-img"><li><img src="https://imgb.anycip.com/2026/12/1.jpg"/></li></ul>
<script>var wpPostViewsL10n = {"ajaxUrl":"https://www.btsj6.com/wp-admin/admin-ajax.php","nonce":"abc","postId":"174761"};</script>
</body></html>`

	m, err := ParseSubjectHTML("https://www.btsj6.com/subject/i0mta2o.html", []byte(sample))
	if err != nil {
		t.Fatalf("ParseSubjectHTML failed: %v", err)
	}
	if m.PostID != "174761" {
		t.Errorf("PostID = %q, want 174761", m.PostID)
	}
	if m.Title != "罗摩衍那：传奇崛起-HD1080P-MP4-中文字幕" {
		t.Errorf("Title = %q", m.Title)
	}
	if m.Category != "动作片" || m.PublishDate != "2026-12-21" || m.DoubanRating != "8.5" {
		t.Errorf("meta mismatch: cat=%q date=%q rating=%q", m.Category, m.PublishDate, m.DoubanRating)
	}
	if len(m.Directors) != 1 || m.Directors[0] != "涅提·蒂瓦里" {
		t.Errorf("Directors = %v", m.Directors)
	}
	if m.IMDbID != "tt27988879" {
		t.Errorf("IMDbID = %q", m.IMDbID)
	}
	if len(m.Screenshots) != 1 {
		t.Errorf("Screenshots = %v", m.Screenshots)
	}
	if len(m.Torrents) != 1 {
		t.Fatalf("Torrents len = %d, want 1", len(m.Torrents))
	}
	if m.Torrents[0].Tag != "1080P种子" || m.Torrents[0].DownPageURL != "https://www.btsj6.com/down.php?abc123" {
		t.Errorf("Torrent[0] = %+v", m.Torrents[0])
	}
}

func TestParseSubjectHTML_SeriesWithDirectMagnet(t *testing.T) {
	sample := `<!DOCTYPE html><html><body>
<h1 class="postli-1">高地迷踪 第一季</h1>
<div id="info">类型: 剧情 / 悬疑<br /> 季数: 1<br /> 集数: 8<br /> 单集片长: 50分钟</div>
<div id="zdownload"><a href="magnet:?xt=urn:btih:A9EADF874E957CA07A35EB37E43F732785354EA8&amp;dn=High.Country.S01E01.mp4&amp;tr=udp%3a%2f%2ftracker.opentrackr.org%3a1337%2fannounce" class="download-link"><span>第01集</span>高地迷踪.S01E01.mp4 </a></div>
</body></html>`

	m, err := ParseSubjectHTML("https://www.btsj6.com/subject/zlmjfly.html", []byte(sample))
	if err != nil {
		t.Fatalf("ParseSubjectHTML failed: %v", err)
	}
	if m.Season != "1" || m.Episodes != "8" || m.Runtime != "50分钟" {
		t.Errorf("series info mismatch: season=%q episodes=%q runtime=%q", m.Season, m.Episodes, m.Runtime)
	}
	if len(m.Torrents) != 1 {
		t.Fatalf("Torrents len = %d, want 1", len(m.Torrents))
	}
	it := m.Torrents[0]
	if it.InfoHash != "a9eadf874e957ca07a35eb37e43f732785354ea8" {
		t.Errorf("InfoHash = %q", it.InfoHash)
	}
	if len(it.Trackers) != 1 || it.Trackers[0] != "udp://tracker.opentrackr.org:1337/announce" {
		t.Errorf("Trackers = %v", it.Trackers)
	}
}

func TestParseDownPageParams(t *testing.T) {
	html := `<script>
	$.ajax({
      url: "callfile/callfile.php",
      data: {
        file_id: "51",
		fc: "4ca4nRj/QvRyrLXEvc2TY7Zr+Jjqp7g6kQjEW5OLgr2QF7sQz0NdxWpXy4ibDQZu",
      }
	});
	</script>`
	id, fc, err := ParseDownPageParams([]byte(html))
	if err != nil {
		t.Fatalf("ParseDownPageParams failed: %v", err)
	}
	if id != "51" || fc != "4ca4nRj/QvRyrLXEvc2TY7Zr+Jjqp7g6kQjEW5OLgr2QF7sQz0NdxWpXy4ibDQZu" {
		t.Errorf("got id=%q fc=%q", id, fc)
	}
}

func TestParseMagnetFields(t *testing.T) {
	h, trs := model.ParseMagnetFields("magnet:?xt=urn:btih:EDD23F7EDC0100BBBA7DE1A8960107485F48D8DE&dn=test&tr=http%3a%2f%2ft1.com%2fannounce&tr=http%3a%2f%2ft1.com%2fannounce")
	if h != "edd23f7edc0100bbba7de1a8960107485f48d8de" {
		t.Errorf("InfoHash = %q", h)
	}
	if len(trs) != 1 || trs[0] != "http://t1.com/announce" {
		t.Errorf("Trackers = %v", trs)
	}
}

func TestBuildTorrentFilenameAndValidate(t *testing.T) {
	m := &model.Movie{PostID: "174761", Title: "罗摩衍那"}
	it := &model.TorrentItem{
		Tag:      "1080P种子",
		Name:     "罗摩衍那：传奇崛起/HD1080P-MP4.torrent",
		InfoHash: "49771042d6a7367a54f6f608749eb306601c5f46",
	}
	got := BuildTorrentFilename(m, it)
	want := "174761_1080P种子_罗摩衍那：传奇崛起_HD1080P-MP4_49771042.torrent"
	if got != want {
		t.Errorf("BuildTorrentFilename = %q, want %q", got, want)
	}
	if isValidTorrentBytes([]byte("<html>not a torrent</html>")) {
		t.Errorf("html should not be valid torrent bytes")
	}
	if !isValidTorrentBytes([]byte("d4:infod4:name4:test12:piece lengthi16384e6:pieces20:12345678901234567890ee")) {
		t.Errorf("valid bencode torrent rejected")
	}
}

func TestCrawlSubjectWithDeduper_SkipsExistingAndDuplicates(t *testing.T) {
	var existingDownHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subject/m1.html":
			fmt.Fprintf(w, `<html><body>
<h1 class="postli-1">测试片</h1>
<div id="zdownload"><a href="magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"><span>第01集</span>ep1.mp4</a></div>
<div id="zdownload"><a href="magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"><span>第02集</span>ep2.mp4</a></div>
<div id="zdownload"><a href="%s/down.php?existing"><span>1080P</span>existing-down.torrent</a></div>
<div id="zdownload"><a href="%s/down.php?newdup"><span>720P</span>dup-after-resolve.torrent</a></div>
<script>var wpPostViewsL10n = {"postId":"100"};</script>
</body></html>`, srv.URL, srv.URL)
		case "/down.php":
			if r.URL.RawQuery == "existing" {
				existingDownHits.Add(1)
				http.NotFound(w, r)
				return
			}
			// 模拟返回 call_down 参数
			fmt.Fprint(w, `<script>file_id: "100", fc: "abc"</script>`)
		case "/callfile/callfile.php":
			fmt.Fprint(w, `{"error":0,"down":"magnet:?xt=urn:btih:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// note: down.php?newdup 调用的是 BaseURL+"/callfile/callfile.php"；因此本测试只覆盖前两个与同页动态 TryAdd 判重
	deduper := NewTorrentDeduper(map[string]struct{}{
		"ih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": {},
		"dp:" + srv.URL + "/down.php?existing":       {},
		"dp:" + srv.URL + "/down.php?newdup":         {},
	})

	client := NewClient(5*time.Second, 0, 1)
	movie, stats, err := CrawlSubjectWithDeduper(context.Background(), client, srv.URL+"/subject/m1.html", deduper)
	if err != nil {
		t.Fatalf("CrawlSubjectWithDeduper failed: %v", err)
	}
	if existingDownHits.Load() != 0 {
		t.Errorf("expected 0 requests to down.php for existing dp key, got %d", existingDownHits.Load())
	}
	// ep1 已存在(1), existing-down 跳过(1), newdup 跳过(1) => skipped=3, kept=1
	if stats.SkippedTorrents != 3 {
		t.Errorf("SkippedTorrents = %d, want 3", stats.SkippedTorrents)
	}
	if len(movie.Torrents) != 1 || movie.Torrents[0].InfoHash != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("unexpected kept torrents: %+v", movie.Torrents)
	}
	// 新入库后 BBB... 应已自动登记进 deduper；再次尝试 Add 同一 info_hash（不同 down_page_url）应返回 false
	if !deduper.Has(&model.TorrentItem{InfoHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}) {
		t.Errorf("expected new info_hash to be registered in deduper")
	}
	if deduper.TryAdd(&model.TorrentItem{
		DownPageURL: srv.URL + "/down.php?other",
		InfoHash:    "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
	}) {
		t.Errorf("expected TryAdd to reject duplicate info_hash across different down.php")
	}
}
