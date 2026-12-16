package interfaces

import (
	"context"

	"github.com/biox-dev/gobrave/internal/types"
)

type StoreService interface {
	CreateStore(ctx context.Context, item *types.Store) error
	GetStoreByID(ctx context.Context, id int64) (*types.Store, error)
	GetStoreByStoreID(ctx context.Context, storeID string) (*types.Store, error)
	UpdateStore(ctx context.Context, item *types.Store) error
	DeleteStore(ctx context.Context, id int64) error
	ListStore(ctx context.Context) ([]*types.Store, error)
	PageStore(ctx context.Context, userID int64, pagination *types.Pagination, query *types.StorePageQuery) (*types.PageResult, error)
	DownloadStore(ctx context.Context, input types.StoreDownloadInput) (*types.StoreDownloadResult, error)
	ReDownloadStore(ctx context.Context, storeID int64) (*types.StoreReDownloadResult, error)
	PublishStoreRemote(ctx context.Context, input types.StorePublishRemoteInput) (*types.StorePublishRemoteResult, error)
}

type StoreRepository interface {
	CreateStore(ctx context.Context, item *types.Store) error
	GetStoreByID(ctx context.Context, id int64) (*types.Store, error)
	GetStoreByStoreID(ctx context.Context, storeID string) (*types.Store, error)
	UpdateStore(ctx context.Context, item *types.Store) error
	DeleteStore(ctx context.Context, id int64) error
	ListStore(ctx context.Context) ([]*types.Store, error)
	PageStore(ctx context.Context, pagination *types.Pagination, query *types.StorePageQuery) ([]*types.Store, int64, error)
	ListInstalledWorkflowMap(ctx context.Context, activeProjectID int64, workflowIDs []string) (map[string]int64, error)
	ListInstalledScriptMap(ctx context.Context, activeProjectID int64, scriptIDs []string) (map[string]int64, error)
}
