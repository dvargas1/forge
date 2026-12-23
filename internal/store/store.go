package store

import (
	"context"
	"errors"

	"github.com/dvargas1/forge/internal/model"
)

var (
	// ErrNotFound is returned when a requested record does not exist.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists is returned when creating a record with a duplicate unique key.
	ErrAlreadyExists = errors.New("already exists")
)

// Store defines the persistence interface for Forge state.
// v1 uses SQLite; a standalone SQL backend (e.g. Postgres) can implement this later.
type Store interface {
	Close() error

	GetMeta(ctx context.Context, key string) (string, error)
	SetMeta(ctx context.Context, key, value string) error

	CreateDestination(ctx context.Context, d *model.Destination) error
	UpdateDestination(ctx context.Context, d *model.Destination) error
	DeleteDestination(ctx context.Context, name string) error
	GetDestinationByName(ctx context.Context, name string) (*model.Destination, error)
	ListDestinations(ctx context.Context) ([]model.Destination, error)

	CreateIntegration(ctx context.Context, i *model.Integration) error
	UpdateIntegration(ctx context.Context, i *model.Integration) error
	DeleteIntegration(ctx context.Context, name string) error
	GetIntegrationByName(ctx context.Context, name string) (*model.Integration, error)
	ListIntegrations(ctx context.Context) ([]model.Integration, error)

	CreateRawBlock(ctx context.Context, b *model.RawBlock) error
	UpdateRawBlock(ctx context.Context, b *model.RawBlock) error
	DeleteRawBlock(ctx context.Context, name string) error
	GetRawBlockByName(ctx context.Context, name string) (*model.RawBlock, error)
	ListRawBlocks(ctx context.Context) ([]model.RawBlock, error)

	ReplaceOpaqueBlocks(ctx context.Context, blocks []model.OpaqueBlock) error
	ListOpaqueBlocks(ctx context.Context) ([]model.OpaqueBlock, error)

	CreateRevision(ctx context.Context, r *model.Revision) (int64, error)
	GetRevision(ctx context.Context, id int64) (*model.Revision, error)
	ListRevisions(ctx context.Context, limit int) ([]model.Revision, error)
	GetLatestAppliedRevision(ctx context.Context) (*model.Revision, error)

	// RestoreSnapshot atomically replaces destinations, integrations, raw blocks,
	// and opaque blocks with the provided snapshot.
	RestoreSnapshot(ctx context.Context, snap model.StateSnapshot) error
}
