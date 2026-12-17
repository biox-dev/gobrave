package repository

import (
	"context"

	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

type dataRepository struct {
	db *gorm.DB
	// baseDir 是 storage.base_dir。落库不包含路径，读取时注入实体，
	// 目录由实体自身的 WorkspaceDir 方法推导。
	baseDir string
}

func NewDataRepository(db *gorm.DB, cfg *config.Config) interfaces.DataRepository {
	baseDir := resolveStorageBaseDir(cfg)
	// 数据集目录统一按解析后的绝对路径注入（与既有 datasetDir / 上传 / 导入口径一致）。
	if abs, err := utils.ResolveExternalPath(baseDir); err == nil {
		baseDir = abs
	}
	return &dataRepository{db: db, baseDir: baseDir}
}

func (r *dataRepository) resolveDataset(item *types.Dataset) *types.Dataset {
	if item == nil {
		return nil
	}
	item.SetBaseDir(r.baseDir)
	return item
}

func (r *dataRepository) resolveDatasets(items []*types.Dataset) []*types.Dataset {
	for _, item := range items {
		r.resolveDataset(item)
	}
	return items
}

func (r *dataRepository) resolveProjectDataset(item *types.ProjectDataset) *types.ProjectDataset {
	if item == nil {
		return nil
	}
	item.SetBaseDir(r.baseDir)
	return item
}

func (r *dataRepository) resolveProjectDatasets(items []*types.ProjectDataset) []*types.ProjectDataset {
	for _, item := range items {
		r.resolveProjectDataset(item)
	}
	return items
}

func (r *dataRepository) CreateDataset(ctx context.Context, dataset *types.Dataset) error {
	if dataset != nil {
		dataset.SetBaseDir(r.baseDir)
	}
	return r.db.WithContext(ctx).Create(dataset).Error
}

func (r *dataRepository) GetDatasetByID(ctx context.Context, id int64) (*types.Dataset, error) {
	dataset := &types.Dataset{}
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(dataset).Error; err != nil {
		return nil, err
	}
	return r.resolveDataset(dataset), nil
}

func (r *dataRepository) UpdateDataset(ctx context.Context, dataset *types.Dataset) error {
	if dataset != nil {
		dataset.SetBaseDir(r.baseDir)
	}
	return r.db.WithContext(ctx).Model(&types.Dataset{}).
		Where("id = ?", dataset.ID).
		Updates(map[string]interface{}{
			"dataset_name": dataset.DatasetName,
			"dataset_key":  dataset.DatasetKey,
			"description":  dataset.Description,
			"metadata":     dataset.Metadata,
			"shared":       dataset.Shared,
		}).Error
}

func (r *dataRepository) DeleteDataset(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.Dataset{}).Error
}

func (r *dataRepository) ListDataset(ctx context.Context) ([]*types.Dataset, error) {
	items := make([]*types.Dataset, 0)
	err := r.db.WithContext(ctx).Order("id DESC").Find(&items).Error
	if err != nil {
		return nil, err
	}
	return r.resolveDatasets(items), nil
}

// ListDatasetByProjectID returns every dataset bound to the project through
// go_project_dataset, newest first. It is the unpaginated counterpart of
// PageDatasetByProjectID used by pickers.
func (r *dataRepository) ListDatasetByProjectID(ctx context.Context, projectID int64) ([]*types.Dataset, error) {
	items := make([]*types.Dataset, 0)
	err := r.db.WithContext(ctx).
		Table("go_dataset AS dataset").
		Select("dataset.id, dataset.dataset_name, dataset.dataset_key, dataset.description, dataset.metadata, dataset.shared, dataset.created_at, dataset.updated_at").
		Joins("JOIN go_project_dataset AS pd ON pd.dataset_id = dataset.id").
		Where("pd.project_id = ?", projectID).
		Distinct().
		Order("dataset.id DESC").
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return r.resolveDatasets(items), nil
}

