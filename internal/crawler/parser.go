package crawler

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"btsj-crawler/internal/model"

	"github.com/PuerkitoBio/goquery"
)

var (
	rePostIDVar    = regexp.MustCompile(`"postId"\s*:\s*"(\d+)"`)
	rePostIDCookie = regexp.MustCompile(`btwpc_(\d+)=`)
	reBrSplit      = regexp.MustCompile(`(?i)<br\s*/?>`)
)

// ParseSubjectHTML 解析详情页 HTML，返回影片基础元数据及未解析跳转前的种子列表。
func ParseSubjectHTML(pageURL string, htmlBytes []byte) (*model.Movie, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(htmlBytes))
	if err != nil {
		return nil, fmt.Errorf("parse html: %w", err)
	}

	rawHTML := string(htmlBytes)
	movie := &model.Movie{
		URL:     pageURL,
		RawInfo: make(map[string]string),
	}

	// 提取 postId（优先 wpPostViewsL10n，回退 cookie 脚本）
	if m := rePostIDVar.FindStringSubmatch(rawHTML); len(m) > 1 {
		movie.PostID = m[1]
	} else if m := rePostIDCookie.FindStringSubmatch(rawHTML); len(m) > 1 {
		movie.PostID = m[1]
	}

	// 标题
	movie.Title = cleanSpace(doc.Find("h1.postli-1").First().Text())
	if movie.Title == "" {
		movie.Title = cleanSpace(doc.Find("h1").First().Text())
	}

	// entry-meta：类型、来源、发布日期、豆瓣链接
	doc.Find(".entry-meta .meta-author").Each(func(_ int, s *goquery.Selection) {
		txt := cleanSpace(s.Text())
		if strings.HasPrefix(txt, "类型：") || strings.HasPrefix(txt, "类型:") {
			cat := cleanSpace(s.Find("a").First().Text())
			if cat == "" {
				cat = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(txt, "类型："), "类型:"))
			}
			movie.Category = cat
		} else if strings.HasPrefix(txt, "来源：") || strings.HasPrefix(txt, "来源:") {
			src := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(txt, "来源："), "来源:"))
			movie.Source = src
		}
	})
	if pub := doc.Find(".entry-meta .meta-date").First(); pub.Length() > 0 {
		if t, ok := pub.Attr("title"); ok && cleanSpace(t) != "" {
			movie.PublishDate = cleanSpace(t)
		} else {
			txt := cleanSpace(pub.Text())
			txt = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(txt, "发布："), "发布:"))
			movie.PublishDate = txt
		}
	}
	if dbLink := doc.Find(".entry-meta .meta-comments a").First(); dbLink.Length() > 0 {
		if href, ok := dbLink.Attr("href"); ok {
			movie.DoubanURL = strings.TrimSpace(href)
		}
	}

	// 海报与豆瓣评分
	if img := doc.Find("#mainpic img").First(); img.Length() > 0 {
		if src, ok := img.Attr("src"); ok {
			movie.PosterURL = strings.TrimSpace(src)
		}
	}
	if rating := cleanSpace(doc.Find("#mainpic .entry-rating").First().Text()); rating != "" {
		rating = strings.TrimSpace(strings.TrimPrefix(rating, "豆"))
		movie.DoubanRating = rating
	}

	// #info 区块逐行解析
	if infoSel := doc.Find("#info").First(); infoSel.Length() > 0 {
		infoHTML, _ := infoSel.Html()
		lines := reBrSplit.Split(infoHTML, -1)
		for _, line := range lines {
			lineDoc, err := goquery.NewDocumentFromReader(strings.NewReader("<div>" + line + "</div>"))
			if err != nil {
				continue
			}
			text := cleanSpace(lineDoc.Text())
			if text == "" {
				continue
			}
			idx := strings.IndexAny(text, ":：")
			if idx <= 0 {
				continue
			}
			key := strings.TrimSpace(text[:idx])
			val := strings.TrimSpace(text[idx+1:])
			if key == "" || val == "" {
				continue
			}
			movie.RawInfo[key] = val

			switch key {
			case "导演":
				movie.Directors = splitSlashList(val)
			case "编剧":
				movie.Writers = splitSlashList(val)
			case "主演":
				movie.Stars = splitSlashList(val)
			case "类型":
				movie.Genres = splitSlashList(val)
			case "制片国家/地区", "地区":
				movie.Regions = splitSlashList(val)
			case "语言":
				movie.Languages = splitSlashList(val)
			case "上映日期", "首播":
				movie.ReleaseDate = val
			case "片长", "单集片长":
				movie.Runtime = val
			case "季数":
				movie.Season = val
			case "集数":
				movie.Episodes = val
			case "又名":
				movie.Aliases = splitSlashList(val)
			case "IMDb", "IMDB", "imdb":
				movie.IMDbID = val
			}
		}
	}

	// 剧情简介
	if syn := doc.Find("#link-report").First(); syn.Length() > 0 {
		movie.Synopsis = cleanSpace(syn.Text())
	}

	// 剧情截图
	doc.Find(".moviepic-img img").Each(func(_ int, s *goquery.Selection) {
		src, ok := s.Attr("src")
		if !ok || strings.TrimSpace(src) == "" {
			if dataOrig, ok2 := s.Attr("data-original"); ok2 {
				src = dataOrig
			}
		}
		src = strings.TrimSpace(src)
		if src != "" {
			movie.Screenshots = append(movie.Screenshots, src)
		}
	})

	// 下载链接 (#zdownload a)
	doc.Find("#zdownload a, a.download-link").Each(func(_ int, s *goquery.Selection) {
		href, ok := s.Attr("href")
		if !ok {
			return
		}
		href = strings.TrimSpace(href)
		if href == "" || strings.HasPrefix(strings.ToLower(href), "javascript:") {
			return
		}

		tag := cleanSpace(s.Find("span").First().Text())
		sClone := s.Clone()
		sClone.Find("span").Remove()
		name := cleanSpace(sClone.Text())
		name = strings.TrimSuffix(name, "下载页面")
		name = strings.TrimSpace(name)
		if name == "" {
			if titleAttr, ok := s.Attr("title"); ok {
				name = cleanSpace(titleAttr)
			}
		}

		item := model.TorrentItem{
			Tag:  tag,
			Name: name,
		}

		lowerHref := strings.ToLower(href)
		if strings.HasPrefix(lowerHref, "magnet:?") {
			item.Magnet = href
			item.InfoHash, item.Trackers = model.ParseMagnetFields(href)
		} else if strings.Contains(lowerHref, "down.php") {
			item.DownPageURL = normalizeURL(pageURL, href)
		} else {
			// 其他外部或直链兜底保留
			item.DownPageURL = normalizeURL(pageURL, href)
		}

		// 去重（防止 #zdownload a 与 a.download-link 重复匹配同一个元素）
		if !containsTorrent(movie.Torrents, item) {
			movie.Torrents = append(movie.Torrents, item)
		}
	})

	return movie, nil
}

func containsTorrent(list []model.TorrentItem, target model.TorrentItem) bool {
	for _, it := range list {
		if target.Magnet != "" && it.Magnet == target.Magnet {
			return true
		}
		if target.DownPageURL != "" && it.DownPageURL == target.DownPageURL {
			return true
		}
	}
	return false
}

func normalizeURL(baseStr, rawRef string) string {
	if strings.HasPrefix(rawRef, "http://") || strings.HasPrefix(rawRef, "https://") {
		return rawRef
	}
	if strings.HasPrefix(rawRef, "/") {
		return BaseURL + rawRef
	}
	return BaseURL + "/" + strings.TrimLeft(rawRef, "./")
}

func splitSlashList(s string) []string {
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = cleanSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func cleanSpace(s string) string {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}
