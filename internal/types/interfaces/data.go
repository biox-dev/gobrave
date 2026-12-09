package interfaces

import (
	"context"
	"io"

	"github.com/biox-dev/gobrave/internal/types"
)

type DataService interface {
	// CreateDataset creates a dataset and binds it to the given project.
	CreateDataset(ctx context.Context, dataset *types.Dataset, projectID int64) error
	// EnsureDatasetDir verifies the dataset exists and creates its workspace
	// directory (utils.GetDatasetDir) when missing, returning the path.
	EnsureDatasetDir(ctx context.Context, datasetID int64, projectID int64) (string, error)
	// ListDatasetDirFiles returns the dataset workspace directory path
	// (utils.GetDatasetDir) and every physical file found under it (recursively),
	// flagging the ones already bound to the dataset.
	ListDatasetDirFiles(ctx context.Context, datasetID int64, projectID int64) (string, []*types.DatasetDirFile, error)
	// ImportDatasetDirFiles registers every file and top-level directory directly
	// inside the dataset workspace directory (nested entries are skipped) that is
	// not yet registered for the dataset (matched by go_file.dataset_id +
	// go_file.path).
	ImportDatasetDirFiles(ctx context.Context, datasetID int64, projectID int64, role types.Role) (*types.ImportDatasetDirFilesResult, error)
	// ListDatasetFiles returns the files that belong to one dataset
	// (go_file.dataset_id), newest first. When parentID is non-nil only the direct
	// children of that directory row are returned (0 = dataset root); nil means
	// every file of the dataset.
	ListDatasetFiles(ctx context.Context, datasetID int64, parentID *int64) ([]*types.FileWithDatasetInfo, error)
	GetDatasetByID(ctx context.Context, id int64) (*types.Dataset, error)
	UpdateDataset(ctx context.Context, dataset *types.Dataset) error
	DeleteDataset(ctx context.Context, id int64) error
	ListDataset(ctx context.Context) ([]*types.Dataset, error)
	// ListDatasetByProjectID returns every dataset bound to the project
	// (go_project_dataset -> go_dataset), newest first.
	ListDatasetByProjectID(ctx context.Context, projectID int64) ([]*types.Dataset, error)
	// PageDatasetByProjectID pages the datasets bound to the project; it is
	// project-scoped only (shared datasets bound to the project are included).
	PageDatasetByProjectID(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset, projectID int64) (*types.PageResult, error)
	// PageSharedDataset pages every shared dataset (go_dataset.shared = true),
	// flagging the ones already bound to the given project (Bound=true).
	PageSharedDataset(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset, projectID int64) (*types.PageResult, error)
	// AddSharedDatasetsToProject binds the given shared datasets to the project.
	// Datasets that are not shared or not found are reported in Errors; already
	// bound ones are only counted in Skipped, so the call is idempotent.
	AddSharedDatasetsToProject(ctx context.Context, projectID int64, datasetIDs []int64) (*types.AddSharedDatasetsResult, error)

	CreateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error
	GetProjectDatasetByID(ctx context.Context, id int64) (*types.ProjectDataset, error)
	UpdateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error
	DeleteProjectDataset(ctx context.Context, id int64) error
	ListProjectDataset(ctx context.Context) ([]*types.ProjectDataset, error)

	CreateFile(ctx context.Context, file *types.File) error
	GetFileByID(ctx context.Context, id int64) (*types.File, error)
	UpdateFile(ctx context.Context, file *types.File) error
	DeleteFile(ctx context.Context, id int64) error
	ListFile(ctx context.Context) ([]*types.File, error)
	ListFileByProjectID(ctx context.Context, projectID int64, roles []types.Role) ([]*types.FileWithDatasetInfo, error)
	ListFileByProjectIDGroupByRole(ctx context.Context, projectID int64) ([]*types.FileByProjectRoleGroup, error)
	// ListFileByProjectIDViaAnalysisNode returns the files produced by the
	// project's analysis nodes, resolved through go_file.analysis_node_id ->
	// analysis_nodes.id (analysis_nodes.project_id carries the numeric project
	// PK). Every node file is returned, keyed by its own go_file.role (the role
	// its output_patterns entry declared, defaulted on write).
	ListFileByProjectIDViaAnalysisNode(ctx context.Context, projectID int64) ([]*types.FileWithDatasetInfo, error)
	// ListFileByAnalysisNodeID returns the files produced by one DAG analysis
	// node, resolved through go_file.analysis_node_id -> analysis_nodes.id. A node
	// without files yields an empty slice (not an error).
	ListFileByAnalysisNodeID(ctx context.Context, analysisNodeID int64) ([]*types.File, error)

	AddFileToDataset(ctx context.Context, req *types.AddFileToDatasetRequest) (*types.AddFileToDatasetResponse, error)
	// UploadFileToDataset stores an uploaded file into the dataset workspace
	// directory (or the parent directory row when parentID != 0) and registers it
	// as a dataset file with the given role.
	UploadFileToDataset(ctx context.Context, datasetID int64, projectID int64, parentID int64, role types.Role, fileName string, src io.Reader) (*types.AddFileToDatasetResponse, error)
	// CreateDatasetDir creates a folder inside the dataset workspace directory
	// (parentID 0 = dataset root) and registers it as a go_file row with
	// IsDir = true bound to the dataset.
	CreateDatasetDir(ctx context.Context, datasetID int64, projectID int64, parentID int64, name string) (*types.File, error)
}

