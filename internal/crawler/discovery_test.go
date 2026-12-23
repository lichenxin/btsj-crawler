package crawler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseLatestURLsHTML(t *testing.T) {
	sample := `<!DOCTYPE html><html><body>
<div id="content">
  <div class="post-grid clearfix">
    <div id="post-174761" class="post">
      <h3 class="entry-title"><a href="https://www.btsj6.com/subject/i0mta2o.html">电影1</a></h3>
    </div>
    <div id="post-174765" class="post">
      <h3 class="entry-title"><a href="https://www.btsj6.com/subject/bkoguwz.html">电影2</a></h3>
    </div>
    <div id="post-174765-dup" class="post">
      <h3 class="entry-title"><a href="https://www.btsj6.com/subject/bkoguwz.html">电影2重复</a></h3>
    </div>
    <div class="post">
      <h3 class="entry-title"><a href="https://www.btsj6.com/category/dongzuo">非详情链接</a></h3>
    </div>
  </div>
</div>
<div id="sidebar">
  <ul><li><a href="https://www.btsj6.com/subject/sidebar-old.html">侧边栏排行</a></li></ul>
</div>
</body></html>`

	urls, err := ParseLatestURLsHTML([]byte(sample))
	if err != nil {
		t.Fatalf("ParseLatestURLsHTML failed: %v", err)
	}
	if len(urls) != 2 {
		t.Fatalf("len(urls) = %d, want 2 (%v)", len(urls), urls)
	}
	if urls[0] != "https://www.btsj6.com/subject/i0mta2o.html" || urls[1] != "https://www.btsj6.com/subject/bkoguwz.html" {
		t.Errorf("unexpected urls: %v", urls)
	}
}

func TestNormalizeListURL(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"https://www.btsj6.com/category/zainan", "https://www.btsj6.com/category/zainan", false},
		{"https://www.btsj6.com/category/zainan/page/2", "https://www.btsj6.com/category/zainan", false},
		{"https://www.btsj6.com/category/zainan/page/15/", "https://www.btsj6.com/category/zainan", false},
		{"https://btsj6.com/subject/years/2026/#top", "https://btsj6.com/subject/years/2026", false},
		{"https://example.com/category/zainan", "", true},
		{"ftp://www.btsj6.com/category/zainan", "", true},
		{"", "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeListURL(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("NormalizeListURL(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeListURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseListPageHTML_PaginationAndLastPage(t *testing.T) {
	page1 := `<html><body>
<div id="content"><div class="post-grid">
  <div class="post"><h3 class="entry-title"><a href="https://www.btsj6.com/subject/m1.html">M1</a></h3></div>
  <div class="post"><h3 class="entry-title"><a href="/subject/m2.html">M2</a></h3></div>
</div><div class="wp-pagenavi">
  <span class="current">1</span>
  <a class="nextpostslink" href="https://www.btsj6.com/category/zainan/page/2">下一页</a>
</div></div>
<div id="sidebar"><a href="https://www.btsj6.com/subject/side.html">排行</a></div>
</body></html>`

	urls, next, err := ParseListPageHTML("https://www.btsj6.com/category/zainan", []byte(page1))
	if err != nil {
		t.Fatalf("ParseListPageHTML page1 failed: %v", err)
	}
	if len(urls) != 2 || urls[1] != "https://www.btsj6.com/subject/m2.html" {
		t.Errorf("unexpected urls: %v", urls)
	}
	if next != "https://www.btsj6.com/category/zainan/page/2" {
		t.Errorf("next = %q", next)
	}

	lastPage := `<html><body>
<div id="content"><div class="post-grid">
  <div class="post"><h3 class="entry-title"><a href="https://www.btsj6.com/subject/m3.html">M3</a></h3></div>
</div><div class="wp-pagenavi">
  <a class="previouspostslink" href="https://www.btsj6.com/category/zainan/page/1">上一页</a>
  <span class="current">2</span>
</div></div></body></html>`

	urls2, next2, err := ParseListPageHTML("https://www.btsj6.com/category/zainan/page/2", []byte(lastPage))
	if err != nil {
		t.Fatalf("ParseListPageHTML last failed: %v", err)
	}
	if len(urls2) != 1 || next2 != "" {
		t.Errorf("got urls2=%v next2=%q", urls2, next2)
	}
}

func TestCollectListCandidates_FullAndEarlyStop(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/category/zainan":
			fmt.Fprintf(w, `<div class="post-grid">
			  <div class="post"><h3 class="entry-title"><a href="%s/subject/a1.html">1</a></h3></div>
			  <div class="post"><h3 class="entry-title"><a href="%s/subject/a2.html">2</a></h3></div>
			</div><div class="wp-pagenavi"><a class="nextpostslink" href="%s/category/zainan/page/2">下一页</a></div>`, srv.URL, srv.URL, srv.URL)
		case "/category/zainan/page/2":
			fmt.Fprintf(w, `<div class="post-grid">
			  <div class="post"><h3 class="entry-title"><a href="%s/subject/a2.html">2dup</a></h3></div>
			  <div class="post"><h3 class="entry-title"><a href="%s/subject/a3.html">3</a></h3></div>
			</div><div class="wp-pagenavi"><a class="nextpostslink" href="%s/category/zainan/page/3">下一页</a></div>`, srv.URL, srv.URL, srv.URL)
		case "/category/zainan/page/3":
			fmt.Fprintf(w, `<div class="post-grid">
			  <div class="post"><h3 class="entry-title"><a href="%s/subject/a4.html">4</a></h3></div>
			</div>`, srv.URL)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(5*time.Second, 0, 1)
	seen := map[string]struct{}{
		srv.URL + "/subject/a1.html": {},
	}

	// 1. limit=0 遍历所有 3 页，跳过已采集的 a1 并去重 a2，共得到 a2, a3, a4
	fullRes, err := CollectListCandidates(context.Background(), client, srv.URL+"/category/zainan", seen, 0)
	if err != nil {
		t.Fatalf("full collect failed: %v", err)
	}
	if fullRes.PagesVisited != 3 || fullRes.TotalFound != 4 || len(fullRes.Candidates) != 3 || fullRes.StoppedEarly {
		t.Fatalf("unexpected fullRes: %+v", fullRes)
	}

	// 2. limit=2 在第 2 页凑够 a2, a3 后提前停止，不请求第 3 页
	earlyRes, err := CollectListCandidates(context.Background(), client, srv.URL+"/category/zainan", seen, 2)
	if err != nil {
		t.Fatalf("early collect failed: %v", err)
	}
	if earlyRes.PagesVisited != 2 || len(earlyRes.Candidates) != 2 || !earlyRes.StoppedEarly {
		t.Fatalf("unexpected earlyRes: %+v", earlyRes)
	}
}
