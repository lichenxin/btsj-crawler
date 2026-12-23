package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"btsj-crawler/internal/model"
)

// Store 负责线程安全的 JSONL 持久化、断点续传去重与失败记录。
type Store struct {
	outDir     string
	jsonlPath  string
	failedPath string

	mu         sync.Mutex
	jsonlFile  *os.File
	failedFile *os.File
}

// NewStore 初始化输出目录和文件句柄。
func NewStore(outDir string) (*Store, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("create output dir: %w", err)
	}
	jsonlPath := filepath.Join(outDir, "torrents.jsonl")
	failedPath := filepath.Join(outDir, "failed.jsonl")

	jf, err := os.OpenFile(jsonlPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", jsonlPath, err)
	}
	ff, err := os.OpenFile(failedPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		jf.Close()
		return nil, fmt.Errorf("open %s: %w", failedPath, err)
	}

	return &Store{
		outDir:     outDir,
		jsonlPath:  jsonlPath,
		failedPath: failedPath,
		jsonlFile:  jf,
		failedFile: ff,
	}, nil
}

// Close 关闭底层文件句柄。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var err1, err2 error
	if s.jsonlFile != nil {
		err1 = s.jsonlFile.Close()
	}
	if s.failedFile != nil {
		err2 = s.failedFile.Close()
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// LoadSeenURLs 扫描已有 torrents.jsonl，返回已成功采集的 URL 集合用于断点续传。
func (s *Store) LoadSeenURLs() (map[string]struct{}, error) {
	seen := make(map[string]struct{})
	f, err := os.Open(s.jsonlPath)
	if err != nil {
		if os.IsNotExist(err) {
			return seen, nil
		}
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal([]byte(line), &item); err == nil && item.URL != "" {
			seen[item.URL] = struct{}{}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", s.jsonlPath, err)
	}
	return seen, nil
}

// LoadFailedURLs 从 failed.jsonl 读取去重后的失败 URL 列表（并排除已经在 torrents.jsonl 中成功的 URL）。
func (s *Store) LoadFailedURLs(seen map[string]struct{}) ([]string, error) {
	f, err := os.Open(s.failedPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	dedup := make(map[string]struct{})
	var urls []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 256*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec model.FailedRecord
		if err := json.Unmarshal([]byte(line), &rec); err == nil && rec.URL != "" {
			if _, ok := seen[rec.URL]; ok {
				continue
			}
			if _, dup := dedup[rec.URL]; !dup {
				dedup[rec.URL] = struct{}{}
				urls = append(urls, rec.URL)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", s.failedPath, err)
	}
	return urls, nil
}

// WriteMovie 线程安全地将单条影片记录追加写入 torrents.jsonl。
func (s *Store) WriteMovie(m *model.Movie) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.jsonlFile.Write(append(b, '\n')); err != nil {
		return err
	}
	return nil
}

// WriteFailed 线程安全地将失败记录追加写入 failed.jsonl。
func (s *Store) WriteFailed(rec model.FailedRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.failedFile.Write(append(b, '\n')); err != nil {
		return err
	}
	return nil
}

func (s *Store) JSONLPath() string  { return s.jsonlPath }
func (s *Store) FailedPath() string { return s.failedPath }