type DataRepository interface {
	CreateDataset(ctx context.Context, dataset *types.Dataset) error
	GetDatasetByID(ctx context.Context, id int64) (*types.Dataset, error)
	UpdateDataset(ctx context.Context, dataset *types.Dataset) error
	DeleteDataset(ctx context.Context, id int64) error
	ListDataset(ctx context.Context) ([]*types.Dataset, error)
	ListDatasetByProjectID(ctx context.Context, projectID int64) ([]*types.Dataset, error)
	PageDatasetByProjectID(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset, projectID int64) ([]*types.Dataset, int64, error)
	// PageSharedDataset pages every shared dataset (go_dataset.shared = true).
	PageSharedDataset(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset) ([]*types.Dataset, int64, error)

	CreateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error
	GetProjectDatasetByID(ctx context.Context, id int64) (*types.ProjectDataset, error)
	// GetProjectDatasetByDatasetID returns one project binding of the dataset
	// (newest first), used to derive the dataset workspace path when only the
	// dataset id is known.
	GetProjectDatasetByDatasetID(ctx context.Context, datasetID int64) (*types.ProjectDataset, error)
	UpdateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error
	DeleteProjectDataset(ctx context.Context, id int64) error
	ListProjectDataset(ctx context.Context) ([]*types.ProjectDataset, error)

	CreateFile(ctx context.Context, file *types.File) error
	GetFileByID(ctx context.Context, id int64) (*types.File, error)
	// GetFileByPathAndDatasetID resolves a path within one dataset scope
	// (datasetID 0 = files not attached to any dataset). The dataset relation is
	// Dataset -> File 1:N, so rows owned by other datasets must not be matched.
	GetFileByPathAndDatasetID(ctx context.Context, path string, datasetID int64) (*types.File, error)
	UpdateFile(ctx context.Context, file *types.File) error
	DeleteFile(ctx context.Context, id int64) error
	ListFile(ctx context.Context) ([]*types.File, error)
	ListFileByProjectID(ctx context.Context, projectID int64, roles []types.Role) ([]*types.FileWithDatasetInfo, error)
	ListFileByProjectIDViaAnalysisNode(ctx context.Context, projectID int64) ([]*types.FileWithDatasetInfo, error)
	// ListFileByDatasetID returns the files of one dataset (go_file.dataset_id),
	// newest first. A non-nil parentID restricts the result to the direct
	// children of that directory row.
	ListFileByDatasetID(ctx context.Context, datasetID int64, parentID *int64) ([]*types.FileWithDatasetInfo, error)
	// SetFileParent rewrites the hierarchy fields (parent_id / is_dir) of one
	// file row. Unlike UpdateFile it accepts zero values, so an entry can be
	// reset to the dataset root (parent_id = 0).
	SetFileParent(ctx context.Context, id int64, parentID int64, isDir bool) error
	// SetFileDataset binds (datasetID != 0) or unbinds (datasetID = 0) one file
	// row. The dataset relation is Dataset -> File 1:N, so a file lives in at
	// most one dataset.
	SetFileDataset(ctx context.Context, id int64, datasetID int64) error
	ListFileByAnalysisNodeID(ctx context.Context, analysisNodeID int64) ([]*types.File, error)

	// ExistsFileByPathInDataset reports whether a file with the given physical
	// path already belongs to the dataset (go_file.dataset_id + go_file.path).
	ExistsFileByPathInDataset(ctx context.Context, datasetID int64, path string) (bool, error)
	WithTransaction(ctx context.Context, fn func(DataRepository) error) error

	// GetFileByAnalysisNodeIDAndFileKey resolves a file produced by a DAG node by
	// the node it belongs to and its file key, so the completion path can upsert
	// instead of inserting duplicates when a node is re-run.
	GetFileByAnalysisNodeIDAndFileKey(ctx context.Context, analysisNodeID int64, fileKey string) (*types.File, error)

	// SampleName is only unique inside a dataset (per role), so the uniqueness
	// check below is dataset-scoped instead of global.

	ExistsProjectByID(ctx context.Context, id int64) (bool, error)
	ExistsDatasetByID(ctx context.Context, id int64) (bool, error)
	ExistsFileByID(ctx context.Context, id int64) (bool, error)

	DeleteDatasetWithRelations(ctx context.Context, id int64) error
	DeleteFileWithRelations(ctx context.Context, id int64) error
	// DeleteFileTree removes one file row and, when it is a directory, every
	// row below it in the dataset directory tree (parent_id chain). Only
	// database rows are removed; physical files on disk are kept.
	DeleteFileTree(ctx context.Context, id int64) error
}
