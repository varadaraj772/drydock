// Package s3 implements the small Subset of the Amazon S3 API Drydock needs
// for off-site backups using only the Go standard library. Requests are signed
// with AWS Signature Version 4 and work with AWS S3, Cloudflare R2, Backblaze
// B2 and MinIO-compatible endpoints.
package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// ErrNotFound reports a missing object.
var ErrNotFound = errors.New("s3: object not found")

// Config describes one bucket connection. AccessKey and SecretKey are only
// used to sign requests and are never logged.
type Config struct {
	Endpoint       string
	Region         string
	Bucket         string
	Prefix         string
	AccessKey      string
	SecretKey      string
	ForcePathStyle bool
}

// Client is a minimal SigV4 S3 client.
type Client struct {
	cfg       Config
	endpoint  *url.URL
	http      *http.Client
	now       func() time.Time
	pathStyle bool
}

// Object is one remote object returned by ListObjects.
type Object struct {
	Key          string
	Size         int64
	LastModified time.Time
	ETag         string
}

// NewClient validates cfg and prepares a client. A nil httpClient uses a
// bounded default client.
func NewClient(cfg Config, httpClient *http.Client) (*Client, error) {
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.Region = strings.TrimSpace(cfg.Region)
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	cfg.Prefix = strings.TrimSpace(cfg.Prefix)
	if cfg.Bucket == "" {
		return nil, errors.New("s3: bucket is required")
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3: access key and secret key are required")
	}
	customEndpoint := cfg.Endpoint != ""
	if !customEndpoint {
		if cfg.Region == "" || strings.EqualFold(cfg.Region, "auto") {
			cfg.Region = "us-east-1"
		}
		cfg.Endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	} else if cfg.Region == "" {
		cfg.Region = "auto"
	}
	parsed, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("s3: invalid endpoint: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("s3: endpoint must use http or https")
	}
	if parsed.Host == "" {
		return nil, errors.New("s3: endpoint needs a host")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""

	pathStyle := cfg.ForcePathStyle
	if !pathStyle && customEndpoint {
		host := strings.ToLower(parsed.Hostname())
		// AWS S3 endpoints support virtual-hosted-style buckets. Custom
		// S3-compatible endpoints default to path-style addressing so R2, B2
		// and MinIO work without per-bucket DNS.
		if !strings.HasSuffix(host, ".amazonaws.com") && !strings.HasSuffix(host, ".amazonaws.com.cn") {
			pathStyle = true
		}
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	return &Client{
		cfg:       cfg,
		endpoint:  parsed,
		http:      httpClient,
		now:       func() time.Time { return time.Now().UTC() },
		pathStyle: pathStyle,
	}, nil
}

// Config returns the normalized client configuration.
func (c *Client) Config() Config { return c.cfg }

// Addressing reports "path" or "virtual" for diagnostics.
func (c *Client) Addressing() string {
	if c.pathStyle {
		return "path"
	}
	return "virtual"
}

// Probe verifies credentials and bucket access with a one-object listing.
func (c *Client) Probe(ctx context.Context, prefix string) error {
	_, err := c.listPage(ctx, prefix, 1, "")
	return err
}

// PutObject uploads a byte slice.
func (c *Client) PutObject(ctx context.Context, key string, data []byte) error {
	return c.put(ctx, key, bytes.NewReader(data), int64(len(data)), sha256Hex(data))
}

// PutFile uploads a local file without loading it all into memory.
func (c *Client) PutFile(ctx context.Context, key, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("s3: open %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("s3: stat %s: %w", path, err)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return fmt.Errorf("s3: hash %s: %w", path, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("s3: rewind %s: %w", path, err)
	}
	return c.put(ctx, key, f, info.Size(), hex.EncodeToString(hash.Sum(nil)))
}

func (c *Client) put(ctx context.Context, key string, body io.Reader, size int64, payloadHash string) error {
	req, err := c.newRequest(ctx, http.MethodPut, key, nil, body, size, payloadHash)
	if err != nil {
		return err
	}
	resp, err := c.do(req, key)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp, key)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

// GetObjectTo streams an object into w.
func (c *Client) GetObjectTo(ctx context.Context, key string, w io.Writer) (int64, error) {
	req, err := c.newRequest(ctx, http.MethodGet, key, nil, nil, 0, sha256Hex(nil))
	if err != nil {
		return 0, err
	}
	resp, err := c.do(req, key)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, responseError(resp, key)
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return n, fmt.Errorf("s3: read %s: %w", key, err)
	}
	return n, nil
}

// GetObject downloads an object into memory.
func (c *Client) GetObject(ctx context.Context, key string) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := c.GetObjectTo(ctx, key, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type listBucketResult struct {
	XMLName  xml.Name `xml:"ListBucketResult"`
	Contents []struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int64  `xml:"Size"`
	} `xml:"Contents"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

// ListObjects returns every object under prefix, following continuation
// tokens until the listing is complete.
func (c *Client) ListObjects(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	token := ""
	for {
		page, err := c.listPage(ctx, prefix, 1000, token)
		if err != nil {
			return nil, err
		}
		out = append(out, page.objects...)
		if !page.truncated || page.nextToken == "" {
			return out, nil
		}
		token = page.nextToken
	}
}

type listPage struct {
	objects   []Object
	truncated bool
	nextToken string
}

func (c *Client) listPage(ctx context.Context, prefix string, maxKeys int, token string) (listPage, error) {
	query := url.Values{}
	query.Set("list-type", "2")
	if prefix != "" {
		query.Set("prefix", prefix)
	}
	if maxKeys > 0 {
		query.Set("max-keys", fmt.Sprintf("%d", maxKeys))
	}
	if token != "" {
		query.Set("continuation-token", token)
	}
	req, err := c.newRequest(ctx, http.MethodGet, "", query, nil, 0, sha256Hex(nil))
	if err != nil {
		return listPage{}, err
	}
	resp, err := c.do(req, "")
	if err != nil {
		return listPage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return listPage{}, responseError(resp, "")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return listPage{}, fmt.Errorf("s3: read list response: %w", err)
	}
	var parsed listBucketResult
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return listPage{}, fmt.Errorf("s3: decode list response: %w", err)
	}
	page := listPage{truncated: parsed.IsTruncated, nextToken: parsed.NextContinuationToken}
	for _, item := range parsed.Contents {
		var modified time.Time
		if item.LastModified != "" {
			modified, _ = time.Parse(time.RFC3339Nano, item.LastModified)
		}
		page.objects = append(page.objects, Object{
			Key: item.Key, Size: item.Size, LastModified: modified,
			ETag: strings.Trim(item.ETag, "\""),
		})
	}
	return page, nil
}

// DeleteObject removes an object. A missing object is not an error.
func (c *Client) DeleteObject(ctx context.Context, key string) error {
	req, err := c.newRequest(ctx, http.MethodDelete, key, nil, nil, 0, sha256Hex(nil))
	if err != nil {
		return err
	}
	resp, err := c.do(req, key)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp, key)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

func (c *Client) newRequest(ctx context.Context, method, key string, query url.Values, body io.Reader, size int64, payloadHash string) (*http.Request, error) {
	key = strings.TrimPrefix(key, "/")
	basePath := strings.TrimRight(c.endpoint.Path, "/")
	baseEscaped := awsURIEncode(basePath, false)
	bucketEscaped := awsURIEncode(c.cfg.Bucket, true)
	keyEscaped := awsURIEncode(key, false)

	target := *c.endpoint
	var decodedPath, escapedPath string
	if c.pathStyle {
		if key == "" {
			decodedPath = basePath + "/" + c.cfg.Bucket
			escapedPath = baseEscaped + "/" + bucketEscaped
		} else {
			decodedPath = basePath + "/" + c.cfg.Bucket + "/" + key
			escapedPath = baseEscaped + "/" + bucketEscaped + "/" + keyEscaped
		}
	} else {
		target.Host = c.cfg.Bucket + "." + c.endpoint.Host
		if key == "" {
			decodedPath = basePath + "/"
			escapedPath = baseEscaped + "/"
		} else {
			decodedPath = basePath + "/" + key
			escapedPath = baseEscaped + "/" + keyEscaped
		}
	}
	if escapedPath == "" || escapedPath[0] != '/' {
		escapedPath = "/" + escapedPath
	}
	target.Path = decodedPath
	target.RawPath = escapedPath
	target.RawQuery = canonicalQueryString(query)
	target.ForceQuery = false

	rawURL := target.String()
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("s3: build request: %w", err)
	}
	req.URL = &target
	if body != nil && size >= 0 {
		req.ContentLength = size
	}
	signRequest(req, payloadHash, c.cfg, c.now())
	return req, nil
}

func (c *Client) do(req *http.Request, key string) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3: %s %s: %w", req.Method, key, err)
	}
	return resp, nil
}

type errorPayload struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

func responseError(resp *http.Response, key string) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var parsed errorPayload
	_ = xml.Unmarshal(data, &parsed)
	detail := strings.TrimSpace(parsed.Message)
	if parsed.Code != "" {
		if detail != "" {
			detail = parsed.Code + ": " + detail
		} else {
			detail = parsed.Code
		}
	}
	if resp.StatusCode == http.StatusNotFound {
		if detail == "" {
			return fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return fmt.Errorf("%w: %s (%s)", ErrNotFound, key, detail)
	}
	if detail == "" {
		detail = resp.Status
	}
	method := ""
	target := key
	if resp.Request != nil {
		method = resp.Request.Method
		if target == "" {
			target = resp.Request.URL.Path
		}
	}
	return fmt.Errorf("s3: %s %s returned %d: %s", method, target, resp.StatusCode, detail)
}
