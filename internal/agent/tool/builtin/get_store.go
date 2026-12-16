package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// GetStoreToolName 是「按 ID 查看组件仓库（store）」工具名。
const GetStoreToolName = "get_store"

// GetStoreInput 是 get_store 工具的入参。
//
// StoreID 为 store 表主键（字符串以保精度，容错 @store: 前缀）。
type GetStoreInput struct {
	StoreID string `json:"store_id"`
}

// GetStoreOutput 是 get_store 工具返回给模型的结果。
type GetStoreOutput struct {
	runtimecontext.StoreDetail
	Error string `json:"error,omitempty"`
}

// GetStore 返回一个「按 ID 查看组件仓库（store）」工具。
//
// 行为（与 handler 的 GET /store 同口径）：
//   - 按 store 表主键查询一条 store 记录；
//   - 回填 store_path（PathName 推导）、description（store 仓库 HEAD 的 workflow.json /
//     script.json）、remotes（store 仓库的 git remote 列表）、tags 与 log 等字段。
//
// 该工具是只读的，因此声明 read 授权。
func GetStore(getter runtimecontext.StoreGetter) tool.Tool {
	return tool.NewFunc(
		GetStoreToolName,
		`按 store_id 查看组件仓库（store）单条详情。

返回：store_id、store_type（workflow / script）、name、description（store 裸仓库里
workflow.json / script.json 记录的组件描述）、origin（local=本地发布，remote=远程下载）、
category、tags、path_name、store_path（store 裸仓库目录）、img、log、remotes（仓库配置的
git remote 列表，可据此选择 redownload_store 的 remote_name）以及 created_at / updated_at。

不确定 store_id 时先用 page_store 搜索可安装的组件。store_id 可传 "@store:<id>" 形式。`,
		tool.Schema("按 ID 查看 store 的入参", map[string]any{
			"store_id": tool.StringProperty("store 主键 ID（必填，整数，字符串以保精度），可传 \"@store:<id>\" 形式。"),
		}, "store_id"),
		func(ctx context.Context, in GetStoreInput) (GetStoreOutput, error) {
			storeID, err := parseStoreID(in.StoreID)
			if err != nil {
				return GetStoreOutput{}, wrapToolNameError(GetStoreToolName, err)
			}
			if getter == nil {
				return GetStoreOutput{}, fmt.Errorf("%s: store getter is not available in this runtime", GetStoreToolName)
			}

			detail, getErr := getter.GetStore(ctx, storeID)
			out := GetStoreOutput{StoreDetail: detail}
			if getErr != nil {
				out.Error = getErr.Error()
			}
			return out, nil
		},
	).WithPermission("read", "", "按 ID 查看组件仓库（store）详情")
}
