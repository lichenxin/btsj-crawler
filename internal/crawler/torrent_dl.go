package crawler

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"btsj-crawler/internal/model"

	alog "github.com/anacrolix/log"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

var reUnsafeFilename = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

// TorrentDownloader 负责将磁力链接保存为真实的 .torrent 种子文件：
// 1. 若本地目标文件已存在，直接跳过（断点续传）；
// 2. 优先尝试公共 Torrent 缓存镜像（itorrents.net / itorrents.org）；
// 3. 缓存未命中时，通过 BitTorrent DHT + Tracker 抓取 BEP-9 元数据并组装标准 .torrent 文件（不下载视频正文）。
type TorrentDownloader struct {
	httpClient *Client
	btClient   *torrent.Client
	saveDir    string
	btTimeout  time.Duration
}

// NewTorrentDownloader 初始化种子下载器，saveDir 为 .torrent 保存目录。
func NewTorrentDownloader(httpClient *Client, saveDir string, btTimeout time.Duration) (*TorrentDownloader, error) {
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		return nil, fmt.Errorf("create torrents dir: %w", err)
	}
	if btTimeout <= 0 {
		btTimeout = 35 * time.Second
	}

	cfg := torrent.NewDefaultClientConfig()
	cfg.NoUpload = true
	cfg.DisableUTP = false
	cfg.Seed = false
	cfg.DisableAggressiveUpload = true
	// 仅拉取 metadata（BEP-9），使用内存/空片段存储，避免创建任何媒体数据目录或文件
	cfg.DefaultStorage = storage.NewFileWithCompletion(os.TempDir(), storage.NewMapPieceCompletion())
	cfg.ListenPort = 0
	cfg.Debug = false
	// 屏蔽 anacrolix/torrent 底层冗余 P2P 调试日志，避免刷屏
	cfg.Logger = alog.NewLogger().FilterLevel(alog.Critical)

	btClient, err := torrent.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("init bittorrent client: %w", err)
	}

	return &TorrentDownloader{
		httpClient: httpClient,
		btClient:   btClient,
		saveDir:    saveDir,
		btTimeout:  btTimeout,
	}, nil
}

