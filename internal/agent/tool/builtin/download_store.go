package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// DownloadStoreToolName 是「从远程 git 仓库下载 store」工具名。
const DownloadStoreToolName = "download_store"

// DownloadStoreInput 是 download_store 工具的入参。
//
// URL 是上游 git 仓库地址（必须是 "<owner>/<repo>" 形态）；StoreType 必填
// workflow / script；Name 留空时取仓库路径作为展示名；Origin 留空默认 remote。
type DownloadStoreInput struct {
	URL       string   `json:"url"`
	StoreType string   `json:"store_type"`
	Name      string   `json:"name"`
	Origin    string   `json:"origin"`
	Category  string   `json:"category"`
	Img       string   `json:"img"`
	Tags      []string `json:"tags"`
}

// DownloadStoreOutput 是 download_store 工具返回给模型的结果。
type DownloadStoreOutput struct {
	runtimecontext.StoreDownloadResult
	Error string `json:"error,omitempty"`
}

// DownloadStore 返回一个「从远程 git 仓库下载 store」工具。
//
// 行为（与 handler 的 POST /store/download 同口径）：
//   - 按 store 裸仓库的 remote 地址去重，同一个仓库不重复下载（已存在时返回原 store_id）；
//   - clone 到临时目录，读取 workflow.json / script.json 得到 workflow_id / script_id 后
//     发布到 storage.base_dir/store/<store_id>；
//   - 从仓库里的导出文件回填名称 / 分类 / 封面等元数据。
//
// 该工具会写库、写入磁盘并访问远程仓库，因此声明 write 授权。
func DownloadStore(downloader runtimecontext.StoreDownloader) tool.Tool {
	return tool.NewFunc(
		DownloadStoreToolName,
		`从远程 git 仓库下载一个组件仓库（store）到本地，供 page_store / install_* 使用。

参数：
- url（必填）：上游仓库地址，形如 https://github.com/<owner>/<repo>.git 或
  git@github.com:<owner>/<repo>.git（路径必须是 "<owner>/<repo>" 形态）；
- store_type（必填）：workflow 或 script；
- name：展示名称，留空时用仓库路径（如 owner/repo）；
- origin：来源标记，留空默认 remote；
- category / img / tags：可选的分类、封面地址与标签（克隆后会再用仓库里的导出文件回填）。

行为：
- 同一个 url 已经下载过（store 仓库的 remote 地址匹配）时不会重复下载，返回已有 store_id
  且 already_exists=true；
- 读取仓库里的 workflow_id / script_id，在 storage.base_dir/store/<workflow_id 或 script_id>
  下创建裸仓库；
- 从仓库 HEAD 的 workflow.json / script.json 回填名称 / 分类 / 封面。

返回：store_id、already_exists、path（本地 store 裸仓库目录）与 message。
需要从远程仓库更新已有 store 时用 redownload_store。`,
		tool.Schema("从远程仓库下载 store 的入参", map[string]any{
			"url": tool.StringProperty("上游 git 仓库地址（必填），必须是 <owner>/<repo> 形态，例如 https://github.com/<owner>/<repo>.git 或 git@github.com:<owner>/<repo>.git。"),
			"store_type": map[string]any{
				"type":        "string",
				"enum":        []string{"workflow", "script"},
				"description": "组件类型（必填）：workflow 下载工作流 store，script 下载脚本 store。",
			},
			"name":     tool.StringProperty("展示名称；留空时使用仓库路径（owner/repo）。"),
			"origin":   tool.StringProperty("来源标记；留空默认 remote。"),
			"category": tool.StringProperty("分类；可选。"),
			"img":      tool.StringProperty("封面图片地址；可选。"),
			"tags": map[string]any{
				"type":        "array",
				"description": "标签列表；可选。",
				"items":       map[string]any{"type": "string"},
			},
		}, "url", "store_type"),
		func(ctx context.Context, in DownloadStoreInput) (DownloadStoreOutput, error) {
			repoURL := strings.TrimSpace(in.URL)
			if repoURL == "" {
				return DownloadStoreOutput{}, fmt.Errorf("%s: url is required", DownloadStoreToolName)
			}
			storeType := strings.ToLower(strings.TrimSpace(in.StoreType))
			if storeType != "workflow" && storeType != "script" {
				return DownloadStoreOutput{}, fmt.Errorf("%s: store_type must be workflow or script", DownloadStoreToolName)
			}
			if downloader == nil {
				return DownloadStoreOutput{}, fmt.Errorf("%s: store downloader is not available in this runtime", DownloadStoreToolName)
			}

			if err := authorizeResourceWrite(ctx, DownloadStoreToolName, fmt.Sprintf("Download store from %s", repoURL), tool.PermissionPreview{}); err != nil {
				return DownloadStoreOutput{}, err
			}

			result, downloadErr := downloader.DownloadStore(ctx, runtimecontext.StoreDownloadInput{
				URL:       repoURL,
				StoreType: storeType,
				Name:      strings.TrimSpace(in.Name),
				Origin:    strings.TrimSpace(in.Origin),
				Category:  strings.TrimSpace(in.Category),
				Img:       strings.TrimSpace(in.Img),
				Tags:      in.Tags,
			})
			out := DownloadStoreOutput{StoreDownloadResult: result}
			if downloadErr != nil {
				out.Error = downloadErr.Error()
			}
			return out, nil
		},
	)
}
