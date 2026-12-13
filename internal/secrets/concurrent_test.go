package secrets_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/secrets"
)

func TestConcurrentEnvWritesKeepIndexFresh(t *testing.T) {
	d, m, _ := setup(t)
	ctx := context.Background()
	p := project(t, d)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- m.SetEnv(ctx, p.ID, fmt.Sprintf("TOKEN_%d", i), fmt.Sprintf("value_secret_%d", i), false)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	vars, err := m.ListEnv(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 8 {
		t.Fatalf("stored %d vars, want 8", len(vars))
	}
	for i := 0; i < 8; i++ {
		value := fmt.Sprintf("value_secret_%d", i)
		if got := m.Redactor().RedactString("token=" + value); got != "token=[REDACTED]" {
			t.Fatalf("redaction index missed %q: %q", value, got)
		}
	}
}

func TestSplitPairs(t *testing.T) {
	got := secrets.SplitPairs([]string{"A=1", "B=two", "malformed"})
	if got["A"] != "1" || got["B"] != "two" || len(got) != 2 {
		t.Fatalf("SplitPairs = %v", got)
	}
}
