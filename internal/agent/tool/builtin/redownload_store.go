package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// ReDownloadStoreToolName 是「检查更新组件仓库（store）」工具名。
const ReDownloadStoreToolName = "redownload_store"

// ReDownloadStoreInput 是 redownload_store 工具的入参。
//
// StoreID 是 store 表主键（字符串以保精度，容错 @store: 前缀）。
// 系统只操作唯一远程源 origin，不需要指定 remote 名。
type ReDownloadStoreInput struct {
	StoreID string `json:"store_id"`
}

// ReDownloadStoreOutput 是 redownload_store 工具返回给模型的结果。
type ReDownloadStoreOutput struct {
	runtimecontext.StoreReDownloadResult
	Error string `json:"error,omitempty"`
}

// ReDownloadStore 返回一个「检查更新组件仓库（store）」工具。
//
// 行为（与 handler 的 POST /store/redownload 同口径）：
//   - 打开 store 裸仓库，确认唯一远程源 origin 存在；
//   - 只 fetch origin 上与 store 同名的当前分支，并把该分支指向远端最新提交
//     （远端没有同名分支时直接报错，不会切换 store 分支）；
//   - 更新后从仓库 HEAD 的 workflow.json / script.json 回填 store 元数据。
//
// 该工具会访问远程仓库并写库 / 更新磁盘仓库，因此声明 write 授权。
func ReDownloadStore(downloader runtimecontext.StoreDownloader) tool.Tool {
	return tool.NewFunc(
		ReDownloadStoreToolName,
		`检查更新组件仓库（store）：从 store 仓库的唯一远程源 origin 拉取最新内容。

前置条件：
- store 必须是之前通过 download_store 下载或通过 publish_store_remote 发布过的
  store；只在本地发布过的 store 没有 origin，无法检查更新。

参数：
- store_id（必填）：store 表主键，可传 "@store:<id>" 形式。

行为：
- 只从 origin fetch 与 store 当前分支同名的分支，并把该分支指向远端最新提交；
- 远端没有同名分支时直接报错，不会切换 store 分支；
- 拉取后从仓库 HEAD 的 workflow.json / script.json 回填名称 / 分类 / 封面；
- 远端已是最新时返回 up_to_date=true（幂等成功）。

返回：store_id、up_to_date 与 message。`,
		tool.Schema("检查更新 store 的入参", map[string]any{
			"store_id": tool.StringProperty("要更新的 store 主键 ID（必填，整数，字符串以保精度），可传 \"@store:<id>\" 形式。"),
		}, "store_id"),
		func(ctx context.Context, in ReDownloadStoreInput) (ReDownloadStoreOutput, error) {
			storeID, err := parseStoreID(in.StoreID)
			if err != nil {
				return ReDownloadStoreOutput{}, wrapToolNameError(ReDownloadStoreToolName, err)
			}
			if downloader == nil {
				return ReDownloadStoreOutput{}, fmt.Errorf("%s: store downloader is not available in this runtime", ReDownloadStoreToolName)
			}

			if err := authorizeResourceWrite(ctx, ReDownloadStoreToolName, fmt.Sprintf("Re-download store %d from origin", storeID), tool.PermissionPreview{}); err != nil {
				return ReDownloadStoreOutput{}, err
			}

			result, reDownloadErr := downloader.ReDownloadStore(ctx, runtimecontext.StoreReDownloadInput{StoreID: storeID})
			out := ReDownloadStoreOutput{StoreReDownloadResult: result}
			if reDownloadErr != nil {
				out.Error = reDownloadErr.Error()
			}
			return out, nil
		},
	)
}
