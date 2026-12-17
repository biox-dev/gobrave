package repository

import (
	"context"
	stderrs "errors"
	"fmt"

	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"gorm.io/gorm"
)

type workflowRepository struct {
	db *gorm.DB
	// baseDir 是 storage.base_dir。落库不包含路径，读取时注入实体，
	// 目录由实体自身的 Dir 方法推导。
	baseDir string
}

func NewWorkflowRepository(db *gorm.DB, cfg *config.Config) interfaces.WorkflowRepository {
	return &workflowRepository{db: db, baseDir: resolveStorageBaseDir(cfg)}
}

func (r *workflowRepository) resolveWorkflow(item *types.Workflow) *types.Workflow {
	if item == nil {
		return nil
	}
	item.SetBaseDir(r.baseDir)
	return item
}

func (r *workflowRepository) resolveWorkflows(items []*types.Workflow) []*types.Workflow {
	for _, item := range items {
		r.resolveWorkflow(item)
	}
	return items
}

func (r *workflowRepository) resolveScript(item *types.Script) *types.Script {
	if item == nil {
		return nil
	}
	item.SetBaseDir(r.baseDir)
	return item
}

func (r *workflowRepository) resolveScripts(items []*types.Script) []*types.Script {
	for _, item := range items {
		r.resolveScript(item)
	}
	return items
}

func (r *workflowRepository) GetWorkflowByID(ctx context.Context, id int64) (*types.Workflow, error) {
	item := &types.Workflow{}
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(item).Error; err != nil {
		return nil, err
	}
	return r.resolveWorkflow(item), nil
}

func (r *workflowRepository) PageWorkflow(ctx context.Context, pagination *types.Pagination, query *types.WorkflowPageQuery) ([]*types.Workflow, int64, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items := make([]*types.Workflow, 0)
	var total int64

	buildQuery := func() *gorm.DB {
		return r.db.WithContext(ctx).Model(&types.Workflow{})
	}

	applyFilters := func(db *gorm.DB) *gorm.DB {
		if query == nil {
			return db
		}

		if query.ProjectID != 0 {
			db = db.Where("project_id = ?", query.ProjectID)
		}

		if query.ID != nil {
			db = db.Where("id = ?", *query.ID)
		}

		if len(query.IDs) > 0 {
			db = db.Where("id IN ?", query.IDs)
		}

		if sessionID := query.GetSessionID(); sessionID != 0 {
			db = db.Where("session_id = ?", sessionID)
		}

		if workflowID := query.GetWorkflowID(); workflowID != "" {
			db = db.Where("relation_id = ?", workflowID)
		}

		if name := query.GetName(); name != "" {
			db = db.Where("name LIKE ?", "%"+name+"%")
		}

		if category := query.GetCategory(); category != "" {
			db = db.Where("category = ?", category)
		}

		if installKey := query.GetInstallKey(); installKey != "" {
			db = db.Where("install_key = ?", installKey)
		}

		if moduleID := query.GetModuleID(); moduleID != "" {
			db = db.Where("component_id = ?", moduleID)
		}

		if relationType := query.GetRelationType(); relationType != "" {
			db = db.Where("relation_type = ?", relationType)
		}

		if tags := query.GetTags(); tags != "" {
			db = db.Where("tags LIKE ?", "%"+tags+"%")
		}

		if keywords := query.GetKeywords(); keywords != "" {
			like := "%" + keywords + "%"
			db = db.Where(
				r.db.WithContext(ctx).Where("name LIKE ?", like).
					Or("description LIKE ?", like).
					Or("tags LIKE ?", like).
					Or("relation_id LIKE ?", like).
					Or("component_id LIKE ?", like),
			)
		}

		return db
	}

	if err := applyFilters(buildQuery()).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	sortColumn := "id"
	sortOrder := "DESC"
	if query != nil {
		sortColumn = query.GetSortColumn()
		sortOrder = query.GetSortOrder()
	}

	err := applyFilters(buildQuery()).
		Order(fmt.Sprintf("%s %s", sortColumn, sortOrder)).
		Offset(pagination.Offset()).
		Limit(pagination.Limit()).
		Find(&items).Error
	if err != nil {
		return nil, 0, err
	}

	if len(items) == 0 {
		return []*types.Workflow{}, total, nil
	}

	return r.resolveWorkflows(items), total, nil
}

func (r *workflowRepository) ExistsWorkflowInProjectByWorkflowID(ctx context.Context, projectID int64, workflowID string) (*types.Workflow, error) {
	item := &types.Workflow{}
	err := r.db.WithContext(ctx).
		Where("project_id = ? AND relation_id = ?", projectID, workflowID).
		Take(item).Error
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return r.resolveWorkflow(item), nil
}

