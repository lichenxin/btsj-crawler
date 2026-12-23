package model

import (
	"net/url"
	"strings"
	"time"
)

// Movie 表示单个影片/剧集详情页采集到的完整信息与种子列表。
type Movie struct {
	ID           int64             `json:"id,omitempty"`
	PostID       string            `json:"post_id"`
	URL          string            `json:"url"`
	Title        string            `json:"title"`
	Category     string            `json:"category,omitempty"`
	Source       string            `json:"source,omitempty"`
	PublishDate  string            `json:"publish_date,omitempty"`
	DoubanURL    string            `json:"douban_url,omitempty"`
	DoubanRating string            `json:"douban_rating,omitempty"`
	PosterURL    string            `json:"poster_url,omitempty"`
	Directors    []string          `json:"directors,omitempty"`
	Writers      []string          `json:"writers,omitempty"`
	Stars        []string          `json:"stars,omitempty"`
	Genres       []string          `json:"genres,omitempty"`
	Regions      []string          `json:"regions,omitempty"`
	Languages    []string          `json:"languages,omitempty"`
	ReleaseDate  string            `json:"release_date,omitempty"`
	Runtime      string            `json:"runtime,omitempty"`
	Season       string            `json:"season,omitempty"`
	Episodes     string            `json:"episodes,omitempty"`
	Aliases      []string          `json:"aliases,omitempty"`
	IMDbID       string            `json:"imdb_id,omitempty"`
	RawInfo      map[string]string `json:"raw_info,omitempty"`
	Synopsis     string            `json:"synopsis,omitempty"`
	Screenshots  []string          `json:"screenshots,omitempty"`
	Torrents     []TorrentItem     `json:"torrents"`
	CrawledAt    time.Time         `json:"crawled_at"`
}

// TorrentItem 表示单个可下载种子或磁力项。
type TorrentItem struct {
	ID          int64    `json:"id,omitempty"`
	Tag         string   `json:"tag,omitempty"`
	Name        string   `json:"name"`
	DownPageURL string   `json:"down_page_url,omitempty"`
	Magnet      string   `json:"magnet,omitempty"`
	InfoHash    string   `json:"info_hash,omitempty"`
	Trackers    []string `json:"trackers,omitempty"`
	TorrentURL  string   `json:"torrent_url,omitempty"`
	TorrentFile string   `json:"torrent_file,omitempty"`
	DownloadErr string   `json:"download_error,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// FailedRecord 记录抓取失败的页面，便于后续重跑。
type FailedRecord struct {
	URL       string    `json:"url"`
	Error     string    `json:"error"`
	Timestamp time.Time `json:"timestamp"`
}

// ParseMagnetFields 从 magnet 链接中提取 InfoHash（小写/大写规范化为小写）及 Tracker 列表。
func ParseMagnetFields(magnetURI string) (infoHash string, trackers []string) {
	if magnetURI == "" || !strings.HasPrefix(strings.ToLower(magnetURI), "magnet:?") {
		return "", nil
	}
	q := strings.TrimPrefix(magnetURI, "magnet:?")
	if idx := strings.Index(magnetURI, "?"); idx != -1 {
		q = magnetURI[idx+1:]
	}
	vals, err := url.ParseQuery(q)
	if err != nil {
		return "", nil
	}
	for _, xt := range vals["xt"] {
		lower := strings.ToLower(xt)
		if strings.HasPrefix(lower, "urn:btih:") {
			infoHash = strings.ToLower(strings.TrimPrefix(lower, "urn:btih:"))
			break
		}
	}
	if trs := vals["tr"]; len(trs) > 0 {
		trackers = make([]string, 0, len(trs))
		seen := make(map[string]struct{}, len(trs))
		for _, tr := range trs {
			tr = strings.TrimSpace(tr)
			if tr == "" {
				continue
			}
			if _, ok := seen[tr]; !ok {
				seen[tr] = struct{}{}
				trackers = append(trackers, tr)
			}
		}
	}
	return infoHash, trackers
}

// TorrentKeys 返回单个种子所有可用于全局去重的规范化指纹键。
func TorrentKeys(t *TorrentItem) []string {
	if t == nil {
		return nil
	}
	var keys []string
	if ih := strings.ToLower(strings.TrimSpace(t.InfoHash)); ih != "" {
		keys = append(keys, "ih:"+ih)
	}
	if mag := strings.TrimSpace(t.Magnet); mag != "" {
		keys = append(keys, "mag:"+mag)
	}
	if dp := strings.TrimSpace(t.DownPageURL); dp != "" {
		keys = append(keys, "dp:"+dp)
	}
	return keys
}
