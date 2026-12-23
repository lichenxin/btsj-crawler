package crawler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"btsj-crawler/internal/model"
)

// TorrentDeduper 维护并发安全的已存在种子指纹集合，避免重复解析或写入相同种子。
type TorrentDeduper struct {
	mu   sync.RWMutex
	keys map[string]struct{}
}

// NewTorrentDeduper 使用已有数据库指纹集合初始化去重器。
func NewTorrentDeduper(initial map[string]struct{}) *TorrentDeduper {
	cp := make(map[string]struct{}, len(initial))
	for k := range initial {
		cp[k] = struct{}{}
	}
	return &TorrentDeduper{keys: cp}
}

// Has 判断种子是否已存在于集合中。
func (d *TorrentDeduper) Has(t *model.TorrentItem) bool {
	if d == nil || t == nil {
		return false
	}
	keys := model.TorrentKeys(t)
	if len(keys) == 0 {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, k := range keys {
		if _, ok := d.keys[k]; ok {
			return true
		}
	}
	return false
}

// TryAdd 原子判断并登记新种子指纹；若已存在则不修改并返回 false。
func (d *TorrentDeduper) TryAdd(t *model.TorrentItem) bool {
	if d == nil || t == nil {
		return true
	}
	keys := model.TorrentKeys(t)
	if len(keys) == 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, k := range keys {
		if _, ok := d.keys[k]; ok {
			return false
		}
	}
	for _, k := range keys {
		d.keys[k] = struct{}{}
	}
	return true
}

// CrawlStats 返回单页采集时的去重跳过数量。
type CrawlStats struct {
	SkippedTorrents int
}

var (
	reFileID = regexp.MustCompile(`file_id\s*:\s*["']([^"']+)["']`)
	reFc     = regexp.MustCompile(`fc\s*:\s*["']([^"']+)["']`)
)

type callfileResponse struct {
	Down  string `json:"down"`
	Error int    `json:"error"`
}

// ParseDownPageParams 从 down.php 页面 JS 中提取 file_id 和 fc 参数。
func ParseDownPageParams(html []byte) (fileID, fc string, err error) {
	s := string(html)
	mID := reFileID.FindStringSubmatch(s)
	mFc := reFc.FindStringSubmatch(s)
	if len(mID) < 2 || len(mFc) < 2 {
		return "", "", fmt.Errorf("file_id or fc not found in down.php")
	}
	return strings.TrimSpace(mID[1]), strings.TrimSpace(mFc[1]), nil
}

// ResolveMagnet 通过 down.php -> callfile/callfile.php 获取真实 magnet 磁力链接。
func ResolveMagnet(ctx context.Context, client *Client, subjectURL, postID, downPageURL string) (string, error) {
	headers := map[string]string{
		"Referer": subjectURL,
	}
	if postID != "" {
		headers["Cookie"] = fmt.Sprintf("btwpc_%s=%s", postID, postID)
	}

	downHTML, err := client.Get(ctx, downPageURL, headers, true)
	if err != nil {
		return "", fmt.Errorf("fetch down.php: %w", err)
	}

	fileID, fc, err := ParseDownPageParams(downHTML)
	if err != nil {
		return "", err
	}

	form := url.Values{}
	form.Set("file_id", fileID)
	form.Set("fc", fc)

	postHeaders := map[string]string{
		"Referer": downPageURL,
		"Origin":  BaseURL,
	}
	if postID != "" {
		postHeaders["Cookie"] = fmt.Sprintf("btwpc_%s=%s", postID, postID)
	} else {
		postHeaders["Cookie"] = fmt.Sprintf("btwpc_%s=%s", fileID, fileID)
	}

	respBytes, err := client.PostForm(ctx, BaseURL+"/callfile/callfile.php", form, postHeaders)
	if err != nil {
		return "", fmt.Errorf("callfile.php: %w", err)
	}

	var cf callfileResponse
	if err := json.Unmarshal(respBytes, &cf); err != nil {
		return "", fmt.Errorf("decode callfile json (%q): %w", string(respBytes), err)
	}
	if cf.Error != 0 || strings.TrimSpace(cf.Down) == "" {
		return "", fmt.Errorf("callfile returned error=%d down=%q", cf.Error, cf.Down)
	}
	return strings.TrimSpace(cf.Down), nil
}

// CrawlSubject 完整抓取单个详情页的元数据与所有关联种子/磁力链接。
func CrawlSubject(ctx context.Context, client *Client, subjectURL string) (*model.Movie, error) {
	movie, _, err := CrawlSubjectWithDeduper(ctx, client, subjectURL, nil)
	return movie, err
}

// CrawlSubjectWithDeduper 抓取单个详情页并跳过 deduper 中已存在的重复种子，返回实际保留的影片数据及跳过数量。
func CrawlSubjectWithDeduper(ctx context.Context, client *Client, subjectURL string, deduper *TorrentDeduper) (*model.Movie, CrawlStats, error) {
	var stats CrawlStats

	htmlBytes, err := client.Get(ctx, subjectURL, map[string]string{
		"Referer": BaseURL + "/",
	}, false)
	if err != nil {
		return nil, stats, err
	}

	movie, err := ParseSubjectHTML(subjectURL, htmlBytes)
	if err != nil {
		return nil, stats, err
	}
	if movie.Title == "" && len(movie.Torrents) == 0 {
		return nil, stats, fmt.Errorf("empty movie page: %s", subjectURL)
	}

	kept := make([]model.TorrentItem, 0, len(movie.Torrents))
	pageSeen := make(map[string]struct{})

	for i := range movie.Torrents {
		it := movie.Torrents[i]

		// 1. 同页面内先去重
		if hasAnyKey(pageSeen, &it) {
			stats.SkippedTorrents++
			continue
		}

		// 2. 直连 magnet 或 down_page_url 已存在于数据库，直接跳过，不再发起 down.php/callfile 请求
		if deduper != nil && deduper.Has(&it) {
			stats.SkippedTorrents++
			continue
		}

		// 3. 对 down.php 中转项解析磁力链接
		if it.Magnet == "" && it.DownPageURL != "" && strings.Contains(strings.ToLower(it.DownPageURL), "down.php") {
			magnet, err := ResolveMagnet(ctx, client, subjectURL, movie.PostID, it.DownPageURL)
			if err != nil {
				it.Error = err.Error()
				addKeys(pageSeen, &it)
				kept = append(kept, it)
				continue
			}
			it.Magnet = magnet
			it.InfoHash, it.Trackers = model.ParseMagnetFields(magnet)

			if hasAnyKey(pageSeen, &it) {
				stats.SkippedTorrents++
				continue
			}
		}

		// 4. 解析完成后按完整指纹（含 info_hash/magnet）原子判重并登记
		if deduper != nil && !deduper.TryAdd(&it) {
			stats.SkippedTorrents++
			continue
		}

		addKeys(pageSeen, &it)
		kept = append(kept, it)
	}

	movie.Torrents = kept
	movie.CrawledAt = time.Now().UTC()
	return movie, stats, nil
}

func hasAnyKey(m map[string]struct{}, t *model.TorrentItem) bool {
	for _, k := range model.TorrentKeys(t) {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func addKeys(m map[string]struct{}, t *model.TorrentItem) {
	for _, k := range model.TorrentKeys(t) {
		m[k] = struct{}{}
	}
}