func (r *workflowRepository) PageScript(ctx context.Context, pagination *types.Pagination, query *types.ScriptPageQuery) ([]*types.Script, int64, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items := make([]*types.Script, 0)
	var total int64

	buildQuery := func() *gorm.DB {
		return r.db.WithContext(ctx).
			Model(&types.Script{}).
			Where("component_type = ?", "script")
	}

	applyFilters := func(db *gorm.DB) *gorm.DB {
		if query == nil {
			return db
		}

		if query.ProjectID != 0 {
			db = db.Where("project_id = ?", query.ProjectID)
		}

		if query.ID != nil {
			db = db.Where("id = ?", *query.ID)
		}

		if len(query.IDs) > 0 {
			db = db.Where("id IN ?", query.IDs)
		}

		if sessionID := query.GetSessionID(); sessionID != 0 {
			db = db.Where("session_id = ?", sessionID)
		}

		if scriptID := query.GetScriptID(); scriptID != "" {
			db = db.Where("component_id = ?", scriptID)
		}

		if name := query.GetName(); name != "" {
			db = db.Where("component_name LIKE ?", "%"+name+"%")
		}

		if scriptType := query.GetScriptType(); scriptType != "" {
			db = db.Where("script_type = ?", scriptType)
		}

		if category := query.GetCategory(); category != "" {
			db = db.Where("category = ?", category)
		}

		if installKey := query.GetInstallKey(); installKey != "" {
			db = db.Where("install_key = ?", installKey)
		}

		if tags := query.GetTags(); tags != "" {
			db = db.Where("tags LIKE ?", "%"+tags+"%")
		}

		if query.ContainerTemplateID != nil {
			db = db.Where("container_template_id = ?", *query.ContainerTemplateID)
		}

		if keywords := query.GetKeywords(); keywords != "" {
			like := "%" + keywords + "%"
			db = db.Where(
				r.db.WithContext(ctx).Where("component_name LIKE ?", like).
					Or("description LIKE ?", like).
					Or("tags LIKE ?", like).
					Or("component_id LIKE ?", like),
			)
		}

		return db
	}

	if err := applyFilters(buildQuery()).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	sortColumn := "id"
	sortOrder := "DESC"
	if query != nil {
		sortColumn = query.GetSortColumn()
		sortOrder = query.GetSortOrder()
	}

	err := applyFilters(buildQuery()).
		Order(fmt.Sprintf("%s %s", sortColumn, sortOrder)).
		Offset(pagination.Offset()).
		Limit(pagination.Limit()).
		Find(&items).Error
	if err != nil {
		return nil, 0, err
	}

	if len(items) == 0 {
		return []*types.Script{}, total, nil
	}

	return r.resolveScripts(items), total, nil
}

func (r *workflowRepository) GetScriptByID(ctx context.Context, id int64) (*types.Script, error) {
	item := &types.Script{}
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(item).Error; err != nil {
		return nil, err
	}
	return r.resolveScript(item), nil
}

func (r *workflowRepository) ExistsScriptInProjectByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error) {
	item := &types.Script{}
	err := r.db.WithContext(ctx).
		Where("project_id = ? AND component_id = ? AND component_type = ?", projectID, scriptID, "script").
		Take(item).Error
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return r.resolveScript(item), nil
}

func (r *workflowRepository) GetScriptByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error) {
	item := &types.Script{}
	if err := r.db.WithContext(ctx).Where("project_id = ? AND component_id = ?", projectID, scriptID).Take(item).Error; err != nil {
		return nil, err
	}
	return r.resolveScript(item), nil
}

func (r *workflowRepository) FindScriptsByScriptIDs(ctx context.Context, projectID int64, scriptIDs []string) ([]*types.Script, error) {
	items := make([]*types.Script, 0)
	if len(scriptIDs) == 0 {
		return items, nil
	}
	err := r.db.WithContext(ctx).Where("project_id = ? AND component_id IN ?", projectID, scriptIDs).Find(&items).Error
	if err != nil {
		return nil, err
	}
	return r.resolveScripts(items), nil
}

