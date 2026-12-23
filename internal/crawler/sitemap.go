package crawler

import (
	"context"
	"encoding/xml"
	"fmt"
	"strings"
)

const BaseURL = "https://www.btsj6.com"

type sitemapIndex struct {
	Sitemaps []struct {
		Loc string `xml:"loc"`
	} `xml:"sitemap"`
}

type urlSet struct {
	URLs []struct {
		Loc string `xml:"loc"`
	} `xml:"url"`
}

// FetchAllSubjectURLs 通过网站 sitemap.xml 获取所有影片/剧集详情页 URL。
func FetchAllSubjectURLs(ctx context.Context, client *Client) ([]string, error) {
	indexURL := BaseURL + "/sitemap.xml"
	indexBytes, err := client.Get(ctx, indexURL, nil, false)
	if err != nil {
		return nil, fmt.Errorf("fetch sitemap index: %w", err)
	}

	var idx sitemapIndex
	if err := xml.Unmarshal(indexBytes, &idx); err != nil {
		return nil, fmt.Errorf("parse sitemap index: %w", err)
	}

	var postSitemaps []string
	for _, sm := range idx.Sitemaps {
		loc := strings.TrimSpace(sm.Loc)
		if strings.Contains(loc, "wp-sitemap-posts-post-") {
			postSitemaps = append(postSitemaps, loc)
		}
	}
	if len(postSitemaps) == 0 {
		return nil, fmt.Errorf("no post sitemaps found in %s", indexURL)
	}

	seen := make(map[string]struct{}, 25000)
	var allURLs []string

	for _, smURL := range postSitemaps {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		data, err := client.Get(ctx, smURL, nil, false)
		if err != nil {
			return nil, fmt.Errorf("fetch sitemap %s: %w", smURL, err)
		}
		var us urlSet
		if err := xml.Unmarshal(data, &us); err != nil {
			return nil, fmt.Errorf("parse sitemap %s: %w", smURL, err)
		}
		for _, u := range us.URLs {
			loc := strings.TrimSpace(u.Loc)
			if loc == "" {
				continue
			}
			if _, ok := seen[loc]; !ok {
				seen[loc] = struct{}{}
				allURLs = append(allURLs, loc)
			}
		}
	}

	return allURLs, nil
}
