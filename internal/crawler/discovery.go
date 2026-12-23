package crawler

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

const maxListPagesSafety = 2000

var rePageSuffix = regexp.MustCompile(`/page/\d+/?$`)

// FetchLatestURLs 拉取站点 /new 页面，提取最近更新的影片详情页 URL（去重并保持页面顺序）。
func FetchLatestURLs(ctx context.Context, client *Client) ([]string, error) {
	htmlBytes, err := client.Get(ctx, BaseURL+"/new", map[string]string{
		"Referer": BaseURL + "/",
	}, false)
	if err != nil {
		return nil, fmt.Errorf("fetch /new: %w", err)
	}
	return ParseLatestURLsHTML(htmlBytes)
}

// ParseLatestURLsHTML 解析 /new 列表页中的主列表影片详情页链接，过滤侧边栏排行等非主列表链接。
func ParseLatestURLsHTML(htmlBytes []byte) ([]string, error) {
	urls, _, err := ParseListPageHTML(BaseURL+"/new", htmlBytes)
	return urls, err
}

// NormalizeListURL 校验列表页地址（仅允许 btsj6.com）并归一化去掉 /page/N 页码段，确保从第 1 页开始采集。
func NormalizeListURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("list url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid url %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported url scheme %q (only http/https allowed)", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host != "www.btsj6.com" && host != "btsj6.com" {
		return "", fmt.Errorf("unsupported host %q (only www.btsj6.com/btsj6.com allowed)", u.Hostname())
	}

	u.Fragment = ""
	u.Path = rePageSuffix.ReplaceAllString(u.Path, "")
	if u.Path != "/" {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

func isAllowedTargetURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	s := strings.ToLower(u.Scheme)
	if s != "http" && s != "https" {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	return h == "www.btsj6.com" || h == "btsj6.com"
}

// ParseListPageHTML 从列表页 HTML 中提取主列表详情页 URL 列表及下一页分页 URL。
func ParseListPageHTML(pageURL string, htmlBytes []byte) (subjectURLs []string, nextPageURL string, err error) {
	baseParsed, err := url.Parse(pageURL)
	if err != nil {
		return nil, "", fmt.Errorf("invalid base page url %q: %w", pageURL, err)
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(htmlBytes))
	if err != nil {
		return nil, "", fmt.Errorf("parse list html: %w", err)
	}

	seen := make(map[string]struct{}, 64)
	sel := doc.Find(".post-grid .entry-title a[href], .post-grid .post .entry-title a[href]")
	if sel.Length() == 0 {
		sel = doc.Find("#content .entry-title a[href]")
	}
	sel.Each(func(_ int, s *goquery.Selection) {
		href, ok := s.Attr("href")
		if !ok {
			return
		}
		ref, err := url.Parse(strings.TrimSpace(href))
		if err != nil {
			return
		}
		resolved := baseParsed.ResolveReference(ref)
		resolved.Fragment = ""
		if !strings.Contains(resolved.Path, "/subject/") || !strings.HasSuffix(strings.ToLower(resolved.Path), ".html") {
			return
		}
		// 若页面来自站点（或标准路径），确保不跳出目标主机
		if baseParsed.Host != "" && !strings.EqualFold(resolved.Host, baseParsed.Host) && !isAllowedTargetURL(resolved) {
			return
		}
		abs := resolved.String()
		if _, dup := seen[abs]; !dup {
			seen[abs] = struct{}{}
			subjectURLs = append(subjectURLs, abs)
		}
	})

	if len(subjectURLs) == 0 {
		return nil, "", fmt.Errorf("no subject urls found in list page %s", pageURL)
	}

	if nextSel := doc.Find(".wp-pagenavi a.nextpostslink[href], a.nextpostslink[href]").First(); nextSel.Length() > 0 {
		if nextHref, ok := nextSel.Attr("href"); ok {
			if ref, err := url.Parse(strings.TrimSpace(nextHref)); err == nil {
				resolvedNext := baseParsed.ResolveReference(ref)
				resolvedNext.Fragment = ""
				if baseParsed.Host == "" || strings.EqualFold(resolvedNext.Host, baseParsed.Host) || isAllowedTargetURL(resolvedNext) {
					nextPageURL = resolvedNext.String()
				}
			}
		}
	}

	return subjectURLs, nextPageURL, nil
}

// ListCollectResult 汇总列表页分页抓取结果。
type ListCollectResult struct {
	PagesVisited  int
	TotalFound    int
	Candidates    []string
	StoppedEarly  bool
}

// CollectListCandidates 顺序遍历列表页所有分页，去重并过滤 seen；
// 当 limit > 0 且未采集候选数达到 limit 时提前停止翻页；limit <= 0 时遍历全部分页。
func CollectListCandidates(ctx context.Context, client *Client, listURL string, seen map[string]struct{}, limit int) (*ListCollectResult, error) {
	return collectListCandidatesWithLimit(ctx, client, listURL, seen, limit, maxListPagesSafety)
}

func collectListCandidatesWithLimit(ctx context.Context, client *Client, currentURL string, seen map[string]struct{}, limit int, maxPages int) (*ListCollectResult, error) {
	if maxPages <= 0 {
		maxPages = maxListPagesSafety
	}

	res := &ListCollectResult{}
	visitedPages := make(map[string]struct{})
	foundSet := make(map[string]struct{})

	for page := 1; currentURL != "" && page <= maxPages; page++ {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if _, visited := visitedPages[currentURL]; visited {
			log.Printf("列表分页检测到重复页 %s，停止翻页", currentURL)
			break
		}
		visitedPages[currentURL] = struct{}{}

		htmlBytes, err := client.Get(ctx, currentURL, map[string]string{
			"Referer": BaseURL + "/",
		}, false)
		if err != nil {
			return res, fmt.Errorf("fetch list page %d (%s): %w", page, currentURL, err)
		}

		urls, nextURL, err := ParseListPageHTML(currentURL, htmlBytes)
		if err != nil {
			return res, fmt.Errorf("parse list page %d (%s): %w", page, currentURL, err)
		}

		res.PagesVisited++
		newOnPage := 0
		for _, u := range urls {
			if _, dup := foundSet[u]; dup {
				continue
			}
			foundSet[u] = struct{}{}
			res.TotalFound++
			if _, alreadySeen := seen[u]; alreadySeen {
				continue
			}
			res.Candidates = append(res.Candidates, u)
			newOnPage++
			if limit > 0 && len(res.Candidates) >= limit {
				res.StoppedEarly = true
				log.Printf("列表第 %d 页发现 %d 条（新增候选 %d 条），已达 --limit=%d 提前停止翻页",
					page, len(urls), newOnPage, limit)
				return res, nil
			}
		}

		log.Printf("列表第 %d 页（%s）：本页 %d 条，累计去重 %d 条，待采候选 %d 条",
			page, currentURL, len(urls), res.TotalFound, len(res.Candidates))

		if nextURL == "" {
			break
		}
		currentURL = nextURL
	}

	return res, nil
}
