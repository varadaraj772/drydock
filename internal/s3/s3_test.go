package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSignRequestKnownAWSVector(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-9")
	cfg := Config{
		Region:    "us-east-1",
		AccessKey: "AKIAIOSFODNN7EXAMPLE",
		SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
	signRequest(req, sha256Hex(nil), cfg, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, " +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization = %q, want %q", got, want)
	}
	if req.Header.Get("X-Amz-Date") != "20130524T000000Z" {
		t.Fatalf("x-amz-date = %q", req.Header.Get("X-Amz-Date"))
	}
	if strings.Contains(req.Header.Get("Authorization"), cfg.SecretKey) {
		t.Fatal("secret key leaked in Authorization header")
	}
}

func TestNewClientAddressingDefaultsAndEncoding(t *testing.T) {
	custom, err := NewClient(Config{
		Endpoint: "https://account.r2.cloudflarestorage.com/", Region: "auto",
		Bucket: "drydock", AccessKey: "ak", SecretKey: "sk",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if custom.Addressing() != "path" {
		t.Fatalf("custom endpoint addressing = %s, want path", custom.Addressing())
	}
	req, err := custom.newRequest(context.Background(), http.MethodPut,
		"drydock/space+plus%.db", nil, strings.NewReader("x"), 1, sha256Hex([]byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.Host != "account.r2.cloudflarestorage.com" {
		t.Fatalf("host = %q", req.URL.Host)
	}
	if req.URL.Path != "/drydock/drydock/space+plus%.db" {
		t.Fatalf("path = %q", req.URL.Path)
	}
	if req.URL.RawPath != "/drydock/drydock/space%2Bplus%25.db" {
		t.Fatalf("raw path = %q", req.URL.RawPath)
	}

	aws, err := NewClient(Config{
		Region: "eu-west-1", Bucket: "backups", AccessKey: "ak", SecretKey: "sk",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if aws.Addressing() != "virtual" {
		t.Fatalf("AWS addressing = %s, want virtual", aws.Addressing())
	}
	req, err = aws.newRequest(context.Background(), http.MethodGet, "key.txt", nil, nil, 0, sha256Hex(nil))
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.Host != "backups.s3.eu-west-1.amazonaws.com" {
		t.Fatalf("virtual host = %q", req.URL.Host)
	}
	if req.URL.Path != "/key.txt" {
		t.Fatalf("virtual path = %q", req.URL.Path)
	}

	forced, err := NewClient(Config{
		Region: "us-east-1", Bucket: "backups", AccessKey: "ak", SecretKey: "sk",
		ForcePathStyle: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	req, err = forced.newRequest(context.Background(), http.MethodGet, "key.txt", nil, nil, 0, sha256Hex(nil))
	if err != nil {
		t.Fatal(err)
	}
	if forced.Addressing() != "path" || req.URL.Host != "s3.us-east-1.amazonaws.com" ||
		req.URL.Path != "/backups/key.txt" {
		t.Fatalf("forced path addressing host=%q path=%q", req.URL.Host, req.URL.Path)
	}
}

type mockS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	failKey string
}

func (m *mockS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
		http.Error(w, `<Error><Code>AccessDenied</Code><Message>missing sigv4</Message></Error>`, http.StatusForbidden)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method == http.MethodPut && r.Header.Get("X-Amz-Content-Sha256") != sha256Hex(body) {
		http.Error(w, `<Error><Code>XAmzContentSHA256Mismatch</Code><Message>hash mismatch</Message></Error>`, http.StatusBadRequest)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	if key == r.URL.Path && r.URL.Path != "/bucket" {
		http.Error(w, `<Error><Code>NoSuchBucket</Code><Message>wrong path</Message></Error>`, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if key == m.failKey {
			http.Error(w, `<Error><Code>InternalError</Code><Message>injected upload failure</Message></Error>`, http.StatusInternalServerError)
			return
		}
		m.mu.Lock()
		m.objects[key] = append([]byte(nil), body...)
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		m.mu.Lock()
		delete(m.objects, key)
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if r.URL.Query().Get("list-type") == "2" {
			m.list(w, r)
			return
		}
		m.mu.Lock()
		data, ok := m.objects[key]
		m.mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>missing object</Message></Error>`)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (m *mockS3) list(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	keys := make([]string, 0, len(m.objects))
	for key := range m.objects {
		if strings.HasPrefix(key, r.URL.Query().Get("prefix")) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	type entry struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int    `xml:"Size"`
	}
	pageObjects := make([]entry, 0, len(keys))
	for _, key := range keys {
		pageObjects = append(pageObjects, entry{
			Key: key, Size: len(m.objects[key]),
			LastModified: "2026-12-16T08:00:00Z", ETag: `"etag"`,
		})
	}
	m.mu.Unlock()
	// Paginate at two objects to exercise continuation tokens.
	start := 0
	if token := r.URL.Query().Get("continuation-token"); token != "" {
		_, _ = fmt.Sscanf(token, "page-%d", &start)
	}
	end := start + 2
	truncated := false
	next := ""
	if end < len(pageObjects) {
		truncated = true
		next = fmt.Sprintf("page-%d", end)
	} else {
		end = len(pageObjects)
	}
	page := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Contents              []entry  `xml:"Contents"`
		IsTruncated           bool     `xml:"IsTruncated"`
		NextContinuationToken string   `xml:"NextContinuationToken,omitempty"`
	}{Contents: pageObjects[start:end], IsTruncated: truncated, NextContinuationToken: next}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(page)
}

func TestClientOperationsAgainstMockS3(t *testing.T) {
	mock := &mockS3{objects: map[string][]byte{}, failKey: "fail.dat"}
	server := httptest.NewServer(mock)
	defer server.Close()
	client, err := NewClient(Config{
		Endpoint: server.URL, Region: "us-east-1", Bucket: "bucket",
		AccessKey: "ak", SecretKey: "super-secret-signing-key",
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := client.Probe(ctx, "drydock/"); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if err := client.PutObject(ctx, "drydock/one.txt", []byte("one")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "two.txt")
	if err := os.WriteFile(path, []byte("two-two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := client.PutFile(ctx, "drydock/two.txt", path); err != nil {
		t.Fatal(err)
	}
	if err := client.PutObject(ctx, "drydock/three.txt", []byte("three")); err != nil {
		t.Fatal(err)
	}
	if err := client.PutObject(ctx, "other/ignored.txt", []byte("other")); err != nil {
		t.Fatal(err)
	}
	objects, err := client.ListObjects(ctx, "drydock/")
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 3 {
		t.Fatalf("objects = %+v, want 3", objects)
	}
	data, err := client.GetObject(ctx, "drydock/two.txt")
	if err != nil || string(data) != "two-two" {
		t.Fatalf("get = %q, %v", data, err)
	}
	var streamed strings.Builder
	if n, err := client.GetObjectTo(ctx, "drydock/one.txt", &streamed); err != nil || n != 3 || streamed.String() != "one" {
		t.Fatalf("streamed = %q n=%d err=%v", streamed.String(), n, err)
	}
	err = client.PutObject(ctx, "fail.dat", []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "injected upload failure") {
		t.Fatalf("failure error = %v", err)
	}
	if strings.Contains(err.Error(), "super-secret-signing-key") {
		t.Fatalf("secret leaked in error: %v", err)
	}
	if err := client.DeleteObject(ctx, "drydock/one.txt"); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteObject(ctx, "drydock/one.txt"); err != nil {
		t.Fatalf("idempotent delete: %v", err)
	}
	if _, err := client.GetObject(ctx, "drydock/one.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get error = %v, want ErrNotFound", err)
	}
}
