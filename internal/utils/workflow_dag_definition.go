package utils

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DagDefinitionFileName 是工作流目录下 DAG 定义的文件名。
//
// dag_definition 不再作为数据库字段持久化，dag_definition.json 是唯一数据源：
// 保存侧（SaveWorkflow / SaveWorkflowDag）把它写入工作流目录（GetWorkflowFileDir），
// 读取侧统一通过 ReadWorkflowDagDefinitionFile / ReadWorkflowDagDefinition 从文件获取。
const DagDefinitionFileName = "dag_definition.json"

// WorkflowDagDefinitionPath 返回工作流目录下 dag_definition.json 的绝对路径。
// 路径只取决于 baseDir / projectID（int64）/ workflowID（都参与目录拼接）。
func WorkflowDagDefinitionPath(baseDir string, projectID int64, workflowID string) string {
	return filepath.Join(GetWorkflowFileDir(baseDir, projectID, workflowID), DagDefinitionFileName)
}

// WriteWorkflowDagDefinition 将 dag_definition 内容格式化（两空格缩进）后写入工作流目录下的
// dag_definition.json（详见 writeDagDefinitionFile）。
func WriteWorkflowDagDefinition(baseDir string, projectID int64, workflowID, content string) error {
	return writeDagDefinitionFile(WorkflowDagDefinitionPath(baseDir, projectID, workflowID), content)
}

// ReadWorkflowDagDefinitionFile 读取工作流目录下 dag_definition.json 的原始内容，文件不存在时返回 nil。
func ReadWorkflowDagDefinitionFile(baseDir string, projectID int64, workflowID string) ([]byte, error) {
	return readDagDefinitionFile(WorkflowDagDefinitionPath(baseDir, projectID, workflowID))
}

// ReadWorkflowDagDefinition 读取并解析工作流目录下的 dag_definition.json，缺失 / 空内容返回空 map。
func ReadWorkflowDagDefinition(baseDir string, projectID int64, workflowID string) (map[string]any, error) {
	return readDagDefinition(WorkflowDagDefinitionPath(baseDir, projectID, workflowID))
}

// WorkflowInputNodePrefix 是可视化视图注入的工作流输入节点保留 id 前缀。
// 这类节点/边只用于画布展示，不属于 dag_definition 的持久化结构。
const WorkflowInputNodePrefix = "__workflow_input__"

// RenderDagDefinition 按落盘口径返回 dag_definition.json 的最终正文（不写盘）。
//
// 与 writeDagDefinitionFile 共用同一份清洗 / 格式化逻辑，供写前预览（Plan*）使用：
// 授权前展示的 diff 因此与真正落盘的内容一致。内容为空（含纯空白）时返回 nil。
func RenderDagDefinition(path, content string) ([]byte, error) {
	if strings.TrimSpace(content) == "" {
		return nil, nil
	}
	normalized := normalizeDagDefinition([]byte(content))
	// 画布只编辑 nodes/edges，提交的 dag_definition 通常不含 inputs；
	// 整体覆盖前沿用磁盘上已有的工作流级输入，避免保存一次就把 inputs 清空。
	normalized = preserveDagInputsIfMissing(path, normalized)
	formatted, err := FormatJSONIndent(normalized)
	if err != nil {
		return nil, fmt.Errorf("invalid dag_definition json: %w", err)
	}
	return formatted, nil
}

// writeDagDefinitionFile 将 dag_definition 内容格式化（两空格缩进）后写入指定路径。
//
// 落盘前先做 normalizeDagDefinition 清理：
//   - 剔除 edge.id（可从 source/sourceHandle/target/targetHandle 派生，不必持久化）；
//   - 剔除带 virtual:true 标记或 id 命中文档输入节点保留前缀的虚拟节点/边
//     （这些由可视化接口按需生成，写回会污染定义）。
//
// 格式化走 utils.FormatJSONIndent：只重排空白，保留原始键顺序与数字字面量，
// 这样前端压缩过的 JSON 落盘后是可读、易 diff 的格式（git 提交时 diff 才稳定）。
// 内容为空（含纯空白）时不写入（保留磁盘上已有文件），因此局部保存不会用空值覆盖历史 DAG；
// 内容不是合法 JSON 时返回错误且不落盘，避免把非法内容固化到磁盘。
func writeDagDefinitionFile(path, content string) error {
	formatted, err := RenderDagDefinition(path, content)
	if err != nil {
		return err
	}
	if len(formatted) == 0 {
		return nil
	}
	return WriteFileEnsureDir(path, formatted)
}

