package prepare

import (
	"errors"
	"os"
	"strings"
)

var (
	errEmptyScriptPath = errors.New("node script path is empty")
	errEmptyScript     = errors.New("node script content is empty")
)

// WriteNodeScript 把命令型节点的脚本正文写入 node.ScriptFile()（main.sh / main.R / main.py）。
//
// 命令节点的脚本正文既不落库、也不写成 run.sh：创建 / 更新入口只写这个脚本文件，
// run.sh 是派生产物，由 Prepare 按节点语言生成（见 writeNodeCommand）。
//
// 内容口径：去掉首尾空白后补齐结尾换行；正文为空时返回错误，避免写出空脚本。
func WriteNodeScript(scriptPath, content string) error {
	path := strings.TrimSpace(scriptPath)
	if path == "" {
		return errEmptyScriptPath
	}
	content = ScriptContent(content)
	if content == "" {
		return errEmptyScript
	}
	return writeTextAtomic(path, content, 0o644)
}

// ReadNodeScript 读取命令型节点脚本正文。
//
// 路径为空或文件尚未生成时返回空串与 nil，调用方据此按「还没有脚本」处理
// （例如授权预览里的旧值 diff、更新前的变更判断）。
func ReadNodeScript(scriptPath string) (string, error) {
	path := strings.TrimSpace(scriptPath)
	if path == "" {
		return "", nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(content), nil
}

// ScriptContent 返回脚本正文的标准形式：去掉首尾空白并补齐结尾换行
// （正文为空时返回空串）。写入与授权预览共用同一口径，避免 diff 与实际文件不一致。
func ScriptContent(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content
}
