package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/types"
)

// ImportDatasetDirFilesToolName 是「批量导入数据集目录文件」的工具名。
const ImportDatasetDirFilesToolName = "import_dataset_dir_files"

// ImportDatasetDirFilesInput 是 import_dataset_dir_files 工具的入参。
//
// DatasetID 对应用户消息里的 @dataset:<id> 引用；数据集归属项目取自执行事实
// （tool.ProjectIDFrom），不接受模型指定 project_id。
type ImportDatasetDirFilesInput struct {
	DatasetID string `json:"dataset_id"`     // 数据集 ID（支持 "@dataset:<id>" 形式）
	Role      string `json:"role,omitempty"` // 导入行的文件角色，缺省 DEFAULT
}

// ImportDatasetDirFilesOutput 是 import_dataset_dir_files 工具返回给模型的结果。
//
// Total / Imported / Skipped / Failed 与 types.ImportDatasetDirFilesResult 一致；
// Errors 汇总单个条目导入失败的原因（不影响其余条目继续导入）。
type ImportDatasetDirFilesOutput struct {
	DatasetID int64    `json:"dataset_id,string"`
	Total     int      `json:"total"`
	Imported  int      `json:"imported"`
	Skipped   int      `json:"skipped"`
	Failed    int      `json:"failed"`
	Errors    []string `json:"errors,omitempty"`
	Message   string   `json:"message,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// ImportDatasetDirFiles 返回一个「批量导入数据集目录文件」工具。
//
// 行为：
//   - 解析 dataset_id（容错剥离 @dataset: 前缀）；
//   - 项目取自执行事实（tool.ProjectIDFrom），数据集必须绑定到当前激活项目；
//   - 递归扫描数据集工作目录（utils.GetDatasetDir），把目录与文件按层级注册为
//     go_file 并绑定到数据集：数据集根目录为 parent_id=0，目录行 is_dir=true，
//     子项的 parent_id 指向所在目录；
//   - 按 path + dataset_id 判重，重复执行是幂等的（已存在的条目计为 skipped，
//     并刷新其层级关系）。
//
// 该工具会写库，因此声明 write 授权；导入范围由 dataset_id 决定，没有单独的
// 授权路径入参，因此 pathFrom 为空。
func ImportDatasetDirFiles(writer runtimecontext.DatasetWriter) tool.Tool {
	return tool.NewFunc(
		ImportDatasetDirFilesToolName,
		"把数据集工作目录下的全部文件与子目录递归批量导入为数据集文件（go_file），并按磁盘层级重建目录树。传入 dataset_id（数据集 ID，支持 @dataset:<id>），可选 role（导入行的文件角色，如 BAM / VCF / TABLE / DATABASE，缺省 DEFAULT）。导入会递归包含所有子目录，已导入的文件（相同 path + dataset_id）会跳过，因此可重复调用修复层级。返回 total（扫描条目数）、imported（新导入）、skipped（已存在跳过）、failed（失败）与 errors（失败原因）。适用于用户已把文件放进数据集目录、需要一次性登记到数据集列表的场景；单个文件登记请用 add_file_to_dataset。",
		tool.Schema("批量导入数据集目录文件的入参", map[string]any{
			"dataset_id": tool.StringProperty("数据集 ID（go_dataset 主键，字符串以保精度）。来自用户输入里的 @dataset:<id> 引用。"),
			"role":       tool.StringProperty("导入行的文件角色（go_file.role），可选值 DEFAULT / TABLE / DATABASE 等；缺省 DEFAULT。"),
		}, "dataset_id"),
		func(ctx context.Context, in ImportDatasetDirFilesInput) (ImportDatasetDirFilesOutput, error) {
			projectID, err := requireProjectID(ctx, ImportDatasetDirFilesToolName)
			if err != nil {
				return ImportDatasetDirFilesOutput{}, err
			}

			datasetID, err := parseDatasetID(in.DatasetID)
			if err != nil {
				return ImportDatasetDirFilesOutput{}, fmt.Errorf("%s: %w", ImportDatasetDirFilesToolName, err)
			}

			if writer == nil {
				return ImportDatasetDirFilesOutput{}, fmt.Errorf("%s: dataset writer is not available in this runtime", ImportDatasetDirFilesToolName)
			}

			result, err := writer.ImportDatasetDirFiles(ctx, runtimecontext.ImportDatasetDirFilesInput{
				ProjectID: projectID,
				DatasetID: datasetID,
				Role:      types.NormalizeRole(in.Role),
			})
			if err != nil {
				return ImportDatasetDirFilesOutput{
					DatasetID: datasetID,
					Error:     err.Error(),
				}, nil
			}

			return ImportDatasetDirFilesOutput{
				DatasetID: result.DatasetID,
				Total:     result.Total,
				Imported:  result.Imported,
				Skipped:   result.Skipped,
				Failed:    result.Failed,
				Errors:    result.Errors,
				Message: fmt.Sprintf("已扫描 %d 个条目：新导入 %d 个，跳过 %d 个，失败 %d 个。",
					result.Total, result.Imported, result.Skipped, result.Failed),
			}, nil
		},
	).WithPermission("write", "", "把数据集工作目录下的文件与子目录批量导入为数据集文件")
}
