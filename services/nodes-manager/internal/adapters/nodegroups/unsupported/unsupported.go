// Package unsupported is the node group provider for clouds whose adapter
// isn't written yet (GCP managed instance groups, Azure VM scale sets). It
// answers every call with port.ErrNotSupported, so the UI can say so
// instead of showing an empty list.
package unsupported

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

type Provider struct {
	name, what string
}

// New returns a provider for cloud name (gcp, azure); what names its node
// group kind for messages.
func New(name, what string) *Provider { return &Provider{name: name, what: what} }

func (p *Provider) Provider() string { return p.name }

func (p *Provider) err() error {
	return fmt.Errorf("%w: %s", port.ErrNotSupported, p.what)
}

func (p *Provider) List(context.Context, port.ClusterScope) ([]entity.NodeGroup, error) {
	return nil, p.err()
}

func (p *Provider) Get(context.Context, port.ClusterScope, string) (*entity.NodeGroup, error) {
	return nil, p.err()
}

func (p *Provider) SetSize(context.Context, port.ClusterScope, string, entity.SizeChange) error {
	return p.err()
}

func (p *Provider) ReplaceInstance(context.Context, port.ClusterScope, string, string) error {
	return p.err()
}
