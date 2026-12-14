package analysisform

import "strings"

// 表单项作用域。
//
// 一个工作流表单里，不同 DAG 节点（node_id）可能声明同名的脚本输入（例如两个
// prokka 节点都有 species / strain）。如果表单项只用 name 作为键，同名参数会在
// 表单值、request_param、解析结果里互相覆盖。因此脚本节点的表单项统一带上
// scope=node + owner_id=<node_id>，提交值与解析结果都收敛到
//
//	request_param.nodes.<node_id>.<input_name>
//
// 工作流级输入（node_type=input 的输入节点）只声明一次、由所有节点共享，保持
// 顶层的 <input_name>，不带作用域。
const (
	// ScopeNode 表示表单项属于某个脚本节点实例（owner_id 为 DAG 的 node_id）。
	ScopeNode = "node"
	// ScopeWorkflow 表示表单项是工作流级输入（输入节点声明），全流程共享。
	ScopeWorkflow = "workflow"

	// NodesParamKey 是 request_param / params 中按节点实例分组的保留键。
	// 顶层其余键仍表示工作流级输入与元数据（analysis_name / groups ...）。
	NodesParamKey = "nodes"
)

// FormItemName 返回表单项的参数名（脚本输入名 / 工作流输入名）。
func FormItemName(item map[string]any) string {
	if item == nil {
		return ""
	}
	return strings.TrimSpace(anyToString(item["name"]))
}

// FormItemNodeID 返回表单项所属的节点实例 id；工作流级表单项返回空串。
func FormItemNodeID(item map[string]any) string {
	if item == nil {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(anyToString(item["scope"])), ScopeNode) {
		return ""
	}
	return strings.TrimSpace(anyToString(item["owner_id"]))
}

// MarkNodeScoped 把表单项标记为节点实例作用域，并写入展示用的节点名。
func MarkNodeScoped(item map[string]any, nodeID, nodeName string) {
	if item == nil || strings.TrimSpace(nodeID) == "" {
		return
	}
	item["scope"] = ScopeNode
	item["owner_id"] = nodeID
	if name := strings.TrimSpace(nodeName); name != "" {
		item["owner_name"] = name
	}
}

// MarkWorkflowScoped 把表单项标记为工作流级输入。
func MarkWorkflowScoped(item map[string]any) {
	if item == nil {
		return
	}
	item["scope"] = ScopeWorkflow
}

// FormValueKey 返回表单项在「扁平字典」中的唯一键。
//
// 一些按 name 建索引的内部结构（如 db 字段表）需要保留声明顺序，又不能用 name
// 当键（不同节点会重名），因此使用「作用域 + 节点 id + 参数名」的稳定复合键。
func FormValueKey(item map[string]any) string {
	name := FormItemName(item)
	if nodeID := FormItemNodeID(item); nodeID != "" {
		return NodesParamKey + "." + nodeID + "." + name
	}
	return name
}

// LookupFormValue 从提交的 request_param 中读取表单项的值：
// 节点级读取 request_param.nodes.<node_id>.<name>，其余读取顶层 <name>。
func LookupFormValue(requestParam map[string]any, item map[string]any) (any, bool) {
	name := FormItemName(item)
	if name == "" {
		return nil, false
	}
	if nodeID := FormItemNodeID(item); nodeID != "" {
		nodes, _ := requestParam[NodesParamKey].(map[string]any)
		nodeParams, _ := nodes[nodeID].(map[string]any)
		value, ok := nodeParams[name]
		return value, ok
	}
	value, ok := requestParam[name]
	return value, ok
}

// SetFormValue 按表单项作用域把解析结果写回 params：
// 节点级写入 params.nodes.<node_id>.<name>，其余写入顶层 <name>。
func SetFormValue(result map[string]any, item map[string]any, value any) {
	name := FormItemName(item)
	if result == nil || name == "" {
		return
	}
	nodeID := FormItemNodeID(item)
	if nodeID == "" {
		result[name] = value
		return
	}
	nodes, _ := result[NodesParamKey].(map[string]any)
	if nodes == nil {
		nodes = map[string]any{}
		result[NodesParamKey] = nodes
	}
	nodeParams, _ := nodes[nodeID].(map[string]any)
	if nodeParams == nil {
		nodeParams = map[string]any{}
		nodes[nodeID] = nodeParams
	}
	nodeParams[name] = value
}

// NodeParams 返回某个节点实例的完整原始参数视图：顶层工作流级参数为底，
// 节点级参数（nodes.<node_id>）覆盖同名项。
//
// 工作流级输入本来就是全流程共享的，因此在节点视图里保留它们（旧扁平模型里
// 它们与节点参数同处顶层，行为一致）；同名时节点级的值优先。
func NodeParams(requestParam map[string]any, nodeID string) map[string]any {
	result := make(map[string]any, len(requestParam))
	for key, value := range requestParam {
		if key == NodesParamKey {
			continue
		}
		result[key] = value
	}
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return result
	}
	nodes, _ := requestParam[NodesParamKey].(map[string]any)
	nodeParams, _ := nodes[nodeID].(map[string]any)
	for key, value := range nodeParams {
		result[key] = value
	}
	return result
}

// ScopedParam 读取 params 中某个节点实例的参数值：先查 nodes.<node_id>.<name>，
// 未命中再回退到顶层工作流级 <name>。
func ScopedParam(params map[string]any, nodeID, name string) any {
	if params == nil || name == "" {
		return nil
	}
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" {
		nodes, _ := params[NodesParamKey].(map[string]any)
		nodeParams, _ := nodes[nodeID].(map[string]any)
		if value, ok := nodeParams[name]; ok {
			return value
		}
	}
	return params[name]
}

// WorkflowParams 返回去掉 nodes 分组后的顶层参数（工作流级输入 + 元数据）。
// 用作节点的 sample 快照，避免把其它节点的参数（nodes.<other>）混进 meta。
func WorkflowParams(params map[string]any) map[string]any {
	result := make(map[string]any, len(params))
	for key, value := range params {
		if key == NodesParamKey {
			continue
		}
		result[key] = value
	}
	return result
}