func (r *dataRepository) PageDatasetByProjectID(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset, projectID int64) ([]*types.Dataset, int64, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items := make([]*types.Dataset, 0)
	var total int64

	buildQuery := func() *gorm.DB {
		return r.db.WithContext(ctx).
			Table("go_dataset AS dataset").
			Joins("JOIN go_project_dataset AS pd ON pd.dataset_id = dataset.id").
			Where("pd.project_id = ?", projectID)
	}

	applyFilters := func(db *gorm.DB) *gorm.DB {
		// 统一关键字搜索：命中数据集名称 / 业务键 / 描述。
		if keyword := pagination.GetKeyword(); keyword != "" {
			like := "%" + keyword + "%"
			db = db.Where("(dataset.dataset_name LIKE ? OR dataset.dataset_key LIKE ? OR dataset.description LIKE ?)", like, like, like)
		}

		if query == nil {
			return db
		}

		if query.ID != nil {
			db = db.Where("dataset.id = ?", *query.ID)
		}

		if datasetName := query.GetDatasetName(); datasetName != "" {
			db = db.Where("dataset.dataset_name LIKE ?", "%"+datasetName+"%")
		}

		if datasetKey := query.GetDatasetKey(); datasetKey != "" {
			db = db.Where("dataset.dataset_key = ?", datasetKey)
		}

		if description := query.GetDescription(); description != "" {
			db = db.Where("dataset.description LIKE ?", "%"+description+"%")
		}

		if metadata := query.GetMetadata(); metadata != "" {
			db = db.Where("dataset.metadata LIKE ?", "%"+metadata+"%")
		}

		return db
	}

	baseQuery := applyFilters(buildQuery())

	if err := applyFilters(buildQuery()).
		Select("COUNT(DISTINCT dataset.id)").
		Scan(&total).Error; err != nil {
		return nil, 0, err
	}

	err := baseQuery.
		Select("dataset.id, dataset.dataset_name, dataset.dataset_key, dataset.description, dataset.metadata, dataset.shared, dataset.created_at, dataset.updated_at").
		Distinct().
		Order("dataset.id DESC").
		Offset(pagination.Offset()).
		Limit(pagination.Limit()).
		Find(&items).Error
	if err != nil {
		return nil, 0, err
	}

	if len(items) == 0 {
		return []*types.Dataset{}, total, nil
	}

	return r.resolveDatasets(items), total, nil
}

// PageSharedDataset pages every shared dataset (go_dataset.shared = true),
// regardless of project binding. It backs the shared-dataset picker used to add
// a shared dataset to the active project.
func (r *dataRepository) PageSharedDataset(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset) ([]*types.Dataset, int64, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items := make([]*types.Dataset, 0)
	var total int64

	buildQuery := func() *gorm.DB {
		return r.db.WithContext(ctx).
			Table("go_dataset AS dataset").
			Where("dataset.shared = ?", true)
	}

	applyFilters := func(db *gorm.DB) *gorm.DB {
		if keyword := pagination.GetKeyword(); keyword != "" {
			like := "%" + keyword + "%"
			db = db.Where("(dataset.dataset_name LIKE ? OR dataset.dataset_key LIKE ? OR dataset.description LIKE ?)", like, like, like)
		}

		if query == nil {
			return db
		}

		if query.ID != nil {
			db = db.Where("dataset.id = ?", *query.ID)
		}

		if datasetName := query.GetDatasetName(); datasetName != "" {
			db = db.Where("dataset.dataset_name LIKE ?", "%"+datasetName+"%")
		}

		if datasetKey := query.GetDatasetKey(); datasetKey != "" {
			db = db.Where("dataset.dataset_key = ?", datasetKey)
		}

		if description := query.GetDescription(); description != "" {
			db = db.Where("dataset.description LIKE ?", "%"+description+"%")
		}

		if metadata := query.GetMetadata(); metadata != "" {
			db = db.Where("dataset.metadata LIKE ?", "%"+metadata+"%")
		}

		return db
	}

	if err := applyFilters(buildQuery()).
		Select("COUNT(DISTINCT dataset.id)").
		Scan(&total).Error; err != nil {
		return nil, 0, err
	}

	err := applyFilters(buildQuery()).
		Select("dataset.id, dataset.dataset_name, dataset.dataset_key, dataset.description, dataset.metadata, dataset.shared, dataset.created_at, dataset.updated_at").
		Distinct().
		Order("dataset.id DESC").
		Offset(pagination.Offset()).
		Limit(pagination.Limit()).
		Find(&items).Error
	if err != nil {
		return nil, 0, err
	}

	if len(items) == 0 {
		return []*types.Dataset{}, total, nil
	}

	return r.resolveDatasets(items), total, nil
}