func (r *workflowRepository) GetScriptContainerSnapshotByScriptID(ctx context.Context, scriptID int64) (*types.ScriptContainerSnapshot, error) {
	item := &types.ScriptContainerSnapshot{}

	// 容器模板已拆成 spec（运行配置）+ definition（绑定行）两张表：
	// pc.container_template_id 指向 definition 主键，镜像名直接存在 definition.image_name 上。
	err := r.db.WithContext(ctx).
		Table("pipeline_components AS pc").
		Select(`
			pc.component_id AS script_id,
			pc.container_template_id AS container_id,
			COALESCE(NULLIF(ctd.display_name, ''), cts.name) AS container_name,
			ctd.image_name AS image_name
		`).
		Joins("LEFT JOIN go_container_template_definition AS ctd ON pc.container_template_id = ctd.id").
		Joins("LEFT JOIN go_container_template_spec AS cts ON ctd.spec_id = cts.id").
		Where("pc.id = ?", scriptID).
		Limit(1).
		Scan(item).Error
	if err != nil {
		return nil, err
	}

	if item.ScriptID == "" {
		return nil, gorm.ErrRecordNotFound
	}

	return item, nil
}

func (r *workflowRepository) CreateWorkflow(ctx context.Context, workflow *types.Workflow) error {
	if workflow != nil {
		workflow.SetBaseDir(r.baseDir)
	}
	return r.db.WithContext(ctx).Create(workflow).Error
}

func (r *workflowRepository) UpdateWorkflow(ctx context.Context, workflow *types.Workflow) error {
	if workflow == nil || workflow.ID == 0 {
		return gorm.ErrRecordNotFound
	}
	workflow.SetBaseDir(r.baseDir)

	updates := map[string]any{
		"project_id": workflow.ProjectID,
		"name":       workflow.Name,
		"img":        workflow.Img,
		"tags":       workflow.Tags,
		// "url":                  workflow.URL,
		"category":             workflow.Category,
		"description":          workflow.Description,
		"prompt":               workflow.Prompt,
		"relation_id":          workflow.WorkflowID,
		"relation_type":        workflow.RelationType,
		"install_key":          workflow.InstallKey,
		"component_id":         workflow.ModuleID,
		"container_id":         workflow.ContainerID,
		"parent_component_id":  workflow.ParentComponentID,
		"input_component_ids":  workflow.InputComponentIDs,
		"output_component_ids": workflow.OutputComponentIDs,
		"order_index":          workflow.OrderIndex,
		// "version":              workflow.Version,
		// "message": workflow.Message,
	}

	result := r.db.WithContext(ctx).Model(&types.Workflow{}).Where("id = ?", workflow.ID).Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return r.notFoundIfMissing(ctx, &types.Workflow{}, workflow.ID)
	}
	return nil
}

func (r *workflowRepository) DeleteWorkflowByID(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.Workflow{}).Error
}

func (r *workflowRepository) CreateScript(ctx context.Context, script *types.Script) error {
	if script != nil {
		script.SetBaseDir(r.baseDir)
	}
	return r.db.WithContext(ctx).Create(script).Error
}

func (r *workflowRepository) UpdateScript(ctx context.Context, script *types.Script) error {
	if script == nil || script.ID == 0 {
		return gorm.ErrRecordNotFound
	}
	script.SetBaseDir(r.baseDir)

	updates := map[string]any{
		"component_id":   script.ScriptID,
		"install_key":    script.InstallKey,
		"component_type": script.ComponentType,
		// 数据库列名仍为 component_name，只有 Go 侧字段改名为 Name。
		"component_name":        script.Name,
		"description":           script.Description,
		"component_ids":         script.ComponentIDs,
		"img":                   script.Img,
		"container_template_id": script.ContainerTemplateID,
		"tags":                  script.Tags,
		"file_type":             script.FileType,
		"script_type":           script.ScriptType,
		"category":              script.Category,
		// "content":               script.Content,
		"order_index": script.OrderIndex,
		// "url":                   script.URL,
		// "version":               script.Version,
		// "message": script.Message,
	}

	result := r.db.WithContext(ctx).Model(&types.Script{}).Where("id = ?", script.ID).Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return r.notFoundIfMissing(ctx, &types.Script{}, script.ID)
	}
	return nil
}

// notFoundIfMissing 在 Updates 影响 0 行时区分两种情况：
// 记录不存在，或者（MySQL 默认不开启 CLIENT_FOUND_ROWS）写入值与数据库现有值完全一致。
// 后者属于"更新时只提交了与现有值相同的字段"，记录仍存在，不能返回 gorm.ErrRecordNotFound。
func (r *workflowRepository) notFoundIfMissing(ctx context.Context, model any, id int64) error {
	var count int64
	if err := r.db.WithContext(ctx).Model(model).Where("id = ?", id).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *workflowRepository) DeleteScriptByID(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.Script{}).Error
}

func (r *workflowRepository) ListWorkflowsByProjectID(ctx context.Context, projectID int64) ([]*types.Workflow, error) {
	items := make([]*types.Workflow, 0)
	err := r.db.WithContext(ctx).Where("project_id = ?", projectID).Find(&items).Error
	if err != nil {
		return nil, err
	}
	return r.resolveWorkflows(items), nil
}
