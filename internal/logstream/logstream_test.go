package logstream_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/logstream"
	"github.com/varadaraj772/drydock/internal/redact"
)

func TestSinkBoundsLongLines(t *testing.T) {
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	ctx := context.Background()
	project, err := database.CreateProject(ctx, "Logs", "logs", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive}
	if err := database.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}

	sink := logstream.NewSink(database, logstream.NewHub(), redact.New(), dep.ID, "stdout")
	line := strings.Repeat("x", 64<<10)
	if _, err := sink.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	sink.Close()
	if err := sink.Err(); err != nil {
		t.Fatal(err)
	}
	entries, err := database.ListLogs(ctx, dep.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no log entries persisted")
	}
	for _, entry := range entries {
		if len(entry.Line) > (16<<10)+32 {
			t.Fatalf("persisted line is not bounded: %d bytes", len(entry.Line))
		}
	}
}
