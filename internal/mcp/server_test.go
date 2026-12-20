package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/mcp"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func newServer(t *testing.T) (*mcp.Server, *db.DB, *secrets.Manager) {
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
	server := mcp.New(mcp.Deps{
		DB: database, Secrets: secretManager, Config: config.Config{}, Version: "test",
	})
	return server, database, secretManager
}

type activeTestDeployer struct {
	db *db.DB
}

func (d activeTestDeployer) Deploy(ctx context.Context, req deploy.Request) (*db.Deployment, error) {
	dep, err := d.db.GetDeployment(ctx, req.DeploymentID)
	if err != nil {
		return nil, err
	}
	if !req.ConfigOnly {
		dep.ImageRef = req.ImageRef
	}
	dep.Status = db.DeployActive
	if err := d.db.UpdateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	return dep, nil
}

func newServerWithPipeline(t *testing.T) (*mcp.Server, *db.DB, *secrets.Manager) {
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
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: secretManager,
		Deployer: activeTestDeployer{db: database},
		RootCtx:  context.Background(),
	})
	t.Cleanup(pipe.Wait)
	server := mcp.New(mcp.Deps{
		DB: database, Secrets: secretManager, Pipeline: pipe,
		Config: config.Config{}, Version: "test",
	})
	return server, database, secretManager
}

func serve(t *testing.T, server *mcp.Server, requests ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := server.Serve(context.Background(), strings.NewReader(strings.Join(requests, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var responses []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var response map[string]any
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			t.Fatalf("invalid response %q: %v", line, err)
		}
		responses = append(responses, response)
	}
	return responses
}

func callTool(t *testing.T, server *mcp.Server, name string, arguments any) (string, bool) {
	t.Helper()
	args, _ := json.Marshal(arguments)
	request, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 9, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": json.RawMessage(args)},
	})
	responses := serve(t, server, string(request))
	if len(responses) != 1 {
		t.Fatalf("responses = %d", len(responses))
	}
	result, _ := responses[0]["result"].(map[string]any)
	if result == nil {
		t.Fatalf("missing result: %+v", responses[0])
	}
	isError, _ := result["isError"].(bool)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("missing content: %+v", result)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	return text, isError
}

func TestInitializeAndToolsList(t *testing.T) {
	server, _, _ := newServer(t)
	responses := serve(t, server,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	)
	if len(responses) != 2 {
		t.Fatalf("responses = %d, want 2", len(responses))
	}
	init, _ := responses[0]["result"].(map[string]any)
	if init["protocolVersion"] != mcp.ProtocolVersion {
		t.Fatalf("unexpected initialize result: %+v", init)
	}
	list, _ := responses[1]["result"].(map[string]any)
	tools, _ := list["tools"].([]any)
	if len(tools) != 15 {
		t.Fatalf("tools = %d, want 15", len(tools))
	}
	names := map[string]bool{}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		names[tool["name"].(string)] = true
	}
	for _, name := range []string{"doctor", "list_projects", "get_project", "get_deployment_logs",
		"list_services", "domain_check", "trigger_deploy", "deploy_image", "rollback_project", "service_lifecycle",
		"reload_project", "get_project_metrics", "prune_preview", "list_templates", "list_servers"} {
		if !names[name] {
			t.Fatalf("missing tool %s", name)
		}
	}
}

func TestProjectToolsAndLogRedaction(t *testing.T) {
	server, database, secretManager := newServer(t)
	ctx := context.Background()
	project, err := database.CreateProject(ctx, "API", "api", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := secretManager.SetEnv(ctx, project.ID, "TOKEN", "top-secret-token", false); err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive}
	if err := database.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	if _, err := database.AppendLog(ctx, dep.ID, "stdout", "using top-secret-token to authenticate"); err != nil {
		t.Fatal(err)
	}

	text, isError := callTool(t, server, "list_projects", map[string]any{})
	if isError {
		t.Fatalf("list_projects failed: %s", text)
	}
	if !strings.Contains(text, `"slug":"api"`) {
		t.Fatalf("project missing from listing: %s", text)
	}

	text, isError = callTool(t, server, "get_project", map[string]any{"project": "api"})
	if isError {
		t.Fatalf("get_project failed: %s", text)
	}
	if strings.Contains(text, "top-secret-token") {
		t.Fatalf("get_project leaked a secret: %s", text)
	}

	text, isError = callTool(t, server, "get_deployment_logs", map[string]any{"project": "api", "limit": 10})
	if isError {
		t.Fatalf("get_deployment_logs failed: %s", text)
	}
	if strings.Contains(text, "top-secret-token") {
		t.Fatalf("logs leaked a secret: %s", text)
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("logs were not redacted: %s", text)
	}
}