// preserveDagInputsIfMissing 在提交的 dag_definition 缺少 inputs 键时，沿用磁盘上已有的 inputs。
//
// 可视化画布只维护 nodes/edges，不提交 inputs；若直接整体覆盖，工作流级输入会被清空。
// 只有「键不存在」才沿用：
//   - 提交 "inputs": [] 表示显式清空，不会被覆盖；
//   - 提交 "inputs": [...] 表示显式更新，原样保留。
func preserveDagInputsIfMissing(path string, raw []byte) []byte {
	var incoming map[string]any
	if err := json.Unmarshal(raw, &incoming); err != nil {
		return raw
	}
	if _, exists := incoming["inputs"]; exists {
		return raw
	}

	existingData, err := os.ReadFile(path)
	if err != nil || len(existingData) == 0 {
		return raw
	}
	var existing map[string]any
	if err := json.Unmarshal(existingData, &existing); err != nil {
		return raw
	}
	inputs, exists := existing["inputs"]
	if !exists || inputs == nil {
		return raw
	}

	incoming["inputs"] = inputs
	return marshalDagNoHTMLEscape(incoming, raw)
}

// marshalDagNoHTMLEscape 序列化 dag，关闭 HTML 转义并保留原始文本作为失败回退。
func marshalDagNoHTMLEscape(dag map[string]any, fallback []byte) []byte {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(dag); err != nil {
		return fallback
	}
	return bytes.TrimSpace(buf.Bytes())
}

// normalizeDagDefinition 清理 dag_definition 中不应持久化的字段。
// 内容不是合法 JSON（或无需清理）时原样返回，交给 FormatJSONIndent 做校验/格式化。
func normalizeDagDefinition(raw []byte) []byte {
	var dag map[string]any
	if err := json.Unmarshal(raw, &dag); err != nil {
		return raw
	}

	changed := false

	if nodes, ok := dag["nodes"].([]any); ok {
		kept := make([]any, 0, len(nodes))
		nodeChanged := false
		for _, nodeAny := range nodes {
			node, ok := nodeAny.(map[string]any)
			if !ok {
				kept = append(kept, nodeAny)
				continue
			}
			if dagFlagTrue(node["virtual"]) || strings.HasPrefix(dagNodeID(node), WorkflowInputNodePrefix) {
				nodeChanged = true
				continue
			}
			kept = append(kept, nodeAny)
		}
		if nodeChanged {
			dag["nodes"] = kept
			changed = true
		}
	}

	if edges, ok := dag["edges"].([]any); ok {
		kept := make([]any, 0, len(edges))
		edgeChanged := false
		for _, edgeAny := range edges {
			edge, ok := edgeAny.(map[string]any)
			if !ok {
				kept = append(kept, edgeAny)
				continue
			}
			source := strings.TrimSpace(fmt.Sprintf("%v", edge["source"]))
			target := strings.TrimSpace(fmt.Sprintf("%v", edge["target"]))
			if dagFlagTrue(edge["virtual"]) ||
				strings.HasPrefix(source, WorkflowInputNodePrefix) ||
				strings.HasPrefix(target, WorkflowInputNodePrefix) {
				edgeChanged = true
				continue
			}
			if _, exists := edge["id"]; exists {
				delete(edge, "id")
				edgeChanged = true
			}
			kept = append(kept, edgeAny)
		}
		if edgeChanged {
			dag["edges"] = kept
			changed = true
		}
	}

	if !changed {
		return raw
	}

	// 用 Encoder 关闭 HTML 转义，避免把节点名里的 <、>、& 改写成 \u003c 之类，
	// 保持与原始定义一致的文本内容（后续 FormatJSONIndent 只负责缩进）。
	return marshalDagNoHTMLEscape(dag, raw)
}

func dagNodeID(node map[string]any) string {
	for _, key := range []string{"id", "node_id"} {
		value := strings.TrimSpace(fmt.Sprintf("%v", node[key]))
		if value != "" && value != "<nil>" {
			return value
		}
	}
	return ""
}

func dagFlagTrue(v any) bool {
	switch value := v.(type) {
	case bool:
		return value
	case string:
		return strings.EqualFold(strings.TrimSpace(value), "true")
	default:
		return false
	}
}

// readDagDefinitionFile 读取指定路径下 dag_definition.json 的原始内容。
// 文件不存在时返回 nil（不视为错误），便于调用方按“无 DAG 定义”处理。
func readDagDefinitionFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return data, nil
}

// readDagDefinition 读取并解析指定路径下的 dag_definition.json。
// 文件不存在或内容为空时返回空 map（不视为错误）；内容非法 JSON 时返回错误。
func readDagDefinition(path string) (map[string]any, error) {
	data, err := readDagDefinitionFile(path)
	if err != nil || len(data) == 0 {
		return map[string]any{}, err
	}
	result := make(map[string]any)
	if err := json.Unmarshal(data, &result); err != nil {
		return map[string]any{}, err
	}
	return result, nil
}
