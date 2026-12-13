package state_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/state"
)

func TestRestoreTopologyKeepsEnvKeysWithoutBundle(t *testing.T) {
	d1 := openDB(t, t.TempDir())
	manager := secrets.New(d1, testCipher(t))
	seed(t, d1, manager)
	original, err := state.BuildSnapshot(context.Background(), d1)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := state.Encode(original)

	d2 := openDB(t, t.TempDir())
	report, err := state.NewRestorer(d2).Restore(context.Background(), original)
	if err != nil {
		t.Fatal(err)
	}
	if report.EnvKeys != 2 {
		t.Fatalf("env keys restored = %d, want 2", report.EnvKeys)
	}

	restored, err := state.BuildSnapshot(context.Background(), d2)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := state.Encode(restored)
	if !bytes.Equal(before, after) {
		t.Fatalf("topology with env keys did not round trip:\n%s\n---\n%s", before, after)
	}

	zeta := findSlug(t, restored, "zeta")
	vars, err := d2.ListEnvVars(context.Background(), zeta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 0 {
		t.Fatalf("secret values were invented during topology restore: %+v", vars)
	}
}
