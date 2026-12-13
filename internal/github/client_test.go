package github_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/github"
)

func testKey(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	return key, pem.EncodeToMemory(block)
}

func TestJWT(t *testing.T) {
	key, pemBytes := testKey(t)
	client, err := github.New(12345, pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.JWT()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt parts = %d", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["iss"].(float64) != 12345 {
		t.Fatalf("iss = %v", claims["iss"])
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("jwt signature: %v", err)
	}
}

func TestVerifySignature(t *testing.T) {
	secret := []byte("webhook-secret")
	body := []byte(`{"ref":"refs/heads/main"}`)
	header := github.SignBody(secret, body)
	if !github.VerifySignature(secret, body, header) {
		t.Fatal("valid signature rejected")
	}
	if github.VerifySignature([]byte("wrong"), body, header) {
		t.Fatal("wrong secret accepted")
	}
	if github.VerifySignature(secret, []byte(`tampered`), header) {
		t.Fatal("tampered body accepted")
	}
	for _, bad := range []string{"", "sha1=abc", "sha256=zz", "sha256=00"} {
		if github.VerifySignature(secret, body, bad) {
			t.Fatalf("malformed header accepted: %q", bad)
		}
	}
}

func TestConvertManifest(t *testing.T) {
	var gotPath, gotAccept, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		gotAccept = r.Header.Get("Accept")
		gotVersion = r.Header.Get("X-GitHub-Api-Version")
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":42,"slug":"drydock","client_id":"cid","client_secret":"csecret","webhook_secret":"whsec","pem":"PEM","html_url":"https://github.com/apps/drydock"}`)
	}))
	defer srv.Close()

	app, err := github.ConvertManifest(context.Background(), srv.Client(), srv.URL, "code/with space")
	if err != nil {
		t.Fatal(err)
	}
	if app.ID != 42 || app.PEM != "PEM" || app.WebhookSecret != "whsec" {
		t.Fatalf("app = %+v", app)
	}
	if gotPath != "/app-manifests/code%2Fwith%20space/conversions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAccept != "application/vnd.github+json" {
		t.Fatalf("accept = %q", gotAccept)
	}
	if gotVersion != github.APIVersion {
		t.Fatalf("version = %q", gotVersion)
	}
}

func TestConvertManifestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"bad code"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	if _, err := github.ConvertManifest(context.Background(), srv.Client(), srv.URL, "bad"); err == nil {
		t.Fatal("conversion error not returned")
	}
}

func TestBuildManifest(t *testing.T) {
	m := github.BuildManifest("https://drydock.example.com/", "Drydock")
	if m.HookAttributes.URL != "https://drydock.example.com/api/webhooks/github" {
		t.Fatalf("hook = %q", m.HookAttributes.URL)
	}
	if m.RedirectURL != "https://drydock.example.com/api/github/callback" {
		t.Fatalf("redirect = %q", m.RedirectURL)
	}
	if len(m.DefaultEvents) == 0 || m.DefaultPermissions["contents"] != "read" {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestBranchFromRef(t *testing.T) {
	if got := github.BranchFromRef("refs/heads/main"); got != "main" {
		t.Fatalf("branch = %q", got)
	}
}