// Close 关闭 BitTorrent 客户端释放端口与协程资源（限制最长等待时间避免 DHT/Tracker 清理卡顿）。
func (d *TorrentDownloader) Close() {
	if d.btClient == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		d.btClient.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// SaveDir 返回种子文件保存目录。
func (d *TorrentDownloader) SaveDir() string {
	return d.saveDir
}

// DownloadTorrent 根据 TorrentItem 的 Magnet / InfoHash 下载并保存 .torrent 文件，返回本地文件路径与命中的在线下载源 URL（若有）。
func (d *TorrentDownloader) DownloadTorrent(ctx context.Context, movie *model.Movie, item *model.TorrentItem) (savedPath string, sourceURL string, err error) {
	if item.Magnet == "" && item.InfoHash == "" {
		return "", "", fmt.Errorf("missing magnet and info_hash")
	}

	filename := BuildTorrentFilename(movie, item)
	outPath := filepath.Join(d.saveDir, filename)

	// 断点续传：文件已存在且为合法 bencode 种子则直接复用
	if info, err := os.Stat(outPath); err == nil && info.Size() > 32 {
		if raw, err := os.ReadFile(outPath); err == nil && isValidTorrentBytes(raw) {
			return outPath, item.TorrentURL, nil
		}
	}

	// 1. 尝试公共缓存站点（快速、无 P2P 握手开销）
	if item.InfoHash != "" {
		if raw, mirrorURL, ok := d.tryHTTPCaches(ctx, item.InfoHash); ok {
			if err := writeAtomic(outPath, raw); err != nil {
				return "", "", err
			}
			return outPath, mirrorURL, nil
		}
	}

	// 2. 通过 DHT / Tracker 拉取 BEP-9 元数据并组装标准 .torrent
	magnet := item.Magnet
	if magnet == "" && item.InfoHash != "" {
		magnet = "magnet:?xt=urn:btih:" + item.InfoHash
	}
	raw, err := d.fetchViaBitTorrent(ctx, magnet, item.Trackers)
	if err != nil {
		return "", "", err
	}
	if err := writeAtomic(outPath, raw); err != nil {
		return "", "", err
	}
	return outPath, "", nil
}

func (d *TorrentDownloader) tryHTTPCaches(ctx context.Context, infoHash string) ([]byte, string, bool) {
	upper := strings.ToUpper(strings.TrimSpace(infoHash))
	if len(upper) != 40 {
		return nil, "", false
	}
	mirrors := []string{
		fmt.Sprintf("https://itorrents.net/torrent/%s.torrent", upper),
		fmt.Sprintf("https://itorrents.org/torrent/%s.torrent", upper),
	}

	cacheCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	for _, u := range mirrors {
		data, err := d.httpClient.Get(cacheCtx, u, nil, false)
		if err != nil {
			continue
		}
		if isValidTorrentBytes(data) {
			return data, u, true
		}
	}
	return nil, "", false
}

func (d *TorrentDownloader) fetchViaBitTorrent(ctx context.Context, magnetURI string, extraTrackers []string) ([]byte, error) {
	t, err := d.btClient.AddMagnet(magnetURI)
	if err != nil {
		return nil, fmt.Errorf("add magnet: %w", err)
	}
	defer t.Drop()

	if len(extraTrackers) > 0 {
		t.AddTrackers([][]string{extraTrackers})
	}

	waitCtx, cancel := context.WithTimeout(ctx, d.btTimeout)
	defer cancel()

	select {
	case <-t.GotInfo():
	case <-waitCtx.Done():
		return nil, fmt.Errorf("fetch torrent metadata timeout (%s): %w", d.btTimeout, waitCtx.Err())
	}

	mi := t.Metainfo()
	// 若原 magnet 带有 tracker，补充进 announce-list
	if len(extraTrackers) > 0 && len(mi.AnnounceList) == 0 {
		if mi.Announce == "" {
			mi.Announce = extraTrackers[0]
		}
		tier := make([]string, len(extraTrackers))
		copy(tier, extraTrackers)
		mi.AnnounceList = [][]string{tier}
	}

	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return nil, fmt.Errorf("encode metainfo: %w", err)
	}
	return buf.Bytes(), nil
}

// BuildTorrentFilename 生成安全可读且唯一防冲突的 .torrent 文件名。
func BuildTorrentFilename(movie *model.Movie, item *model.TorrentItem) string {
	base := strings.TrimSpace(item.Name)
	base = strings.TrimSuffix(base, ".torrent")
	base = strings.TrimSpace(base)
	if base == "" && movie != nil {
		base = strings.TrimSpace(movie.Title)
	}
	if base == "" {
		base = "torrent"
	}
	base = reUnsafeFilename.ReplaceAllString(base, "_")
	base = strings.Trim(base, " ._")

	// 控制单文件名称长度，留出 hash 后缀与扩展名空间
	runes := []rune(base)
	if len(runes) > 80 {
		base = string(runes[:80])
	}

	hashSuffix := strings.ToLower(strings.TrimSpace(item.InfoHash))
	if len(hashSuffix) > 8 {
		hashSuffix = hashSuffix[:8]
	}

	var parts []string
	if movie != nil && movie.PostID != "" {
		parts = append(parts, movie.PostID)
	}
	if item.Tag != "" {
		tag := reUnsafeFilename.ReplaceAllString(strings.TrimSpace(item.Tag), "_")
		if tag != "" && !strings.Contains(base, tag) {
			parts = append(parts, tag)
		}
	}
	parts = append(parts, base)
	if hashSuffix != "" {
		parts = append(parts, hashSuffix)
	}
	return strings.Join(parts, "_") + ".torrent"
}

// IsValidTorrentFile 检查本地文件是否存在且为有效的 Bencode .torrent 文件。
func IsValidTorrentFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 32 {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return isValidTorrentBytes(raw)
}

func isValidTorrentBytes(data []byte) bool {
	if len(data) < 20 || data[0] != 'd' {
		return false
	}
	var mi metainfo.MetaInfo
	if err := bencode.Unmarshal(data, &mi); err != nil {
		return false
	}
	return len(mi.InfoBytes) > 0
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