func TestDeploymentLogsCapAndTruncation(t *testing.T) {
	server, database, _ := newServer(t)
	ctx := context.Background()
	project, err := database.CreateProject(ctx, "Logs", "logs", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive}
	if err := database.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := database.AppendLog(ctx, dep.ID, "stdout", "line"); err != nil {
			t.Fatal(err)
		}
	}
	text, isError := callTool(t, server, "get_deployment_logs", map[string]any{
		"project": "logs", "limit": 2,
	})
	if isError {
		t.Fatalf("get_deployment_logs failed: %s", text)
	}
	var result struct {
		Returned  int   `json:"returned"`
		Truncated bool  `json:"truncated"`
		Logs      []any `json:"logs"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode result: %v: %s", err, text)
	}
	if result.Returned != 2 || len(result.Logs) != 2 || !result.Truncated {
		t.Fatalf("unexpected capped result: %+v", result)
	}
}

func TestReloadProjectTool(t *testing.T) {
	server, database, secretManager := newServerWithPipeline(t)
	ctx := context.Background()
	project, err := database.CreateProject(ctx, "Reload", "reload", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := secretManager.SetEnv(ctx, project.ID, "API_TOKEN", "reload-secret-value", false); err != nil {
		t.Fatal(err)
	}
	active := &db.Deployment{
		ProjectID: project.ID, Status: db.DeployActive, ImageRef: "local:1",
		ImageID: "sha256:local", ContainerID: "container-1", HostPort: 41000,
	}
	if err := database.CreateDeployment(ctx, active); err != nil {
		t.Fatal(err)
	}
	text, isError := callTool(t, server, "reload_project", map[string]any{"project": "reload"})
	if isError {
		t.Fatalf("reload_project failed: %s", text)
	}
	if strings.Contains(text, "reload-secret-value") {
		t.Fatalf("reload_project leaked secret: %s", text)
	}
	var result struct {
		Deployment map[string]any `json:"deployment"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	if result.Deployment["image_id"] != "sha256:local" || result.Deployment["id"] == "" {
		t.Fatalf("unexpected reload result: %+v", result.Deployment)
	}
}

func TestProjectMetricsTool(t *testing.T) {
	server, database, secretManager := newServerWithPipeline(t)
	ctx := context.Background()
	project, err := database.CreateProject(ctx, "Metrics Tool", "metrics-tool", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := secretManager.SetEnv(ctx, project.ID, "API_TOKEN", "metrics-secret-token", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.InsertMetricSample(ctx, &db.MetricSample{
		ProjectID: project.ID, Timestamp: now.Add(-time.Minute),
		CPUPercent: 5, MemoryRSSMB: 32, MemoryLimitMB: 128, EventType: "sample",
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertMetricSample(ctx, &db.MetricSample{
		ProjectID: project.ID, Timestamp: now.Add(-30 * time.Second),
		EventType: "rollback", Detail: "failed with metrics-secret-token",
	}); err != nil {
		t.Fatal(err)
	}
	text, isError := callTool(t, server, "get_project_metrics", map[string]any{
		"project": "metrics-tool", "window": "1h",
	})
	if isError {
		t.Fatalf("get_project_metrics failed: %s", text)
	}
	if strings.Contains(text, "metrics-secret-token") {
		t.Fatalf("metrics output leaked secret: %s", text)
	}
	if !strings.Contains(text, `"rollback_count":1`) || !strings.Contains(text, `"sample_count":1`) {
		t.Fatalf("metrics summary missing: %s", text)
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("metrics detail was not redacted: %s", text)
	}
}

func TestToolErrorsAreRedactedAndIsError(t *testing.T) {
	server, _, _ := newServer(t)
	text, isError := callTool(t, server, "get_project", map[string]any{"project": "missing"})
	if !isError {
		t.Fatalf("expected tool error, got %s", text)
	}
	if !strings.Contains(text, "not found") {
		t.Fatalf("unexpected error text: %s", text)
	}
}

func TestUnknownMethod(t *testing.T) {
	server, _, _ := newServer(t)
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"nope"}`)
	if len(responses) != 1 {
		t.Fatalf("responses = %d", len(responses))
	}
	if responses[0]["error"] == nil {
		t.Fatalf("missing JSON-RPC error: %+v", responses[0])
	}
}
