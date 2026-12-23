package storage

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"btsj-crawler/internal/model"

	_ "modernc.org/sqlite"
)

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS movies (
    id              INTEGER PRIMARY KEY,
    post_id         TEXT,
    url             TEXT NOT NULL,
    title           TEXT NOT NULL,
    category        TEXT,
    source          TEXT,
    publish_date    TEXT,
    douban_url      TEXT,
    douban_rating   REAL,
    poster_url      TEXT,
    directors       TEXT NOT NULL DEFAULT '[]',
    writers         TEXT NOT NULL DEFAULT '[]',
    stars           TEXT NOT NULL DEFAULT '[]',
    genres          TEXT NOT NULL DEFAULT '[]',
    regions         TEXT NOT NULL DEFAULT '[]',
    languages       TEXT NOT NULL DEFAULT '[]',
    release_date    TEXT,
    year            INTEGER,
    runtime         TEXT,
    season          TEXT,
    episodes        TEXT,
    aliases         TEXT NOT NULL DEFAULT '[]',
    imdb_id         TEXT,
    raw_info        TEXT NOT NULL DEFAULT '{}',
    synopsis        TEXT,
    screenshots     TEXT NOT NULL DEFAULT '[]',
    torrent_count   INTEGER NOT NULL DEFAULT 0,
    primary_hash    TEXT,
    crawled_at      TEXT NOT NULL,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_movies_url          ON movies(url);
CREATE UNIQUE INDEX IF NOT EXISTS idx_movies_post_id      ON movies(post_id) WHERE post_id IS NOT NULL AND post_id <> '';
CREATE INDEX IF NOT EXISTS idx_movies_category            ON movies(category);
CREATE INDEX IF NOT EXISTS idx_movies_rating              ON movies(douban_rating DESC);
CREATE INDEX IF NOT EXISTS idx_movies_imdb                ON movies(imdb_id);
CREATE INDEX IF NOT EXISTS idx_movies_publish_date        ON movies(publish_date);
CREATE INDEX IF NOT EXISTS idx_movies_crawled_at          ON movies(crawled_at DESC);
CREATE INDEX IF NOT EXISTS idx_movies_created_at          ON movies(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_movies_updated_at          ON movies(updated_at DESC);

CREATE TABLE IF NOT EXISTS torrents (
    id              INTEGER PRIMARY KEY,
    movie_id        INTEGER NOT NULL REFERENCES movies(id) ON DELETE CASCADE,
    tag             TEXT,
    name            TEXT NOT NULL,
    down_page_url   TEXT,
    magnet          TEXT,
    info_hash       TEXT,
    trackers        TEXT NOT NULL DEFAULT '[]',
    torrent_url     TEXT,
    torrent_file    TEXT,
    magnet_error    TEXT,
    download_error  TEXT,
    crawled_at      TEXT NOT NULL,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_torrents_movie_id        ON torrents(movie_id);
CREATE INDEX IF NOT EXISTS idx_torrents_info_hash       ON torrents(info_hash);
CREATE INDEX IF NOT EXISTS idx_torrents_info_hash_lower ON torrents(LOWER(info_hash)) WHERE info_hash IS NOT NULL AND info_hash <> '';
CREATE INDEX IF NOT EXISTS idx_torrents_down_page_url   ON torrents(down_page_url) WHERE down_page_url IS NOT NULL AND down_page_url <> '';
CREATE INDEX IF NOT EXISTS idx_torrents_magnet          ON torrents(magnet) WHERE magnet IS NOT NULL AND magnet <> '';
CREATE INDEX IF NOT EXISTS idx_torrents_tag             ON torrents(tag);

CREATE TABLE IF NOT EXISTS failed_pages (
    id              INTEGER PRIMARY KEY,
    url             TEXT NOT NULL UNIQUE,
    error           TEXT,
    attempts        INTEGER NOT NULL DEFAULT 1,
    first_failed_at TEXT NOT NULL,
    last_attempt_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS crawl_runs (
    id               INTEGER PRIMARY KEY,
    cycle_no         INTEGER NOT NULL,
    started_at       TEXT NOT NULL,
    finished_at      TEXT,
    discovered       INTEGER NOT NULL DEFAULT 0,
    new_movies       INTEGER NOT NULL DEFAULT 0,
    refreshed_movies INTEGER NOT NULL DEFAULT 0,
    ok_count         INTEGER NOT NULL DEFAULT 0,
    fail_count       INTEGER NOT NULL DEFAULT 0,
    magnets          INTEGER NOT NULL DEFAULT 0,
    torrents_saved   INTEGER NOT NULL DEFAULT 0,
    torrents_skipped INTEGER NOT NULL DEFAULT 0,
    error            TEXT
);

CREATE VIEW IF NOT EXISTS v_torrent_downloads AS
SELECT m.id AS movie_id, m.post_id, m.url AS movie_url, m.title, m.category, m.publish_date,
       t.id AS torrent_id, t.tag, t.name AS torrent_name,
       t.down_page_url, t.magnet, t.info_hash, t.trackers,
       t.torrent_url, t.torrent_file, t.magnet_error, t.download_error
FROM movies m
JOIN torrents t ON t.movie_id = m.id;
`

// SQLiteStore 提供线程安全的 SQLite 持久化及 Web 查询能力。
type SQLiteStore struct {
	db     *sql.DB
	dbPath string
	mu     sync.Mutex // 串行化写事务，配合 WAL 支持并发读
}

// DBStats 汇总数据库当前存储概况。
type DBStats struct {
	Movies        int
	Torrents      int
	WithMagnet    int
	WithFile      int
	FailedPending int
}

// CrawlRunRecord 记录单轮采集统计。
type CrawlRunRecord struct {
	CycleNo         int
	StartedAt       time.Time
	FinishedAt      time.Time
	Discovered      int
	NewMovies       int
	RefreshedMovies int
	OKCount         int
	FailCount       int
	Magnets         int
	TorrentsSaved   int
	TorrentsSkipped int
	Error           string
}

// MovieListQuery 定义首页/搜索分页与多维度筛选参数。
type MovieListQuery struct {
	Keyword   string
	Category  string
	Region    string
	Year      int
	MinRating float64
	Sort      string // updated(默认) | added | rating
	Page      int
	PageSize  int
}

// RegionAliases 定义前端地区筛选标签与库中 regions 值的映射关系。
var RegionAliases = map[string][]string{
	"内地":  {"中国大陆", "大陆", "内地", "中国"},
	"美国":  {"美国"},
	"香港":  {"中国香港", "香港"},
	"台湾":  {"中国台湾", "台湾"},
	"日本":  {"日本"},
	"韩国":  {"韩国"},
	"英国":  {"英国"},
	"泰国":  {"泰国"},
	"法国":  {"法国"},
	"德国":  {"德国"},
	"印度":  {"印度"},
}

var reYear = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)

// ExtractYear 优先从上映/首播日期中提取四位数年份，缺失时回退发布日期。
func ExtractYear(releaseDate, publishDate string) sql.NullInt64 {
	for _, s := range []string{releaseDate, publishDate} {
		if m := reYear.FindStringSubmatch(s); len(m) > 1 {
			if y, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				return sql.NullInt64{Int64: y, Valid: true}
			}
		}
	}
	return sql.NullInt64{}
}

// MovieListItem 为首页列表展示的轻量影片信息。
type MovieListItem struct {
	ID             int64
	PostID         string
	PrimaryHash    string
	URL            string
	Title          string
	Category       string
	PosterURL      string
	DoubanRating   string
	PublishDate    string
	CrawledAt      string
	TorrentCount   int
	HasMagnet      bool
	HasTorrentFile bool
}

// TorrentDownloadRecord 为下载接口返回的种子关联信息。
type TorrentDownloadRecord struct {
	MovieID     int64
	PrimaryHash string
	Movie       model.Movie
	Torrent     model.TorrentItem
}

// OpenSQLite 打开（或创建）SQLite 数据库并初始化 WAL 模式与表结构。
func OpenSQLite(dbPath string) (*SQLiteStore, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("db path is empty")
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
	}

	dsn := dbPath
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", dbPath, err)
	}

	if _, err := db.Exec(sqliteSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init sqlite schema: %w", err)
	}
	if err := migrateSQLite(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate sqlite schema: %w", err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 4;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("set user_version: %w", err)
	}

	return &SQLiteStore{
		db:     db,
		dbPath: dbPath,
	}, nil
}

func migrateSQLite(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(movies)`)
	if err != nil {
		return err
	}
	hasYear := false
	hasPrimaryHash := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "year" {
			hasYear = true
		}
		if name == "primary_hash" {
			hasPrimaryHash = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if !hasYear {
		if _, err := db.Exec(`ALTER TABLE movies ADD COLUMN year INTEGER;`); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_movies_year ON movies(year);`); err != nil {
		return err
	}

	if !hasPrimaryHash {
		if _, err := db.Exec(`ALTER TABLE movies ADD COLUMN primary_hash TEXT;`); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_movies_primary_hash ON movies(primary_hash) WHERE primary_hash IS NOT NULL AND primary_hash <> '';`); err != nil {
		return err
	}

	// 回填尚未计算 primary_hash 的历史记录
	if _, err := db.Exec(`
UPDATE movies
SET primary_hash = (
	SELECT LOWER(t.info_hash) FROM torrents t
	WHERE t.movie_id = movies.id AND t.info_hash IS NOT NULL AND t.info_hash <> ''
	ORDER BY t.id ASC LIMIT 1
)
WHERE primary_hash IS NULL OR primary_hash = '';
`); err != nil {
		return err
	}

	// 回填尚未计算 year 的历史记录
	type pendingYear struct {
		id   int64
		year int64
	}
	pRows, err := db.Query(`SELECT id, COALESCE(release_date, ''), COALESCE(publish_date, '') FROM movies WHERE year IS NULL`)
	if err != nil {
		return err
	}
	var updates []pendingYear
	for pRows.Next() {
		var id int64
		var rel, pub string
		if err := pRows.Scan(&id, &rel, &pub); err != nil {
			pRows.Close()
			return err
		}
		if y := ExtractYear(rel, pub); y.Valid {
			updates = append(updates, pendingYear{id: id, year: y.Int64})
		}
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return err
	}
	pRows.Close()

	if len(updates) > 0 {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		stmt, err := tx.Prepare(`UPDATE movies SET year = ? WHERE id = ?`)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		for _, u := range updates {
			if _, err := stmt.Exec(u.year, u.id); err != nil {
				stmt.Close()
				_ = tx.Rollback()
				return err
			}
		}
		stmt.Close()
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	// 检查 crawl_runs 是否存在 torrents_skipped 列
	crRows, err := db.Query(`PRAGMA table_info(crawl_runs)`)
	if err != nil {
		return err
	}
	hasSkipped := false
	for crRows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := crRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			crRows.Close()
			return err
		}
		if name == "torrents_skipped" {
			hasSkipped = true
		}
	}
	if err := crRows.Err(); err != nil {
		crRows.Close()
		return err
	}
	crRows.Close()
	if !hasSkipped {
		if _, err := db.Exec(`ALTER TABLE crawl_runs ADD COLUMN torrents_skipped INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return err
		}
	}

	// 确保已有历史库上也会创建去重所需部分索引
	for _, ddl := range []string{
		`CREATE INDEX IF NOT EXISTS idx_torrents_info_hash_lower ON torrents(LOWER(info_hash)) WHERE info_hash IS NOT NULL AND info_hash <> '';`,
		`CREATE INDEX IF NOT EXISTS idx_torrents_down_page_url ON torrents(down_page_url) WHERE down_page_url IS NOT NULL AND down_page_url <> '';`,
		`CREATE INDEX IF NOT EXISTS idx_torrents_magnet ON torrents(magnet) WHERE magnet IS NOT NULL AND magnet <> '';`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			return err
		}
	}
	return nil
}

// Close 关闭数据库连接池。
func (s *SQLiteStore) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// Path 返回数据库文件路径。
func (s *SQLiteStore) Path() string {
	return s.dbPath
}

// SaveMovie 在单个事务内 upsert 影片及其种子列表，若旧记录已有 torrent_file 则自动保留。
func (s *SQLiteStore) SaveMovie(ctx context.Context, m *model.Movie) error {
	if m == nil || strings.TrimSpace(m.URL) == "" {
		return fmt.Errorf("invalid movie or empty url")
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	crawledAt := m.CrawledAt
	if crawledAt.IsZero() {
		crawledAt = time.Now().UTC()
	}
	crawledStr := crawledAt.UTC().Format(time.RFC3339Nano)

	directorsJSON := marshalJSONSlice(m.Directors)
	writersJSON := marshalJSONSlice(m.Writers)
	starsJSON := marshalJSONSlice(m.Stars)
	genresJSON := marshalJSONSlice(m.Genres)
	regionsJSON := marshalJSONSlice(m.Regions)
	languagesJSON := marshalJSONSlice(m.Languages)
	aliasesJSON := marshalJSONSlice(m.Aliases)
	screenshotsJSON := marshalJSONSlice(m.Screenshots)
	rawInfoJSON := marshalJSONMap(m.RawInfo)
	ratingVal := parseNullableRating(m.DoubanRating)
	yearVal := ExtractYear(m.ReleaseDate, m.PublishDate)

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var movieID int64
	err = tx.QueryRowContext(ctx, `
INSERT INTO movies (
	post_id, url, title, category, source, publish_date,
	douban_url, douban_rating, poster_url,
	directors, writers, stars, genres, regions, languages,
	release_date, year, runtime, season, episodes, aliases, imdb_id,
	raw_info, synopsis, screenshots, torrent_count,
	crawled_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(url) DO UPDATE SET
	post_id = excluded.post_id,
	title = excluded.title,
	category = excluded.category,
	source = excluded.source,
	publish_date = excluded.publish_date,
	douban_url = excluded.douban_url,
	douban_rating = excluded.douban_rating,
	poster_url = excluded.poster_url,
	directors = excluded.directors,
	writers = excluded.writers,
	stars = excluded.stars,
	genres = excluded.genres,
	regions = excluded.regions,
	languages = excluded.languages,
	release_date = excluded.release_date,
	year = excluded.year,
	runtime = excluded.runtime,
	season = excluded.season,
	episodes = excluded.episodes,
	aliases = excluded.aliases,
	imdb_id = excluded.imdb_id,
	raw_info = excluded.raw_info,
	synopsis = excluded.synopsis,
	screenshots = excluded.screenshots,
	torrent_count = excluded.torrent_count,
	crawled_at = excluded.crawled_at,
	updated_at = excluded.updated_at
RETURNING id
`,
		nullIfEmpty(m.PostID), m.URL, m.Title, nullIfEmpty(m.Category), nullIfEmpty(m.Source), nullIfEmpty(m.PublishDate),
		nullIfEmpty(m.DoubanURL), ratingVal, nullIfEmpty(m.PosterURL),
		directorsJSON, writersJSON, starsJSON, genresJSON, regionsJSON, languagesJSON,
		nullIfEmpty(m.ReleaseDate), yearVal, nullIfEmpty(m.Runtime), nullIfEmpty(m.Season), nullIfEmpty(m.Episodes), aliasesJSON, nullIfEmpty(m.IMDbID),
		rawInfoJSON, nullIfEmpty(m.Synopsis), screenshotsJSON, len(m.Torrents),
		crawledStr, nowStr, nowStr,
	).Scan(&movieID)
	if err != nil {
		return fmt.Errorf("upsert movie %s: %w", m.URL, err)
	}

	// 仅加载当前影片的已有种子记录，其余跨影片指纹通过索引点查验证（避免每部影片全表扫描 torrents）
	type existingRow struct {
		id          int64
		torrentFile string
		torrentURL  string
	}
	ownRowsByKey := make(map[string]existingRow)

	rows, err := tx.QueryContext(ctx, `
SELECT id, COALESCE(info_hash, ''), COALESCE(down_page_url, ''), COALESCE(magnet, ''), COALESCE(torrent_file, ''), COALESCE(torrent_url, '')
FROM torrents
WHERE movie_id = ?
`, movieID)
	if err != nil {
		return fmt.Errorf("query existing torrents: %w", err)
	}
	for rows.Next() {
		var tid int64
		var ih, dp, mag, tf, tu string
		if err := rows.Scan(&tid, &ih, &dp, &mag, &tf, &tu); err != nil {
			rows.Close()
			return err
		}
		keys := model.TorrentKeys(&model.TorrentItem{InfoHash: ih, DownPageURL: dp, Magnet: mag})
		for _, k := range keys {
			ownRowsByKey[k] = existingRow{id: tid, torrentFile: tf, torrentURL: tu}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if len(m.Torrents) > 0 {
		chkIHStmt, err := tx.PrepareContext(ctx, `SELECT 1 FROM torrents WHERE LOWER(info_hash) = ? AND movie_id != ? LIMIT 1`)
		if err != nil {
			return err
		}
		defer chkIHStmt.Close()

		chkMagStmt, err := tx.PrepareContext(ctx, `SELECT 1 FROM torrents WHERE magnet = ? AND movie_id != ? LIMIT 1`)
		if err != nil {
			return err
		}
		defer chkMagStmt.Close()

		chkDPStmt, err := tx.PrepareContext(ctx, `SELECT 1 FROM torrents WHERE down_page_url = ? AND movie_id != ? LIMIT 1`)
		if err != nil {
			return err
		}
		defer chkDPStmt.Close()

		existsElsewhere := func(t *model.TorrentItem) (bool, error) {
			var dummy int
			if ih := strings.ToLower(strings.TrimSpace(t.InfoHash)); ih != "" {
				err := chkIHStmt.QueryRowContext(ctx, ih, movieID).Scan(&dummy)
				if err == nil {
					return true, nil
				}
				if err != sql.ErrNoRows {
					return false, err
				}
			}
			if mag := strings.TrimSpace(t.Magnet); mag != "" {
				err := chkMagStmt.QueryRowContext(ctx, mag, movieID).Scan(&dummy)
				if err == nil {
					return true, nil
				}
				if err != sql.ErrNoRows {
					return false, err
				}
			}
			if dp := strings.TrimSpace(t.DownPageURL); dp != "" {
				err := chkDPStmt.QueryRowContext(ctx, dp, movieID).Scan(&dummy)
				if err == nil {
					return true, nil
				}
				if err != sql.ErrNoRows {
					return false, err
				}
			}
			return false, nil
		}

		insertStmt, err := tx.PrepareContext(ctx, `
INSERT INTO torrents (
	movie_id, tag, name, down_page_url, magnet, info_hash,
	trackers, torrent_url, torrent_file, magnet_error, download_error,
	crawled_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`)
		if err != nil {
			return err
		}
		defer insertStmt.Close()

		updateStmt, err := tx.PrepareContext(ctx, `
UPDATE torrents
SET tag = ?, name = ?, down_page_url = COALESCE(NULLIF(?, ''), down_page_url),
    magnet = COALESCE(NULLIF(?, ''), magnet),
    info_hash = COALESCE(NULLIF(?, ''), info_hash),
    trackers = ?,
    torrent_url = COALESCE(NULLIF(?, ''), torrent_url),
    torrent_file = COALESCE(NULLIF(?, ''), torrent_file),
    magnet_error = ?,
    download_error = ?,
    crawled_at = ?,
    updated_at = ?
WHERE id = ?
`)
		if err != nil {
			return err
		}
		defer updateStmt.Close()

		batchSeen := make(map[string]struct{})
		for _, t := range m.Torrents {
			keys := model.TorrentKeys(&t)

			// 同一批输入内先去重
			inBatchDup := false
			for _, k := range keys {
				if _, ok := batchSeen[k]; ok {
					inBatchDup = true
					break
				}
			}
			if inBatchDup {
				continue
			}

			// 先看当前影片是否已有该种子；若没有再通过索引检查是否归属其他影片
			var ownMatch *existingRow
			for _, k := range keys {
				if row, ok := ownRowsByKey[k]; ok {
					rCopy := row
					ownMatch = &rCopy
					break
				}
			}
			if ownMatch == nil {
				dupGlobal, err := existsElsewhere(&t)
				if err != nil {
					return fmt.Errorf("check global torrent dedup: %w", err)
				}
				if dupGlobal {
					continue
				}
			}

			for _, k := range keys {
				batchSeen[k] = struct{}{}
			}

			tFile := strings.TrimSpace(t.TorrentFile)
			tURL := strings.TrimSpace(t.TorrentURL)
			if ownMatch != nil {
				if tFile == "" {
					tFile = ownMatch.torrentFile
				}
				if tURL == "" {
					tURL = ownMatch.torrentURL
				}
				if _, err := updateStmt.ExecContext(ctx,
					nullIfEmpty(t.Tag),
					t.Name,
					strings.TrimSpace(t.DownPageURL),
					strings.TrimSpace(t.Magnet),
					strings.ToLower(strings.TrimSpace(t.InfoHash)),
					marshalJSONSlice(t.Trackers),
					tURL,
					tFile,
					nullIfEmpty(t.Error),
					nullIfEmpty(t.DownloadErr),
					crawledStr,
					nowStr,
					ownMatch.id,
				); err != nil {
					return fmt.Errorf("update torrent %q: %w", t.Name, err)
				}
				continue
			}

			if _, err := insertStmt.ExecContext(ctx,
				movieID,
				nullIfEmpty(t.Tag),
				t.Name,
				nullIfEmpty(t.DownPageURL),
				nullIfEmpty(t.Magnet),
				nullIfEmpty(strings.ToLower(t.InfoHash)),
				marshalJSONSlice(t.Trackers),
				nullIfEmpty(tURL),
				nullIfEmpty(tFile),
				nullIfEmpty(t.Error),
				nullIfEmpty(t.DownloadErr),
				crawledStr,
				nowStr,
				nowStr,
			); err != nil {
				return fmt.Errorf("insert torrent %q: %w", t.Name, err)
			}
		}
	}

	// 按实际留存行数同步 torrent_count 与 primary_hash
	if _, err := tx.ExecContext(ctx, `
UPDATE movies
SET torrent_count = (SELECT COUNT(*) FROM torrents WHERE movie_id = ?),
    primary_hash = (SELECT LOWER(info_hash) FROM torrents WHERE movie_id = ? AND info_hash IS NOT NULL AND info_hash <> '' ORDER BY id ASC LIMIT 1)
WHERE id = ?
`, movieID, movieID, movieID); err != nil {
		return fmt.Errorf("sync torrent_count and primary_hash: %w", err)
	}

	// 若该 URL 之前在 failed_pages 队列，成功入库后自动清除
	if _, err := tx.ExecContext(ctx, `DELETE FROM failed_pages WHERE url = ?`, m.URL); err != nil {
		return fmt.Errorf("clear failed_pages: %w", err)
	}

	return tx.Commit()
}

// MarkFailed 将失败页面写入（或累加重试次数更新）failed_pages 队列。
func (s *SQLiteStore) MarkFailed(ctx context.Context, rec model.FailedRecord) error {
	if strings.TrimSpace(rec.URL) == "" {
		return nil
	}
	ts := rec.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	tsStr := ts.UTC().Format(time.RFC3339Nano)

	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO failed_pages (url, error, attempts, first_failed_at, last_attempt_at)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT(url) DO UPDATE SET
	error = excluded.error,
	attempts = attempts + 1,
	last_attempt_at = excluded.last_attempt_at
`, rec.URL, rec.Error, tsStr, tsStr)
	return err
}

// LoadExistingTorrentKeys 返回库中所有已有种子的指纹集合（ih:/mag:/dp:），用于采集期跳过已存在种子。
func (s *SQLiteStore) LoadExistingTorrentKeys(ctx context.Context) (map[string]struct{}, error) {
	keys := make(map[string]struct{})
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(info_hash, ''), COALESCE(magnet, ''), COALESCE(down_page_url, '') FROM torrents`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ih, mag, dp string
		if err := rows.Scan(&ih, &mag, &dp); err != nil {
			return nil, err
		}
		for _, k := range model.TorrentKeys(&model.TorrentItem{InfoHash: ih, Magnet: mag, DownPageURL: dp}) {
			keys[k] = struct{}{}
		}
	}
	return keys, rows.Err()
}

// LoadSeenURLs 读取 SQLite 中已入库的所有影片 URL。
func (s *SQLiteStore) LoadSeenURLs(ctx context.Context) (map[string]struct{}, error) {
	seen := make(map[string]struct{})
	rows, err := s.db.QueryContext(ctx, `SELECT url FROM movies`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		if u != "" {
			seen[u] = struct{}{}
		}
	}
	return seen, rows.Err()
}

// LoadFailedURLs 返回 failed_pages 中尚未成功的 URL（排除 seen）。
func (s *SQLiteStore) LoadFailedURLs(ctx context.Context, seen map[string]struct{}) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT url FROM failed_pages ORDER BY last_attempt_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var urls []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		if _, ok := seen[u]; ok {
			continue
		}
		urls = append(urls, u)
	}
	return urls, rows.Err()
}

// RecordCrawlRun 写入一轮持续采集的运行记录。
func (s *SQLiteStore) RecordCrawlRun(ctx context.Context, r CrawlRunRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO crawl_runs (
	cycle_no, started_at, finished_at, discovered, new_movies, refreshed_movies,
	ok_count, fail_count, magnets, torrents_saved, torrents_skipped, error
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		r.CycleNo,
		r.StartedAt.UTC().Format(time.RFC3339Nano),
		r.FinishedAt.UTC().Format(time.RFC3339Nano),
		r.Discovered,
		r.NewMovies,
		r.RefreshedMovies,
		r.OKCount,
		r.FailCount,
		r.Magnets,
		r.TorrentsSaved,
		r.TorrentsSkipped,
		nullIfEmpty(r.Error),
	)
	return err
}

// Stats 返回数据库当前统计数字。
func (s *SQLiteStore) Stats(ctx context.Context) (DBStats, error) {
	var st DBStats
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM movies`).Scan(&st.Movies); err != nil {
		return st, err
	}
	if err := s.db.QueryRowContext(ctx, `
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN magnet IS NOT NULL AND magnet <> '' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN torrent_file IS NOT NULL AND torrent_file <> '' THEN 1 ELSE 0 END), 0)
FROM torrents
`).Scan(&st.Torrents, &st.WithMagnet, &st.WithFile); err != nil {
		return st, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM failed_pages`).Scan(&st.FailedPending); err != nil {
		return st, err
	}
	return st, nil
}

// ImportJSONL 将已有的 torrents.jsonl 批量回填到 SQLite 中。
func (s *SQLiteStore) ImportJSONL(ctx context.Context, jsonlPath string) (int, error) {
	f, err := os.Open(jsonlPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	imported := 0
	for scanner.Scan() {
		if ctx.Err() != nil {
			return imported, ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var m model.Movie
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return imported, fmt.Errorf("unmarshal jsonl line: %w", err)
		}
		if err := s.SaveMovie(ctx, &m); err != nil {
			return imported, err
		}
		imported++
	}
	if err := scanner.Err(); err != nil {
		return imported, err
	}
	return imported, nil
}

// ListMovies 分页查询/搜索影片列表，供 Web 首页使用。
func (s *SQLiteStore) ListMovies(ctx context.Context, q MovieListQuery) ([]MovieListItem, int, error) {
	if q.Page <= 0 {
		q.Page = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = 30
	}
	if q.PageSize > 60 {
		q.PageSize = 60
	}

	var where []string
	var args []any

	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		pat := "%" + escapeLike(kw) + "%"
		where = append(where, `(
			m.title LIKE ? ESCAPE '\' OR
			m.aliases LIKE ? ESCAPE '\' OR
			m.directors LIKE ? ESCAPE '\' OR
			m.stars LIKE ? ESCAPE '\' OR
			m.synopsis LIKE ? ESCAPE '\' OR
			m.imdb_id LIKE ? ESCAPE '\' OR
			m.post_id = ?
		)`)
		args = append(args, pat, pat, pat, pat, pat, pat, kw)
	}
	if cat := strings.TrimSpace(q.Category); cat != "" {
		where = append(where, `m.category = ?`)
		args = append(args, cat)
	}
	if reg := strings.TrimSpace(q.Region); reg != "" {
		aliases := RegionAliases[reg]
		if len(aliases) == 0 {
			aliases = []string{reg}
		}
		placeholders := make([]string, len(aliases))
		for i, a := range aliases {
			placeholders[i] = "?"
			args = append(args, a)
		}
		where = append(where, fmt.Sprintf(`EXISTS (SELECT 1 FROM json_each(m.regions) je WHERE je.value IN (%s))`, strings.Join(placeholders, ",")))
	}
	if q.Year > 0 {
		where = append(where, `m.year = ?`)
		args = append(args, q.Year)
	}
	if q.MinRating > 0 {
		where = append(where, `m.douban_rating IS NOT NULL AND m.douban_rating >= ?`)
		args = append(args, q.MinRating)
	}
	// 严格使用种子 info_hash 作为详情路由标识：通过冗余索引列 primary_hash 快速过滤
	where = append(where, `m.primary_hash IS NOT NULL AND m.primary_hash <> ''`)

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}

	var total int
	countSQL := `SELECT COUNT(*) FROM movies m ` + whereSQL
	if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	orderSQL := `ORDER BY m.updated_at DESC, m.id DESC`
	switch q.Sort {
	case "added", "created":
		orderSQL = `ORDER BY m.created_at DESC, m.id DESC`
	case "rating":
		orderSQL = `ORDER BY m.douban_rating IS NULL, m.douban_rating DESC, m.id DESC`
	case "updated", "latest", "publish", "":
		orderSQL = `ORDER BY m.updated_at DESC, m.id DESC`
	}

	offset := (q.Page - 1) * q.PageSize
	listSQL := fmt.Sprintf(`
SELECT
	m.id,
	COALESCE(m.post_id, ''),
	COALESCE(m.primary_hash, ''),
	m.url,
	m.title,
	COALESCE(m.category, ''),
	COALESCE(m.poster_url, ''),
	m.douban_rating,
	COALESCE(m.publish_date, ''),
	m.crawled_at,
	m.torrent_count,
	EXISTS(SELECT 1 FROM torrents t WHERE t.movie_id = m.id AND t.magnet IS NOT NULL AND t.magnet <> '') AS has_magnet,
	EXISTS(SELECT 1 FROM torrents t WHERE t.movie_id = m.id AND t.torrent_file IS NOT NULL AND t.torrent_file <> '') AS has_file
FROM movies m
%s
%s
LIMIT ? OFFSET ?
`, whereSQL, orderSQL)

	listArgs := append(append([]any(nil), args...), q.PageSize, offset)
	rows, err := s.db.QueryContext(ctx, listSQL, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items := make([]MovieListItem, 0, q.PageSize)
	for rows.Next() {
		var it MovieListItem
		var rating sql.NullFloat64
		var hasMag, hasFile int
		if err := rows.Scan(
			&it.ID,
			&it.PostID,
			&it.PrimaryHash,
			&it.URL,
			&it.Title,
			&it.Category,
			&it.PosterURL,
			&rating,
			&it.PublishDate,
			&it.CrawledAt,
			&it.TorrentCount,
			&hasMag,
			&hasFile,
		); err != nil {
			return nil, 0, err
		}
		if rating.Valid {
			it.DoubanRating = strconv.FormatFloat(rating.Float64, 'f', 1, 64)
		}
		it.HasMagnet = hasMag == 1
		it.HasTorrentFile = hasFile == 1
		items = append(items, it)
	}
	return items, total, rows.Err()
}

// ListCategories 返回库中所有影片分类（按数量倒序）。
func (s *SQLiteStore) ListCategories(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT category FROM movies
WHERE category IS NOT NULL AND category <> ''
GROUP BY category
ORDER BY COUNT(*) DESC, category ASC
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cats []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		cats = append(cats, c)
	}
	return cats, rows.Err()
}

// GetMovieDetailByHash 根据任意一个关联种子的 info_hash 查询所属影片完整元数据及其全部种子列表。
func (s *SQLiteStore) GetMovieDetailByHash(ctx context.Context, infoHash string) (*model.Movie, error) {
	h := strings.ToLower(strings.TrimSpace(infoHash))
	if h == "" {
		return nil, sql.ErrNoRows
	}
	var movieID int64
	err := s.db.QueryRowContext(ctx, `
SELECT movie_id FROM torrents
WHERE LOWER(info_hash) = ?
ORDER BY id ASC
LIMIT 1
`, h).Scan(&movieID)
	if err != nil {
		return nil, err
	}
	return s.GetMovieDetail(ctx, movieID)
}

// GetMovieDetail 查询单个影片完整元数据及其全部种子列表。
func (s *SQLiteStore) GetMovieDetail(ctx context.Context, id int64) (*model.Movie, error) {
	var (
		m                                                      model.Movie
		postID, cat, src, pubDate, dbURL, poster               sql.NullString
		rating                                                 sql.NullFloat64
		dirJSON, wriJSON, starJSON, genJSON, regJSON, langJSON string
		relDate, runtime, season, episodes, imdbID, syn        sql.NullString
		aliasJSON, rawInfoJSON, shotsJSON, crawledStr          string
		torrentCount                                           int
	)

	err := s.db.QueryRowContext(ctx, `
SELECT
	id, post_id, url, title, category, source, publish_date,
	douban_url, douban_rating, poster_url,
	directors, writers, stars, genres, regions, languages,
	release_date, runtime, season, episodes, aliases, imdb_id,
	raw_info, synopsis, screenshots, torrent_count, crawled_at
FROM movies WHERE id = ?
`, id).Scan(
		&m.ID, &postID, &m.URL, &m.Title, &cat, &src, &pubDate,
		&dbURL, &rating, &poster,
		&dirJSON, &wriJSON, &starJSON, &genJSON, &regJSON, &langJSON,
		&relDate, &runtime, &season, &episodes, &aliasJSON, &imdbID,
		&rawInfoJSON, &syn, &shotsJSON, &torrentCount, &crawledStr,
	)
	if err != nil {
		return nil, err
	}

	m.PostID = postID.String
	m.Category = cat.String
	m.Source = src.String
	m.PublishDate = pubDate.String
	m.DoubanURL = dbURL.String
	if rating.Valid {
		m.DoubanRating = strconv.FormatFloat(rating.Float64, 'f', 1, 64)
	}
	m.PosterURL = poster.String
	m.Directors = unmarshalJSONSlice(dirJSON)
	m.Writers = unmarshalJSONSlice(wriJSON)
	m.Stars = unmarshalJSONSlice(starJSON)
	m.Genres = unmarshalJSONSlice(genJSON)
	m.Regions = unmarshalJSONSlice(regJSON)
	m.Languages = unmarshalJSONSlice(langJSON)
	m.ReleaseDate = relDate.String
	m.Runtime = runtime.String
	m.Season = season.String
	m.Episodes = episodes.String
	m.Aliases = unmarshalJSONSlice(aliasJSON)
	m.IMDbID = imdbID.String
	m.RawInfo = unmarshalJSONMap(rawInfoJSON)
	m.Synopsis = syn.String
	m.Screenshots = unmarshalJSONSlice(shotsJSON)
	if t, err := time.Parse(time.RFC3339Nano, crawledStr); err == nil {
		m.CrawledAt = t
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT
	id, COALESCE(tag, ''), name, COALESCE(down_page_url, ''),
	COALESCE(magnet, ''), COALESCE(info_hash, ''), trackers,
	COALESCE(torrent_url, ''), COALESCE(torrent_file, ''),
	COALESCE(magnet_error, ''), COALESCE(download_error, '')
FROM torrents
WHERE movie_id = ?
ORDER BY id ASC
`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var t model.TorrentItem
		var trJSON string
		if err := rows.Scan(
			&t.ID, &t.Tag, &t.Name, &t.DownPageURL,
			&t.Magnet, &t.InfoHash, &trJSON,
			&t.TorrentURL, &t.TorrentFile,
			&t.Error, &t.DownloadErr,
		); err != nil {
			return nil, err
		}
		t.Trackers = unmarshalJSONSlice(trJSON)
		m.Torrents = append(m.Torrents, t)
	}
	return &m, rows.Err()
}

// GetTorrentForDownload 根据 torrent ID 读取下载所需信息。
func (s *SQLiteStore) GetTorrentForDownload(ctx context.Context, torrentID int64) (*TorrentDownloadRecord, error) {
	var rec TorrentDownloadRecord
	var postID sql.NullString
	var primaryHash string
	var trJSON string
	err := s.db.QueryRowContext(ctx, `
SELECT
	m.id, m.post_id, m.url, m.title,
	COALESCE((SELECT LOWER(t2.info_hash) FROM torrents t2 WHERE t2.movie_id = m.id AND t2.info_hash IS NOT NULL AND t2.info_hash <> '' ORDER BY t2.id ASC LIMIT 1), ''),
	t.id, COALESCE(t.tag, ''), t.name, COALESCE(t.down_page_url, ''),
	COALESCE(t.magnet, ''), COALESCE(t.info_hash, ''), t.trackers,
	COALESCE(t.torrent_url, ''), COALESCE(t.torrent_file, '')
FROM torrents t
JOIN movies m ON m.id = t.movie_id
WHERE t.id = ?
`, torrentID).Scan(
		&rec.MovieID, &postID, &rec.Movie.URL, &rec.Movie.Title, &primaryHash,
		&rec.Torrent.ID, &rec.Torrent.Tag, &rec.Torrent.Name, &rec.Torrent.DownPageURL,
		&rec.Torrent.Magnet, &rec.Torrent.InfoHash, &trJSON,
		&rec.Torrent.TorrentURL, &rec.Torrent.TorrentFile,
	)
	if err != nil {
		return nil, err
	}
	rec.PrimaryHash = primaryHash
	if rec.PrimaryHash == "" {
		rec.PrimaryHash = strings.ToLower(rec.Torrent.InfoHash)
	}
	rec.Movie.ID = rec.MovieID
	rec.Movie.PostID = postID.String
	rec.Torrent.Trackers = unmarshalJSONSlice(trJSON)
	return &rec, nil
}

// UpdateTorrentFile 在按需下载 .torrent 后回写数据库记录。
func (s *SQLiteStore) UpdateTorrentFile(ctx context.Context, torrentID int64, torrentURL, torrentFile, dlErr string) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
UPDATE torrents
SET torrent_url = COALESCE(NULLIF(?, ''), torrent_url),
    torrent_file = COALESCE(NULLIF(?, ''), torrent_file),
    download_error = ?,
    updated_at = ?
WHERE id = ?
`, torrentURL, torrentFile, nullIfEmpty(dlErr), nowStr, torrentID)
	return err
}

func marshalJSONSlice(s []string) string {
	if len(s) == 0 {
		return "[]"
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func marshalJSONMap(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalJSONSlice(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func unmarshalJSONMap(raw string) map[string]string {
	if raw == "" || raw == "{}" {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func nullIfEmpty(s string) sql.NullString {
	s = strings.TrimSpace(s)
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func parseNullableRating(s string) sql.NullFloat64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return sql.NullFloat64{}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: v, Valid: true}
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
