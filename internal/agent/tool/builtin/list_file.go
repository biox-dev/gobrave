package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/types"
)

// ListFileToolName 是「列出项目 / 数据集文件」工具名。
const ListFileToolName = "list_file"

// list_file 的返回条数阈值。
const (
	// listFileDefaultLimit 是未给 limit 时的默认返回条数。
	listFileDefaultLimit = 100
	// listFileMaxLimit 是 limit 允许的最大值（超出会被截断到该值）。
	listFileMaxLimit = 500
)

// ListFileInput 是 list_file 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目）。
// DatasetID 可选：为空表示列出整个项目（所有数据集）的文件；非空时只列该数据集
// （go_dataset 主键），必须绑定到当前项目，支持 "@dataset:<id>" 形式。
// Roles 可按 go_file.role 过滤（DEFAULT / TABLE / DATABASE），为空表示返回全部文件；
// 未知取值会被丢弃。Limit 是返回条数上限，<=0 取默认 100，>500 截断到 500。
type ListFileInput struct {
	DatasetID string   `json:"dataset_id"` // 数据集 ID（可选，支持 "@dataset:<id>" 形式；为空表示整个项目）
	Roles     []string `json:"roles"`      // 角色过滤（go_file.role），可多选；为空返回全部
	Limit     int      `json:"limit"`      // 返回条数上限；<=0 取默认 100，最大 500
}

// ProjectFileItem 是单个文件的摘要（工具回传给模型的字段）。
//
// 直接复用 runtimecontext.ProjectFileBrief，工具层不再重复声明一份同构字段。
type ProjectFileItem = runtimecontext.ProjectFileBrief

// ListFileOutput 是 list_file 工具返回给模型的结果。
type ListFileOutput struct {
	ProjectID int64             `json:"project_id,string"`
	DatasetID int64             `json:"dataset_id,string"`
	Total     int               `json:"total"`
	Limit     int               `json:"limit"`
	HasMore   bool              `json:"has_more,omitempty"`
	Files     []ProjectFileItem `json:"files"`
	Message   string            `json:"message,omitempty"`
	Error     string            `json:"error,omitempty"`
}

// ListFile 返回一个「列出项目 / 数据集文件」工具。
//
// 行为：
//   - 从执行事实取当前项目 ID（缺失时直接报错）；
//   - dataset_id 可选：为空时不限数据集（列出整个项目的文件）；给定时解析
//     （容错剥离 @dataset: 前缀）并校验数据集属于当前项目；
//   - 通过构造注入的 DatasetBrowser 列出文件，可按 role 过滤，并按 limit 截断；
//   - 每个文件回传 file_id / path / format / role / 所属数据集等信息。
//
// 该工具是只读的，因此声明 read 授权：上层在执行前会先走权限门禁。
func ListFile(browser runtimecontext.DatasetBrowser) tool.Tool {
	return tool.NewFunc(
		ListFileToolName,
		"列出当前项目下的文件（按文件 id 倒序）。dataset_id 可选：不传时列出整个项目（所有数据集）的文件，传了就只列该数据集的文件（来自 list_dataset 返回的 dataset_id 或用户输入里的 @dataset:<id>）。可选 roles 按角色过滤（go_file.role，取值 DEFAULT / TABLE / DATABASE，可传多个）。可选 limit 是返回条数上限（默认 100，最大 500），结果被截断时 has_more=true。返回每个文件的 file_id（字符串以保精度，可直接传给 get_file / update_file）、path（绝对路径）、format、role、dataset_id / dataset_name（所属数据集）与 file_name / size 等；基因组索引还会回传 prefix 与 prefix_path（path/prefix）。检查是否已有参考索引时传 roles=[\"DATABASE\"]；需要读取文件内容时用 get_file；需要修改元数据（含补填 prefix）时用 update_file。数据集必须属于当前激活项目，跨项目会报错。",
		tool.Schema("列出项目文件的入参（全部可选）", map[string]any{
			"dataset_id": tool.StringProperty("数据集 ID（go_dataset 主键，字符串以保精度）。来自 list_dataset 返回的 dataset_id 或用户输入里的 @dataset:<id>；留空表示整个项目（所有数据集）。"),
			"roles": map[string]any{
				"type":        "array",
				"description": "按角色过滤（go_file.role），可选值 [\"DEFAULT\",\"TABLE\",\"DATABASE\"]；为空返回全部文件。",
				"items":       map[string]any{"type": "string"},
			},
			"limit": tool.IntegerProperty("返回条数上限，留空默认 100，最大 500。"),
		}),
		func(ctx context.Context, in ListFileInput) (ListFileOutput, error) {
			projectID, err := requireProjectID(ctx, ListFileToolName)
			if err != nil {
				return ListFileOutput{}, err
			}
			datasetID, err := parseOptionalDatasetID(in.DatasetID)
			if err != nil {
				return ListFileOutput{}, fmt.Errorf("%s: %w", ListFileToolName, err)
			}
			limit, err := normalizeListFileLimit(in.Limit)
			if err != nil {
				return ListFileOutput{}, err
			}
			if browser == nil {
				return ListFileOutput{}, fmt.Errorf("%s: file browser is not available in this runtime", ListFileToolName)
			}

			files, hasMore, listErr := browser.ListProjectFiles(ctx, projectID, datasetID, types.NormalizeRoles(in.Roles), limit)
			if listErr != nil {
				return ListFileOutput{
					ProjectID: projectID,
					DatasetID: datasetID,
					Limit:     limit,
					Files:     []ProjectFileItem{},
					Error:     listErr.Error(),
				}, nil
			}

			out := ListFileOutput{
				ProjectID: projectID,
				DatasetID: datasetID,
				Total:     len(files),
				Limit:     limit,
				HasMore:   hasMore,
				Files:     files,
			}
			switch {
			case out.Total == 0:
				out.Message = listFilesEmptyMessage(datasetID, in.Roles)
			case hasMore:
				out.Message = fmt.Sprintf("结果已按 limit=%d 截断，还有更多文件未返回；可指定 dataset_id、缩小 roles 或提高 limit 继续查看。", limit)
			}
			return out, nil
		},
	).WithPermission("read", "", "列出项目或数据集下的文件")
}

// parseOptionalDatasetID 解析可选的 dataset_id：空串返回 0（表示整个项目），
// 非空时复用 parseDatasetID（支持 "@dataset:<id>" 前缀）。
func parseOptionalDatasetID(raw string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	return parseDatasetID(raw)
}

// normalizeListFileLimit 归一化 list_file 的返回条数上限：<=0 取默认值，超过上限时截断。
func normalizeListFileLimit(limit int) (int, error) {
	if limit < 0 {
		return 0, fmt.Errorf("%s: limit must not be negative", ListFileToolName)
	}
	if limit == 0 {
		return listFileDefaultLimit, nil
	}
	if limit > listFileMaxLimit {
		return listFileMaxLimit, nil
	}
	return limit, nil
}

// listFilesEmptyMessage 按作用范围（整个项目 / 指定数据集）与是否按角色过滤给出空提示。
func listFilesEmptyMessage(datasetID int64, roles []string) string {
	scope := "当前项目下"
	if datasetID > 0 {
		scope = "该数据集下"
	}
	if len(roles) == 0 {
		return scope + "还没有文件。"
	}
	return fmt.Sprintf("%s没有角色为 %s 的文件。", scope, strings.Join(roles, " / "))
}
