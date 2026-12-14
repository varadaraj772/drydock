package notify_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func testNotifier(t *testing.T) (*notify.Manager, *db.DB, *secrets.Manager) {
	t.Helper()
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	manager := notify.New(database, secretManager, &http.Client{Timeout: 5 * time.Second}, nil)
	return manager, database, secretManager
}

func TestSendSlackPayload(t *testing.T) {
	manager, _, _ := testNotifier(t)
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	target, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "slack", Kind: notify.KindSlack, URL: server.URL, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	event := notify.Event{
		Name: notify.EventDeploySucceeded, Timestamp: time.Now().UTC(),
		Project:    notify.Project{ID: "prj_1", Name: "API", Slug: "api"},
		Deployment: notify.Deployment{ID: "dep_1", Status: db.DeployActive, ImageRef: "ghcr.io/x/y:1"},
	}
	if err := manager.Send(context.Background(), target, event); err != nil {
		t.Fatal(err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("payload is not JSON: %v: %s", err, body)
	}
	if !strings.Contains(payload["text"], "deploy.succeeded") || !strings.Contains(payload["text"], "API") {
		t.Fatalf("unexpected slack text: %q", payload["text"])
	}
}

func TestSendGenericRedactsSecrets(t *testing.T) {
	manager, database, secretManager := testNotifier(t)
	project, err := database.CreateProject(context.Background(), "API", "api", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := secretManager.SetEnv(context.Background(), project.ID, "TOKEN", "super-secret-value", false); err != nil {
		t.Fatal(err)
	}
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
	}))
	defer server.Close()
	target, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "generic", Kind: notify.KindGeneric, URL: server.URL, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	event := notify.Event{
		Name: notify.EventDeployFailed, Timestamp: time.Now().UTC(),
		Project:    notify.Project{ID: project.ID, Name: "API", Slug: "api"},
		Deployment: notify.Deployment{ID: "dep_1", Status: db.DeployFailed},
		Diagnostics: &notify.Diagnostics{
			Stage: "health check", Error: "candidate returned super-secret-value",
		},
	}
	if err := manager.Send(context.Background(), target, event); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "super-secret-value") {
		t.Fatalf("secret leaked into notification: %s", body)
	}
	if !strings.Contains(body, "deploy.failed") || !strings.Contains(body, "health check") {
		t.Fatalf("missing structured diagnostics: %s", body)
	}
}

func TestDisabledTargetIsSkipped(t *testing.T) {
	manager, _, _ := testNotifier(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
	}))
	defer server.Close()
	if _, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "disabled", Kind: notify.KindGeneric, URL: server.URL, Enabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Deliver(context.Background(), notify.Event{Name: notify.EventDeploySucceeded}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("disabled target received %d calls", calls)
	}
}

func TestCloseStopsNewDeliveries(t *testing.T) {
	manager, _, _ := testNotifier(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
	}))
	defer server.Close()
	if _, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "closed", Kind: notify.KindGeneric, URL: server.URL, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	manager.Close()
	manager.Enqueue(notify.Event{Name: notify.EventDeploySucceeded})
	manager.Wait()
	if calls != 0 {
		t.Fatalf("closed manager delivered %d requests", calls)
	}
}

func TestCloseCancelsInFlightDelivery(t *testing.T) {
	manager, _, _ := testNotifier(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
	}))
	defer server.Close()
	defer close(release)
	if _, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "slow", Kind: notify.KindGeneric, URL: server.URL, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	manager.Enqueue(notify.Event{Name: notify.EventDeploySucceeded})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("delivery did not start")
	}
	start := time.Now()
	manager.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close took %s, want canceled delivery to finish promptly", elapsed)
	}
}

func TestCanceledRootSkipsDelivery(t *testing.T) {
	manager, _, _ := testNotifier(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
	}))
	defer server.Close()
	if _, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "canceled", Kind: notify.KindGeneric, URL: server.URL, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	manager.SetRootContext(ctx)
	cancel()
	manager.Enqueue(notify.Event{Name: notify.EventDeploySucceeded})
	manager.Wait()
	if calls != 0 {
		t.Fatalf("canceled root delivered %d requests", calls)
	}
}

func TestTelegramRequiresChatID(t *testing.T) {
	manager, _, _ := testNotifier(t)
	if _, err := manager.Create(context.Background(), notify.CreateInput{
		Name: "tg", Kind: notify.KindTelegram, URL: "https://api.telegram.org/botx/sendMessage",
	}); err == nil {
		t.Fatal("telegram target without chat id was accepted")
	}
}
