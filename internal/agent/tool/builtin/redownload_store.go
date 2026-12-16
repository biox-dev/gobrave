package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// ReDownloadStoreToolName 是「检查更新组件仓库（store）」工具名。
const ReDownloadStoreToolName = "redownload_store"

// ReDownloadStoreInput 是 redownload_store 工具的入参。
//
// StoreID 是 store 表主键（字符串以保精度，容错 @store: 前缀）；RemoteName 指定从
// 哪个 git remote 拉取，为空时回退 origin。
type ReDownloadStoreInput struct {
	StoreID    string `json:"store_id"`
	RemoteName string `json:"remote_name"`
}

// ReDownloadStoreOutput 是 redownload_store 工具返回给模型的结果。
type ReDownloadStoreOutput struct {
	runtimecontext.StoreReDownloadResult
	Error string `json:"error,omitempty"`
}

// ReDownloadStore 返回一个「检查更新组件仓库（store）」工具。
//
// 行为（与 handler 的 POST /store/redownload 同口径）：
//   - 打开 store 裸仓库，确认指定 remote 存在（为空时回退 origin）；
//   - fetch 该 remote 并把本地分支指向远端最新提交；
//   - 更新后从仓库 HEAD 的 workflow.json / script.json 回填 store 元数据。
//
// 该工具会访问远程仓库并写库 / 更新磁盘仓库，因此声明 write 授权。
func ReDownloadStore(downloader runtimecontext.StoreDownloader) tool.Tool {
	return tool.NewFunc(
		ReDownloadStoreToolName,
		`检查更新组件仓库（store）：从 store 仓库已配置的远程（git remote）拉取最新内容。

前置条件：
- store 必须是之前通过 download_store 下载或通过 publish_store_remote 配置过 remote 的
  store；只在本地发布过的 store 没有 remote，无法检查更新；
- 可用 get_store 返回的 remotes 查看仓库上已配置的 remote 名称。

参数：
- store_id（必填）：store 表主键，可传 "@store:<id>" 形式；
- remote_name：要拉取的 remote 名称（origin / github / gitee ...），留空时回退 origin。

行为：
- 从指定 remote fetch 并把 store 裸仓库的本地分支指向远端最新提交；
- 拉取后从仓库 HEAD 的 workflow.json / script.json 回填名称 / 分类 / 封面；
- 远端已是最新时返回 up_to_date=true（幂等成功）。

返回：store_id、remote（实际使用的 remote 名）、up_to_date 与 message。`,
		tool.Schema("检查更新 store 的入参", map[string]any{
			"store_id":    tool.StringProperty("要更新的 store 主键 ID（必填，整数，字符串以保精度），可传 \"@store:<id>\" 形式。"),
			"remote_name": tool.StringProperty("要拉取的 git remote 名称（例如 origin / github / gitee）；留空时回退 origin。"),
		}, "store_id"),
		func(ctx context.Context, in ReDownloadStoreInput) (ReDownloadStoreOutput, error) {
			storeID, err := parseStoreID(in.StoreID)
			if err != nil {
				return ReDownloadStoreOutput{}, wrapToolNameError(ReDownloadStoreToolName, err)
			}
			if downloader == nil {
				return ReDownloadStoreOutput{}, fmt.Errorf("%s: store downloader is not available in this runtime", ReDownloadStoreToolName)
			}

			remoteName := strings.TrimSpace(in.RemoteName)
			description := fmt.Sprintf("Re-download store %d", storeID)
			if remoteName != "" {
				description = fmt.Sprintf("Re-download store %d from remote %s", storeID, remoteName)
			}
			if err := authorizeResourceWrite(ctx, ReDownloadStoreToolName, description, tool.PermissionPreview{}); err != nil {
				return ReDownloadStoreOutput{}, err
			}

			result, reDownloadErr := downloader.ReDownloadStore(ctx, runtimecontext.StoreReDownloadInput{
				StoreID:    storeID,
				RemoteName: remoteName,
			})
			out := ReDownloadStoreOutput{StoreReDownloadResult: result}
			if reDownloadErr != nil {
				out.Error = reDownloadErr.Error()
			}
			return out, nil
		},
	)
}
