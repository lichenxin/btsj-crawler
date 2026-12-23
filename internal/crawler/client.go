package crawler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

var ErrRedirected = errors.New("unexpected redirect")

// Client 封装带连接池、指数退避重试与不自动跟随重定向检测能力的 HTTP 客户端。
type Client struct {
	httpClient   *http.Client
	noRedirHTTP  *http.Client
	userAgent    string
	maxRetries   int
	requestDelay time.Duration
}

// NewClient 创建一个适用于 btsj6 采集的 HTTP 客户端。
func NewClient(timeout, requestDelay time.Duration, maxRetries int) *Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if maxRetries <= 0 {
		maxRetries = 3
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	return &Client{
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   timeout,
		},
		noRedirHTTP: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		userAgent:    defaultUserAgent,
		maxRetries:   maxRetries,
		requestDelay: requestDelay,
	}
}

func (c *Client) sleepWithJitter(ctx context.Context, base time.Duration) error {
	if base <= 0 {
		return nil
	}
	// 添加 ±30% 的随机抖动以平滑请求节奏
	jitter := time.Duration(float64(base) * (0.7 + rand.Float64()*0.6))
	timer := time.NewTimer(jitter)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Get 发起 GET 请求并返回响应体，支持重试；当 disallowRedirect=true 时遇到 3xx 直接返回 ErrRedirected。
func (c *Client) Get(ctx context.Context, targetURL string, headers map[string]string, disallowRedirect bool) ([]byte, error) {
	var lastErr error
	hc := c.httpClient
	if disallowRedirect {
		hc = c.noRedirHTTP
	}

	for attempt := 0; attempt < c.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
			if err := c.sleepWithJitter(ctx, backoff); err != nil {
				return nil, err
			}
		} else if c.requestDelay > 0 {
			if err := c.sleepWithJitter(ctx, c.requestDelay); err != nil {
				return nil, err
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := hc.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode >= 300 && resp.StatusCode < 400 && disallowRedirect {
			loc := resp.Header.Get("Location")
			lastErr = fmt.Errorf("%w: status=%d location=%s", ErrRedirected, resp.StatusCode, loc)
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http status %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("http status %d for %s", resp.StatusCode, targetURL)
		}
		if readErr != nil {
			lastErr = readErr
			continue
		}
		return body, nil
	}

	return nil, fmt.Errorf("GET %s failed after %d attempts: %w", targetURL, c.maxRetries, lastErr)
}

// PostForm 发起 POST x-www-form-urlencoded 请求并返回响应体，支持重试。
func (c *Client) PostForm(ctx context.Context, targetURL string, form url.Values, headers map[string]string) ([]byte, error) {
	var lastErr error
	encoded := form.Encode()

	for attempt := 0; attempt < c.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
			if err := c.sleepWithJitter(ctx, backoff); err != nil {
				return nil, err
			}
		} else if c.requestDelay > 0 {
			if err := c.sleepWithJitter(ctx, c.requestDelay); err != nil {
				return nil, err
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
		req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http status %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("http status %d for %s", resp.StatusCode, targetURL)
		}
		if readErr != nil {
			lastErr = readErr
			continue
		}
		return body, nil
	}

	return nil, fmt.Errorf("POST %s failed after %d attempts: %w", targetURL, c.maxRetries, lastErr)
}
