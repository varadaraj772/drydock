package deploy_test

import (
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/deploy"
)

func TestProductionDefaults(t *testing.T) {
	e := deploy.New(nil, nil, nil, deploy.Options{})
	if e.Options.StabilityWindow != 30*time.Second {
		t.Fatalf("stability window = %s, want 30s", e.Options.StabilityWindow)
	}
	if e.Options.StabilityInterval != time.Second {
		t.Fatalf("stability interval = %s", e.Options.StabilityInterval)
	}
	if e.Options.HealthTimeout != 60*time.Second {
		t.Fatalf("health timeout = %s", e.Options.HealthTimeout)
	}
	if e.Options.RetainImages != 3 {
		t.Fatalf("retain images = %d, want 3", e.Options.RetainImages)
	}
	if e.Options.ProberFactory == nil {
		t.Fatal("prober factory is nil")
	}
}

func TestDeployRequiresWiring(t *testing.T) {
	e := deploy.New(nil, nil, nil, deploy.Options{})
	if _, err := e.Deploy(t.Context(), deploy.Request{ProjectID: "prj_x"}); err == nil {
		t.Fatal("deploy without dependencies succeeded")
	}
}