func (r *dataRepository) CreateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error {
	if projectDataset != nil {
		projectDataset.SetBaseDir(r.baseDir)
	}
	return r.db.WithContext(ctx).Create(projectDataset).Error
}

func (r *dataRepository) GetProjectDatasetByID(ctx context.Context, id int64) (*types.ProjectDataset, error) {
	item := &types.ProjectDataset{}
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(item).Error; err != nil {
		return nil, err
	}
	return r.resolveProjectDataset(item), nil
}

// GetProjectDatasetByDatasetID returns one project binding of the dataset
// (newest first), used to derive the dataset workspace path when only the
// dataset id is known.
func (r *dataRepository) GetProjectDatasetByDatasetID(ctx context.Context, datasetID int64) (*types.ProjectDataset, error) {
	item := &types.ProjectDataset{}
	if err := r.db.WithContext(ctx).
		Where("dataset_id = ?", datasetID).
		Order("id DESC").
		Take(item).Error; err != nil {
		return nil, err
	}
	return r.resolveProjectDataset(item), nil
}

func (r *dataRepository) UpdateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error {
	if projectDataset != nil {
		projectDataset.SetBaseDir(r.baseDir)
	}
	return r.db.WithContext(ctx).Model(&types.ProjectDataset{}).
		Where("id = ?", projectDataset.ID).
		Updates(map[string]interface{}{
			"project_id": projectDataset.ProjectID,
			"dataset_id": projectDataset.DatasetID,
		}).Error
}

func (r *dataRepository) DeleteProjectDataset(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.ProjectDataset{}).Error
}

func (r *dataRepository) ListProjectDataset(ctx context.Context) ([]*types.ProjectDataset, error) {
	items := make([]*types.ProjectDataset, 0)
	err := r.db.WithContext(ctx).Order("id DESC").Find(&items).Error
	if err != nil {
		return nil, err
	}
	return r.resolveProjectDatasets(items), nil
}

func (r *dataRepository) CreateFile(ctx context.Context, file *types.File) error {
	return r.db.WithContext(ctx).Create(file).Error
}

func (r *dataRepository) GetFileByID(ctx context.Context, id int64) (*types.File, error) {
	item := &types.File{}
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(item).Error; err != nil {
		return nil, err
	}
	return item, nil
}

// GetFileByPathAndDatasetID resolves a path within one dataset scope
// (datasetID 0 = files not attached to any dataset). The dataset relation is
// Dataset -> File 1:N, so rows owned by other datasets must not be matched.
func (r *dataRepository) GetFileByPathAndDatasetID(ctx context.Context, path string, datasetID int64) (*types.File, error) {
	item := &types.File{}
	if err := r.db.WithContext(ctx).
		Where("path = ? AND dataset_id = ?", path, datasetID).
		Order("id ASC").
		Take(item).Error; err != nil {
		return nil, err
	}
	return item, nil
}

func (r *dataRepository) UpdateFile(ctx context.Context, file *types.File) error {
	updates := make(map[string]interface{})
	if file.FileName != "" {
		updates["file_name"] = file.FileName
	}
	if file.Path != "" {
		updates["path"] = file.Path
	}
	if file.Format != "" {
		updates["format"] = file.Format
	}
	// Optional columns follow the non-zero convention used by the rest of this
	// method: leave them empty to keep the stored value.
	if file.FileKey != "" {
		updates["file_key"] = file.FileKey
	}
	if file.Role != "" {
		updates["role"] = file.Role
	}
	// Prefix / IsDir 允许零值（清空前缀、取消目录标记），因此无条件写入；
	// 调用方需传入期望落库的完整值（handler 在未提交时回填库中现值）。
	updates["prefix"] = file.Prefix
	updates["is_dir"] = file.IsDir
	if file.Size != 0 {
		updates["size"] = file.Size
	}
	if file.MD5 != "" {
		updates["md5"] = file.MD5
	}
	if file.Storage != "" {
		updates["storage"] = file.Storage
	}
	// Description always set (allows clearing)
	updates["description"] = file.Description

	if len(updates) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&types.File{}).
		Where("id = ?", file.ID).
		Updates(updates).Error
}

func (r *dataRepository) DeleteFile(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.File{}).Error
}

