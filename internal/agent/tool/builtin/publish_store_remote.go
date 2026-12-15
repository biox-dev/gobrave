package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// PublishStoreRemoteToolName 是「把 store 发布到远程仓库」工具名。
const PublishStoreRemoteToolName = "publish_store_remote"

// PublishStoreRemoteInput 是 publish_store_remote 工具的入参。
//
// StoreID 是 store 表主键（字符串以保精度，容错 @store: 前缀），来自
// publish_workflow / publish_script 的返回值；
// URL 是完整远程仓库地址（github / gitee / gitlab 等，必须是 <owner>/<repo> 形态）。
type PublishStoreRemoteInput struct {
	StoreID string `json:"store_id"`
	URL     string `json:"url"`
}

// PublishStoreRemoteOutput 是 publish_store_remote 工具返回给模型的结果。
type PublishStoreRemoteOutput struct {
	runtimecontext.StorePublishRemoteResult
	Error string `json:"error,omitempty"`
}

// PublishStoreRemote 返回一个「把 store 发布到远程仓库」工具。
//
// 行为（与 handler 的 /store/publish-remote 同口径）：
//   - 把 url 写成 store 裸仓库的 git remote（按主机名命名 github / gitee / gitlab ...，
//     同一 url 已配置过则跳过添加）；
//   - 把 store 裸仓库的当前分支 force push 到该 remote；
//   - 返回 remote 名称、分支与本次推送结果，便于模型向用户汇报。
//
// 该工具会修改 store 裸仓库配置并向远程推送，因此声明 write 授权。
func PublishStoreRemote(publisher runtimecontext.StoreRemotePublisher) tool.Tool {
	return tool.NewFunc(
		PublishStoreRemoteToolName,
		`把已经发布到本地组件仓库（store）的脚本 / 工作流推送到远程 git 仓库（GitHub / Gitee / GitLab 等）。

前置条件：
- 必须先用 publish_script / publish_workflow 把脚本或工作流发布到 store，拿到 store_id；
- 目标远程仓库必须已经存在（本工具不会自动在远程创建仓库）；url 必须是完整仓库地址，
  形如 https://github.com/<owner>/<repo>.git 或 git@github.com:<owner>/<repo>.git，
  且路径为 "<owner>/<repo>" 形态。

行为：
- 把 url 写为 store 裸仓库的一个 git remote（按主机名命名，如 github / gitee；同名冲突追加序号）；
- 将 store 裸仓库当前分支推送（force 覆盖远端同名分支）到该 remote；
- 同一个 url 再次发布时会复用已配置的 remote 并继续 push，便于「改了组件再发布一次」。

参数：
- store_id（必填）：store 表主键，可传 "@store:<id>" 形式；来自 publish_script / publish_workflow 的返回值；
- url（必填）：完整远程仓库地址（必须为 "<owner>/<repo>" 形态）。

返回：store_id、url、remote（remote 名称）、remote_added（是否新加了 remote）、branch、
published、pushed（是否真的推了新提交）、up_to_date（远端已最新）、message 与 remotes（仓库当前 remote 列表）。`,
		tool.Schema("把 store 发布到远程仓库的入参", map[string]any{
			"store_id": tool.StringProperty("要发布到远程的 store 主键 ID（必填，整数，字符串以保精度），来自 publish_script / publish_workflow 的返回值。"),
			"url":      tool.StringProperty("完整远程仓库地址（必填），例如 https://github.com/<owner>/<repo>.git 或 git@github.com:<owner>/<repo>.git；必须是 <owner>/<repo> 形态，且仓库需已存在。"),
		}, "store_id", "url"),
		func(ctx context.Context, in PublishStoreRemoteInput) (PublishStoreRemoteOutput, error) {
			storeID, err := parseStoreID(in.StoreID)
			if err != nil {
				return PublishStoreRemoteOutput{}, wrapToolNameError(PublishStoreRemoteToolName, err)
			}
			remoteURL := strings.TrimSpace(in.URL)
			if remoteURL == "" {
				return PublishStoreRemoteOutput{}, fmt.Errorf("%s: url is required", PublishStoreRemoteToolName)
			}
			if publisher == nil {
				return PublishStoreRemoteOutput{}, fmt.Errorf("%s: store remote publisher is not available in this runtime", PublishStoreRemoteToolName)
			}

			if err := authorizeResourceWrite(ctx, PublishStoreRemoteToolName, fmt.Sprintf("Publish store %d to remote %s", storeID, remoteURL), tool.PermissionPreview{}); err != nil {
				return PublishStoreRemoteOutput{}, err
			}

			result, publishErr := publisher.PublishStoreRemote(ctx, runtimecontext.StorePublishRemoteInput{
				StoreID: storeID,
				URL:     remoteURL,
			})
			out := PublishStoreRemoteOutput{StorePublishRemoteResult: result}
			if publishErr != nil {
				out.Error = publishErr.Error()
			}
			return out, nil
		},
	)
}
