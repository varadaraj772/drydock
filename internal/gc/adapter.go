package gc

import "context"

// DeployPruner adapts Collector to the deploy engine's Pruner interface.
type DeployPruner struct {
	Collector *Collector
}

// PruneProject removes superseded images and returns only an error.
func (p DeployPruner) PruneProject(ctx context.Context, projectID string, retain int) error {
	if p.Collector == nil {
		return nil
	}
	_, err := p.Collector.PruneProject(ctx, projectID, retain)
	return err
}

var _ interface {
	PruneProject(context.Context, string, int) error
} = DeployPruner{}