func (r *dataRepository) ListFile(ctx context.Context) ([]*types.File, error) {
	items := make([]*types.File, 0)
	err := r.db.WithContext(ctx).Order("id DESC").Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// ListFileByAnalysisNodeID returns the files produced by one DAG analysis node,
// ordered by creation order (oldest first), resolved through the file's own
// go_file.analysis_node_id -> analysis_nodes.id binding. A node without files
// yields an empty slice (not an error).
func (r *dataRepository) ListFileByAnalysisNodeID(ctx context.Context, analysisNodeID int64) ([]*types.File, error) {
	items := make([]*types.File, 0)
	err := r.db.WithContext(ctx).
		Where("analysis_node_id = ?", analysisNodeID).
		Order("id ASC").
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// ListFileByDatasetID returns the files that belong to one dataset
// (go_file.dataset_id), newest first (same read model as the project page).
// A non-nil parentID narrows the result to the direct children of that
// directory row (parentID 0 = the dataset root).
func (r *dataRepository) ListFileByDatasetID(ctx context.Context, datasetID int64, parentID *int64) ([]*types.FileWithDatasetInfo, error) {
	items := make([]*types.FileWithDatasetInfo, 0)
	query := r.db.WithContext(ctx).
		Table("go_file AS file").
		Select(`
			file.id,
			file.id AS file_id,
			file.analysis_node_id,
			file.file_name,
			file.path,
			file.prefix,
			file.format,
			file.size,
			file.md5,
			file.storage,
			file.description,
			file.created_at,
			file.updated_at,
			dataset.id AS dataset_id,
			dataset.dataset_name,
			file.role,
			file.parent_id,
			file.is_dir
		`).
		Joins("JOIN go_dataset AS dataset ON dataset.id = file.dataset_id").
		Where("file.dataset_id = ?", datasetID)
	if parentID != nil {
		query = query.Where("file.parent_id = ?", *parentID)
	}

	err := query.Order("file.id DESC").Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// SetFileParent rewrites the hierarchy fields of one file row. parent_id 0 is a
// meaningful value (dataset root), so the update is unconditional.
func (r *dataRepository) SetFileParent(ctx context.Context, id int64, parentID int64, isDir bool) error {
	return r.db.WithContext(ctx).Model(&types.File{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{"parent_id": parentID, "is_dir": isDir}).Error
}

// SetFileDataset binds (datasetID != 0) or unbinds (datasetID = 0) one file row.
// Zero is meaningful, so the update is unconditional instead of using the
// non-zero convention of UpdateFile.
func (r *dataRepository) SetFileDataset(ctx context.Context, id int64, datasetID int64) error {
	return r.db.WithContext(ctx).Model(&types.File{}).
		Where("id = ?", id).
		Update("dataset_id", datasetID).Error
}

func (r *dataRepository) ListFileByProjectID(ctx context.Context, projectID int64, roles []types.Role) ([]*types.FileWithDatasetInfo, error) {
	items := make([]*types.FileWithDatasetInfo, 0)
	query := r.db.WithContext(ctx).
		Table("go_project_dataset AS pd").
		Select(`
			f.id,
			f.id AS file_id,
			f.file_name,
			f.path,
			f.prefix,
			f.format,
			f.size,
			f.md5,
			f.storage,
			f.description,
			f.created_at,
			f.updated_at,
			d.id AS dataset_id,
			d.dataset_name,
			f.role
		`).
		Joins("JOIN go_dataset AS d ON d.id = pd.dataset_id").
		Joins("JOIN go_file AS f ON f.dataset_id = d.id").
		Where("pd.project_id = ?", projectID)

	if len(roles) > 0 {
		query = query.Where("f.role IN ?", types.RoleStrings(roles))
	}

	err := query.Order("f.id DESC").Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// ListFileByProjectIDViaAnalysisNode returns the files produced by the project's
// DAG analysis nodes. Unlike ListFileByProjectID (which walks the
// go_project_dataset -> go_dataset -> go_file chain via go_file.dataset_id), the
// binding here is the file's own go_file.analysis_node_id -> analysis_nodes.id. analysis_nodes.project_id
// holds the numeric project PK (t_project.id), so the business project_id is
// resolved through t_project.id. These files are node-private and not
// dataset-bound, so dataset_id/dataset_name stay empty; role is the file's own
// go_file.role (the role its output_patterns entry declared, defaulted to
// "DEFAULT" on write), and the caller groups them by it.
func (r *dataRepository) ListFileByProjectIDViaAnalysisNode(ctx context.Context, projectID int64) ([]*types.FileWithDatasetInfo, error) {
	items := make([]*types.FileWithDatasetInfo, 0)
	err := r.db.WithContext(ctx).
		Table("analysis_nodes AS an").
		Select(`
			f.id,
			f.id AS file_id,
			f.file_name,
			f.path,
			f.prefix,
			f.format,
			f.analysis_node_id,
			f.size,
			f.md5,
			f.storage,
			f.description,
			f.created_at,
			f.updated_at,
			f.role
		`).
		Joins("JOIN t_project AS p ON p.id = an.project_id").
		Joins("JOIN go_file AS f ON f.analysis_node_id = an.id").
		Where("p.id = ?", projectID).
		Order("f.id DESC").
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// ExistsFileByPathInDataset reports whether a file with the given physical path
// already belongs to the dataset. Paths are compared exactly as stored on
// go_file.path, which is the same value the directory importer writes.
func (r *dataRepository) ExistsFileByPathInDataset(ctx context.Context, datasetID int64, path string) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).
		Model(&types.File{}).
		Where("dataset_id = ? AND path = ?", datasetID, path).
		Count(&count).Error
	return count > 0, err
}

func (r *dataRepository) WithTransaction(ctx context.Context, fn func(interfaces.DataRepository) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&dataRepository{db: tx, baseDir: r.baseDir})
	})
}

func (r *dataRepository) ExistsProjectByID(ctx context.Context, id int64) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.Project{}).Where("id = ?", id).Count(&count).Error
	return count > 0, err
}

