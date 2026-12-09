package builtin

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/types"
)

// AddFileToDatasetToolName 是「把文件添加到数据集」的工具名。
const AddFileToDatasetToolName = "add_file_to_dataset"

// AddFileToDatasetInput 是 add_file_to_dataset 工具的入参。
//
// DatasetID 对应用户消息里的 @dataset:<id> 引用；Path 必须是存在的文件或目录
// 路径。其余字段与 types.AddFileToDatasetRequest 语义一致。
type AddFileToDatasetInput struct {
	DatasetID string `json:"dataset_id"`          // 数据集 ID（支持 "@dataset:<id>" 形式）
	Path      string `json:"path"`                // 文件路径：绝对路径或相对数据集目录
	Role      string `json:"role,omitempty"`      // 文件角色，缺省 DEFAULT
	FileName  string `json:"file_name,omitempty"` // 展示文件名，缺省取 basename
	ParentID  string `json:"parent_id,omitempty"` // 所在目录行的 go_file.id（支持 "@file:<id>"），空表示数据集根目录
	Prefix    string `json:"prefix,omitempty"`    // 基因组索引前缀（go_file.prefix），缺省空
	IsDir     bool   `json:"is_dir,omitempty"`    // 标记该行是目录；缺省按磁盘实际类型判断
	IsCopy    bool   `json:"is_copy,omitempty"`
}

// AddFileToDatasetOutput 是 add_file_to_dataset 工具返回给模型的结果。
type AddFileToDatasetOutput struct {
	DatasetID int64  `json:"dataset_id,string"`
	FileID    int64  `json:"file_id,string"`
	FilePath  string `json:"file_path"`
	FileName  string `json:"file_name"`
	Role      string `json:"role,omitempty"`
	Format    string `json:"format,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

// AddFileToDataset 返回一个「把文件添加到数据集」工具。
//
// 行为：
//   - 解析 dataset_id（容错剥离 @dataset: 前缀）；
//   - 项目取自执行事实（tool.ProjectIDFrom），数据集必须属于当前激活项目；
//   - path 为绝对路径时要求位于存储根目录内，相对路径相对数据集工作目录解析；
//   - 复用 AddFileToDataset 业务链路：登记（或复用）go_file 并建立
//     go_file.dataset_id 归属，按 role 归档文件。
//
// 该工具会写库 / 可能复制文件，因此声明 write 授权，授权路径取入参 path。
func AddFileToDataset(writer runtimecontext.DatasetWriter) tool.Tool {
	return tool.NewFunc(
		AddFileToDatasetToolName,
		"把一个文件添加到数据集。传入 dataset_id（数据集 ID，支持 @dataset:<id>）与 path（文件或目录路径）：绝对路径必须位于项目存储根目录内，相对路径相对数据集工作目录解析。可选 role（文件角色，如 BAM / VCF / DEFAULT，缺省 DEFAULT；登记参考数据库 / 基因组索引时传 DATABASE）、file_name（展示文件名，缺省取文件名）、parent_id（所在目录行的 id，缺省数据集根目录）、prefix（基因组索引前缀，如 GRCh38）、is_dir（显式标记为目录）、is_copy（先把文件复制到数据集目录再登记）。每个数据库只登记一个 file：一个数据库目录登记一次即可，不要逐个文件登记。完成后文件会出现在该数据集的文件列表中。",
		tool.Schema("把文件添加到数据集的入参", map[string]any{
			"dataset_id": tool.StringProperty("数据集 ID（go_dataset 主键，字符串以保精度）。来自用户输入里的 @dataset:<id> 引用。"),
			"path":       tool.StringProperty("要添加的文件路径，必须是存在的文件或目录。绝对路径必须在项目存储根目录内；相对路径相对数据集工作目录（get_dataset 返回的 path）解析。数据库目录可直接传目录路径。"),
			"role":       tool.StringProperty("文件角色（go_file.role），可选值 DEFAULT / TABLE / DATABASE；缺省 DEFAULT。数据库 / 参考索引请传 DATABASE。"),
			"file_name":  tool.StringProperty("展示文件名；缺省取路径的 basename。"),
			"parent_id":  tool.StringProperty("所在目录行的 go_file.id（字符串以保精度，支持 @file:<id>）；缺省或 0 表示数据集根目录。"),
			"prefix":     tool.StringProperty("基因组索引前缀（go_file.prefix，如 GRCh38），相对 path 目录拼接；缺省空。"),
			"is_dir":     tool.BooleanProperty("为 true 时把该行标记为目录；不传时按磁盘实际类型判断。"),
			"is_copy":    tool.BooleanProperty("为 true 时先把文件复制到数据集目录（文件名加时间戳前缀）再登记。"),
		}, "dataset_id", "path"),
		func(ctx context.Context, in AddFileToDatasetInput) (AddFileToDatasetOutput, error) {
			projectID, err := requireProjectID(ctx, AddFileToDatasetToolName)
			if err != nil {
				return AddFileToDatasetOutput{}, err
			}

			datasetID, err := parseDatasetID(in.DatasetID)
			if err != nil {
				return AddFileToDatasetOutput{}, fmt.Errorf("%s: %w", AddFileToDatasetToolName, err)
			}

			if writer == nil {
				return AddFileToDatasetOutput{}, fmt.Errorf("%s: dataset writer is not available in this runtime", AddFileToDatasetToolName)
			}

			path := strings.TrimSpace(in.Path)
			if path == "" {
				return AddFileToDatasetOutput{}, fmt.Errorf("%s: path is required", AddFileToDatasetToolName)
			}

			parentID, err := parseParentID(in.ParentID)
			if err != nil {
				return AddFileToDatasetOutput{}, fmt.Errorf("%s: %w", AddFileToDatasetToolName, err)
			}

			result, err := writer.AddFileToDataset(ctx, runtimecontext.DatasetFileAddInput{
				ProjectID: projectID,
				DatasetID: datasetID,
				Path:      path,
				Role:      types.NormalizeRole(in.Role),
				FileName:  in.FileName,
				ParentID:  parentID,
				Prefix:    strings.TrimSpace(in.Prefix),
				IsDir:     in.IsDir,
				IsCopy:    in.IsCopy,
			})
			if err != nil {
				return AddFileToDatasetOutput{
					DatasetID: datasetID,
					FilePath:  path,
					Error:     err.Error(),
				}, nil
			}

			return AddFileToDatasetOutput{
				DatasetID: result.DatasetID,
				FileID:    result.FileID,
				FilePath:  result.FilePath,
				FileName:  result.FileName,
				Role:      string(result.Role),
				Format:    result.Format,
				Size:      result.Size,
				Message:   "文件已添加到数据集。",
			}, nil
		},
	).WithPermission("write", "path", "把文件添加（登记）到数据集")
}

// parseParentID 解析父目录行 id（go_file.id）：空串 / "0" 表示数据集根目录，
// 容错剥离 "@file:" 前缀（模型有时会把父目录写成引用形式）。
func parseParentID(raw string) (int64, error) {
	idStr := strings.TrimSpace(raw)
	if idStr == "" || idStr == "0" {
		return 0, nil
	}
	if idx := strings.Index(idStr, "@file:"); idx >= 0 {
		idStr = strings.TrimSpace(idStr[idx+len("@file:"):])
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid parent_id %q: %w", idStr, err)
	}
	if id < 0 {
		return 0, fmt.Errorf("parent_id must not be negative")
	}
	return id, nil
}