func (r *dataRepository) ExistsDatasetByID(ctx context.Context, id int64) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.Dataset{}).Where("id = ?", id).Count(&count).Error
	return count > 0, err
}

func (r *dataRepository) ExistsFileByID(ctx context.Context, id int64) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.File{}).Where("id = ?", id).Count(&count).Error
	return count > 0, err
}

// GetFileByAnalysisNodeIDAndFileKey resolves a file produced by a DAG node by the
// node that produced it and its file key (an output_patterns handle, e.g. BAM).
// Files are node-private, so the lookup is scoped to the node and a re-run updates
// the existing row instead of inserting a duplicate.
func (r *dataRepository) GetFileByAnalysisNodeIDAndFileKey(ctx context.Context, analysisNodeID int64, fileKey string) (*types.File, error) {
	item := &types.File{}
	err := r.db.WithContext(ctx).
		Where("analysis_node_id = ? AND file_key = ?", analysisNodeID, fileKey).
		Order("id ASC").
		Take(item).Error
	if err != nil {
		return nil, err
	}
	return item, nil
}

func (r *dataRepository) DeleteDatasetWithRelations(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("dataset_id = ?", id).Delete(&types.ProjectDataset{}).Error; err != nil {
			return err
		}
		// Files are owned by at most one dataset now (go_file.dataset_id). Deleting
		// the dataset un-binds them while keeping the file rows, mirroring the old
		// behavior of removing the join rows only.
		if err := tx.Model(&types.File{}).Where("dataset_id = ?", id).
			Update("dataset_id", 0).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", id).Delete(&types.Dataset{}).Error; err != nil {
			return err
		}
		return nil
	})
}

// DeleteFileWithRelations removes a file row. The dataset binding lives on the
// row itself, so there is no join table left to clean up.
func (r *dataRepository) DeleteFileWithRelations(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.File{}).Error
}

// DeleteFileTree removes one go_file row together with every row below it in
// the dataset directory tree (the parent_id chain). Physical files on disk are
// left untouched; only database rows are deleted. It is safe for non-directory
// rows too: without children it deletes just that row.
func (r *dataRepository) DeleteFileTree(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		visited := map[int64]bool{id: true}
		ids := []int64{id}
		frontier := []int64{id}

		// Breadth-first walk over parent_id. The visited set guards against
		// corrupted rows that form a cycle.
		for len(frontier) > 0 {
			var children []int64
			if err := tx.Model(&types.File{}).
				Where("parent_id IN ?", frontier).
				Pluck("id", &children).Error; err != nil {
				return err
			}

			frontier = frontier[:0]
			for _, child := range children {
				if visited[child] {
					continue
				}
				visited[child] = true
				ids = append(ids, child)
				frontier = append(frontier, child)
			}
		}

		return tx.Where("id IN ?", ids).Delete(&types.File{}).Error
	})
}
