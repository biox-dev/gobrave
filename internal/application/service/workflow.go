package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
)

type workflowService struct {
	workflowRepo  interfaces.WorkflowRepository
	containerRepo interfaces.ContainerRepository
	projectRepo   interfaces.ProjectRepository
	analysisRepo  interfaces.AnalysisRepository
	cfg           *config.Config
}

func NewWorkflowService(
	workflowRepo interfaces.WorkflowRepository,
	containerRepo interfaces.ContainerRepository,
	projectRepo interfaces.ProjectRepository,
	analysisRepo interfaces.AnalysisRepository,
	cfg *config.Config,
) interfaces.WorkflowService {
	return &workflowService{
		workflowRepo:  workflowRepo,
		containerRepo: containerRepo,
		projectRepo:   projectRepo,
		analysisRepo:  analysisRepo,
		cfg:           cfg,
	}
}

// workflowDagDefinitionFile 读取工作流目录下 dag_definition.json 的原始内容。
// dag_definition 不再是数据库字段，所有读取方（可视化 DAG、导出、formJson、脚本引用检查）
// 都通过这里统一取文件内容；文件不存在时返回 nil（不视为错误）。
func (s *workflowService) workflowDagDefinitionFile(ctx context.Context, findWorkflow *types.Workflow) ([]byte, error) {
	if findWorkflow == nil {
		return nil, nil
	}
	return utils.ReadWorkflowDagDefinitionFile(s.cfg.Storage.BaseDir, findWorkflow.ProjectID, findWorkflow.WorkflowID)
}

func (s *workflowService) GetWorkflowByID(ctx context.Context, id int64) (*types.Workflow, error) {
	return s.workflowRepo.GetWorkflowByID(ctx, id)
}

func (s *workflowService) PageWorkflow(ctx context.Context, pagination *types.Pagination, query *types.WorkflowPageQuery) ([]*types.Workflow, int64, error) {
	return s.workflowRepo.PageWorkflow(ctx, pagination, query)
}

func (s *workflowService) ExistsWorkflowInProjectByWorkflowID(ctx context.Context, projectID int64, workflowID string) (*types.Workflow, error) {
	return s.workflowRepo.ExistsWorkflowInProjectByWorkflowID(ctx, projectID, workflowID)
}

func (s *workflowService) PageScript(ctx context.Context, pagination *types.Pagination, query *types.ScriptPageQuery) ([]*types.Script, int64, error) {
	return s.workflowRepo.PageScript(ctx, pagination, query)
}

func (s *workflowService) GetScriptByID(ctx context.Context, id int64) (*types.Script, error) {
	return s.workflowRepo.GetScriptByID(ctx, id)
}

func (s *workflowService) ExistsScriptInProjectByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error) {
	return s.workflowRepo.ExistsScriptInProjectByScriptID(ctx, projectID, scriptID)
}
func (s *workflowService) GetWorkflowVisByWorkflowID(ctx context.Context, workflowID int64) (map[string]any, error) {
	findWorkflow, err := s.workflowRepo.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		return nil, err
	}
	return s.GetWorkflowVisByWorkflow(ctx, findWorkflow)
}
func (s *workflowService) GetWorkflowVisByWorkflow(ctx context.Context, findWorkflow *types.Workflow) (map[string]any, error) {
	// findWorkflow, err := s.workflowRepo.GetWorkflowByWorkflowID(ctx, workflowID)
	// if err != nil {
	// 	return nil, err
	// }

	dagDefinition := make(map[string]any)
	dagBytes, err := s.workflowDagDefinitionFile(ctx, findWorkflow)
	if err != nil {
		return nil, err
	}
	if len(dagBytes) == 0 {
		return dagDefinition, nil
	}
	if err := json.Unmarshal(dagBytes, &dagDefinition); err != nil {
		return dagDefinition, nil
	}

	nodesRaw, ok := dagDefinition["nodes"].([]any)
	if !ok || len(nodesRaw) == 0 {
		return dagDefinition, nil
	}

	scriptIDs := make([]string, 0, len(nodesRaw))
	seen := make(map[string]struct{})
	for _, nodeAny := range nodesRaw {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		scriptID, _ := node["script_id"].(string)
		if scriptID == "" {
			continue
		}
		if _, exists := seen[scriptID]; exists {
			continue
		}
		seen[scriptID] = struct{}{}
		scriptIDs = append(scriptIDs, scriptID)
	}

	scriptNodeMap := make(map[string]map[string]any)
	if len(scriptIDs) > 0 {
		scripts, err := s.workflowRepo.FindScriptsByScriptIDs(ctx, findWorkflow.ProjectID, scriptIDs)
		if err != nil {
			return nil, err
		}
		// io_schema 以脚本目录下的 io_schema.json 为准，这里直接使用项目主键。
		for _, script := range scripts {
			scriptNodeMap[script.ScriptID] = buildScriptVisItem(s.cfg.Storage.BaseDir, findWorkflow.ProjectID, script)
		}
	}

	nodesRes := make([]any, 0, len(nodesRaw))
	usedNodeIDs := make(map[string]struct{}, len(nodesRaw))
	for _, nodeAny := range nodesRaw {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}

		scriptID, _ := node["script_id"].(string)
		scriptNode, exists := scriptNodeMap[scriptID]
		var merged map[string]any
		if exists {
			merged = cloneAnyMap(scriptNode)
			for k, v := range node {
				merged[k] = v
			}
		} else {
			merged = cloneAnyMap(node)
			merged["name"] = "unknown"
		}

		// 节点标识统一收敛为合并后的 id / node_id：
		// dag_definition 里 node_id 与 id 是等价的任意字符串（见 agent 工具约定），
		// agent 生成的定义可能只写 id，而脚本模板默认 node_id 是 script_id_1。
		// 这里优先采用定义里显式给出的值，缺失时才回退到脚本模板的默认值；
		// 重复值追加序号，保证画布上节点 id 唯一。
		nodeID := firstNonEmptyString(visString(node["node_id"]), visString(node["id"]), visString(merged["node_id"]))
		if nodeID != "" {
			merged["node_id"] = uniqueVisNodeID(nodeID, usedNodeIDs)
			merged["id"] = merged["node_id"]
		}
		nodesRes = append(nodesRes, merged)
	}

	dagDefinition["nodes"] = nodesRes
	return dagDefinition, nil
}

// GetWorkflowVisForEditor 返回面向画布编辑器的可视化 DAG。
//
// 与 GetWorkflowVisByWorkflow 的区别：在前者基础上补充仅用于展示的
// 工作流输入节点与输入边（dag_definition.inputs.columns 与脚本输入/scatter.names 的连线），
// 并为缺失 id 的 edge 派生稳定 id。这些补充内容只存在于接口响应中，
// 不会写回 dag_definition（utils.WriteWorkflowDagDefinition 也会剔除带标记的虚拟节点/边）。
// 运行时编译（recovery / preview）仍使用 GetWorkflowVisByWorkflow / ...ID 的原始结构，
// 避免虚拟输入节点被当成可执行节点。
func (s *workflowService) GetWorkflowVisForEditor(ctx context.Context, findWorkflow *types.Workflow) (map[string]any, error) {
	vis, err := s.GetWorkflowVisByWorkflow(ctx, findWorkflow)
	if err != nil {
		return nil, err
	}
	enrichWorkflowVisInputs(vis)
	return vis, nil
}

// workflowInputNodePrefix 是可视化视图注入的工作流输入节点 id 前缀。
// 与 utils.WorkflowInputNodePrefix 保持同一来源：保存侧据此识别并剔除虚拟节点/边。
const workflowInputNodePrefix = utils.WorkflowInputNodePrefix

// enrichWorkflowVisInputs 在可视化 DAG 上补充工作流输入节点与输入边。
//
// 规则：
//   - 每个 dag_definition.inputs 项生成一个虚拟输入节点，输出端口为 columns（无 columns 时为 name）；
//   - 节点 scatter.names 按位置与 scatter.field 对应输入的 columns 一一连线；
//   - 其余脚本输入名若命中 columns（或无 columns 时的 name），也从输入节点连线；
//   - 已经存在真实边的 (target, targetHandle) 不重复连线；
//   - 所有边缺少 id 时按 source/sourceHandle/target/targetHandle 派生，落盘时可省略 id。
func enrichWorkflowVisInputs(vis map[string]any) {
	if len(vis) == 0 {
		return
	}

	nodes, _ := vis["nodes"].([]any)
	edges, _ := vis["edges"].([]any)

	ensureVisEdgeIDs(edges)

	existingNodeIDs := make(map[string]struct{}, len(nodes))
	for _, nodeAny := range nodes {
		if node, ok := nodeAny.(map[string]any); ok {
			if id := visNodeID(node); id != "" {
				existingNodeIDs[id] = struct{}{}
			}
		}
	}

	// 已有真实连接（含方向与端口），虚拟边不覆盖。
	connectedTargets := make(map[string]struct{}, len(edges))
	for _, edgeAny := range edges {
		if edge, ok := edgeAny.(map[string]any); ok {
			connectedTargets[visEdgeTargetKey(edge)] = struct{}{}
		}
	}

	inputs, _ := vis["inputs"].([]any)
	if len(inputs) == 0 {
		vis["edges"] = edges
		return
	}

	minX, minY := visNodeMinPosition(nodes)

	inputNodeIDs := make(map[string]struct{}, len(inputs))
	// handle → 虚拟输入节点 id：columns 的每一项，或没有 columns 时该 input 的 name。
	handleSourceNode := make(map[string]string)
	columnsByField := make(map[string][]string)

	extraNodes := make([]any, 0, len(inputs))
	extraEdges := make([]any, 0)

	for index, inputAny := range inputs {
		input, ok := inputAny.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(visString(input["name"]))
		if name == "" {
			continue
		}
		columns := visStringSlice(input["columns"])
		columnsByField[name] = columns

		nodeID := workflowInputNodePrefix + name
		if _, exists := existingNodeIDs[nodeID]; exists {
			continue
		}
		inputNodeIDs[nodeID] = struct{}{}

		label := strings.TrimSpace(visString(input["label"]))
		if label == "" {
			label = name
		}
		portType := strings.TrimSpace(visString(input["input_type"]))
		if portType == "" {
			portType = "file"
		}

		ports := make(map[string]any, len(columns))
		if len(columns) == 0 {
			ports[name] = map[string]any{"type": portType}
			handleSourceNode[name] = nodeID
		} else {
			for _, column := range columns {
				if column == "" {
					continue
				}
				ports[column] = map[string]any{"type": portType}
				handleSourceNode[column] = nodeID
			}
		}

		extraNodes = append(extraNodes, map[string]any{
			"id":                nodeID,
			"node_id":           nodeID,
			"name":              label,
			"component_type":    "input",
			"is_workflow_input": true,
			"virtual":           true,
			"position": map[string]any{
				"x": minX - 320,
				"y": minY + float64(index)*140,
			},
			"inputs":  map[string]any{},
			"outputs": ports,
			"columns": columns,
		})
	}

	addEdge := func(source, sourceHandle, target, targetHandle string) {
		if source == "" || target == "" || strings.TrimSpace(targetHandle) == "" {
			return
		}
		key := target + "\x00" + targetHandle
		if _, exists := connectedTargets[key]; exists {
			return
		}
		connectedTargets[key] = struct{}{}
		edge := map[string]any{
			"source":       source,
			"sourceHandle": sourceHandle,
			"target":       target,
			"targetHandle": targetHandle,
			"virtual":      true,
		}
		ensureVisEdgeIDs([]any{edge})
		extraEdges = append(extraEdges, edge)
	}

	// 1) scatter：scatter.names 与 scatter.field 对应输入的 columns 按位置配对。
	for _, nodeAny := range nodes {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		target := visNodeID(node)
		if target == "" {
			continue
		}
		scatter, _ := node["scatter"].(map[string]any)
		if scatter == nil {
			continue
		}
		field := strings.TrimSpace(visString(scatter["field"]))
		// scatter.field 通常是工作流输入名；也允许直接写成某个输出列名。
		source := workflowInputNodePrefix + field
		if _, ok := inputNodeIDs[source]; !ok {
			mapped, ok := handleSourceNode[field]
			if !ok {
				continue
			}
			source = mapped
		}
		columns := columnsByField[field]
		names := visStringSlice(scatter["names"])
		for i, name := range names {
			sourceHandle := name
			if i < len(columns) && columns[i] != "" {
				sourceHandle = columns[i]
			}
			addEdge(source, sourceHandle, target, name)
		}
	}

	// 2) 普通脚本输入：输入名命中 columns（或无 columns 时的 input.name）即连线。
	for _, nodeAny := range nodes {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		target := visNodeID(node)
		if target == "" {
			continue
		}
		inputsMap, _ := node["inputs"].(map[string]any)
		for handle := range inputsMap {
			source, exists := handleSourceNode[handle]
			if !exists {
				continue
			}
			addEdge(source, handle, target, handle)
		}
	}

	if len(extraNodes) > 0 {
		vis["nodes"] = append(extraNodes, nodes...)
	}
	if len(extraEdges) > 0 {
		vis["edges"] = append(edges, extraEdges...)
	} else {
		vis["edges"] = edges
	}
}

// ensureVisEdgeIDs 为缺少 id 的边按 source/sourceHandle/target/targetHandle 派生稳定 id。
// 落盘的 dag_definition 允许省略 id，可视化接口返回时再补，保持存储结构干净。
func ensureVisEdgeIDs(edges []any) {
	for _, edgeAny := range edges {
		edge, ok := edgeAny.(map[string]any)
		if !ok {
			continue
		}
		if strings.TrimSpace(visString(edge["id"])) != "" {
			continue
		}
		edge["id"] = "xy-edge__" +
			visString(edge["source"]) + visString(edge["sourceHandle"]) + "-" +
			visString(edge["target"]) + visString(edge["targetHandle"])
	}
}

func visNodeID(node map[string]any) string {
	return firstNonEmptyString(visString(node["id"]), visString(node["node_id"]))
}

func visEdgeTargetKey(edge map[string]any) string {
	return visString(edge["target"]) + "\x00" + visString(edge["targetHandle"])
}

func visNodeMinPosition(nodes []any) (float64, float64) {
	minX, minY := 0.0, 0.0
	found := false
	for _, nodeAny := range nodes {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		position, _ := node["position"].(map[string]any)
		if position == nil {
			continue
		}
		x, okX := visFloat(position["x"])
		y, okY := visFloat(position["y"])
		if !okX || !okY {
			continue
		}
		if !found || x < minX {
			minX = x
		}
		if !found || y < minY {
			minY = y
		}
		found = true
	}
	return minX, minY
}

func visFloat(v any) (float64, bool) {
	switch value := v.(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case json.Number:
		f, err := value.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

// visString 把 JSON 标量转成字符串，nil 返回空串（不返回 "<nil>"）。
func visString(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	default:
		return fmt.Sprintf("%v", value)
	}
}

func visStringSlice(raw any) []string {
	switch value := raw.(type) {
	case []string:
		return value
	case []any:
		result := make([]string, 0, len(value))
		for _, item := range value {
			if s := strings.TrimSpace(visString(item)); s != "" {
				result = append(result, s)
			}
		}
		return result
	default:
		return nil
	}
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// uniqueVisNodeID 保证可视化视图中节点 id 唯一；重复时追加 _2、_3 ...
func uniqueVisNodeID(base string, used map[string]struct{}) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	if _, exists := used[base]; !exists {
		used[base] = struct{}{}
		return base
	}
	for index := 2; ; index++ {
		candidate := fmt.Sprintf("%s_%d", base, index)
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}

func (s *workflowService) GetScriptByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error) {
	return s.workflowRepo.GetScriptByScriptID(ctx, projectID, scriptID)
}

// ScriptToNode 对应 python 版 pipeline_service.script_to_node：
// 按主键查询 script，并复用 buildScriptVisItem（即 GetWorkflowVisByWorkflow 中构造 script 可视化节点的逻辑），
// 再结合已有 dag_definition 计算唯一 node_id，返回可直接被前端画布 addNode 使用的节点数据。
func (s *workflowService) ScriptToNode(ctx context.Context, workflowID int64, scriptID int64) (map[string]any, error) {
	if scriptID == 0 {
		return nil, fmt.Errorf("invalid script id: %d", scriptID)
	}

	findWorkflow, err := s.workflowRepo.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		return nil, err
	}

	script, err := s.workflowRepo.GetScriptByID(ctx, scriptID)
	if err != nil {
		return nil, err
	}

	// get_script_item: 复用 script 可视化节点构造逻辑
	node := buildScriptVisItem(s.cfg.Storage.BaseDir, script.ProjectID, script)

	// script_to_node: 统计 DAG 中引用同一 script 的节点数量，生成唯一 node_id（script_id_N）
	dagBytes, _ := s.workflowDagDefinitionFile(ctx, findWorkflow)
	suffix := countDagNodesByScriptID(string(dagBytes), script.ScriptID) + 1
	node["node_id"] = fmt.Sprintf("%s_%d", script.ScriptID, suffix)

	return node, nil
}

// countDagNodesByScriptID 统计 dag_definition.nodes 中 script_id 等于给定值的节点数量。
func countDagNodesByScriptID(dagDefinition string, scriptID string) int {
	if strings.TrimSpace(dagDefinition) == "" {
		return 0
	}

	var dag map[string]any
	if err := json.Unmarshal([]byte(dagDefinition), &dag); err != nil {
		return 0
	}

	nodesRaw, ok := dag["nodes"].([]any)
	if !ok {
		return 0
	}

	count := 0
	for _, nodeAny := range nodesRaw {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		if sid, _ := node["script_id"].(string); sid == scriptID {
			count++
		}
	}
	return count
}

// func (s *workflowService) GetScriptMainFileByScriptID(ctx context.Context, scriptID string) (string, string, error) {
// 	script, err := s.workflowRepo.GetScriptByScriptID(ctx, scriptID)
// 	if err != nil {
// 		return "", "", err
// 	}
// 	if script == nil {
// 		return "", "", nil
// 	}

// 	// return utils.GetScriptFile(script.ScriptType, scriptID)
// 	project, err := s.projectRepo.GetProjectByID(ctx, script.ProjectID)
// 	if err != nil {
// 		return "", "", err
// 	}
// 	if project == nil {
// 		return "", "", nil
// 	}
// 	return utils.GetScriptFile(s.cfg.Storage.BaseDir, project.ProjectID, script.ScriptType, script.ScriptID)
// }

func (s *workflowService) GetScriptContainerSnapshotByScriptID(ctx context.Context, scriptID int64) (*types.ScriptContainerSnapshot, error) {
	return s.workflowRepo.GetScriptContainerSnapshotByScriptID(ctx, scriptID)
}

func (s *workflowService) GenerateWorkflowJSONByWorkflowID(ctx context.Context, workflowID int64, storageBaseDir string) (*types.WorkflowJSONExportResponse, error) {
	if strings.TrimSpace(storageBaseDir) == "" {
		return nil, os.ErrInvalid
	}

	workflow, err := s.workflowRepo.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		return nil, err
	}

	workflowMap, err := structToMap(workflow)
	if err != nil {
		return nil, err
	}
	omitExportFields(workflowMap, exportOmitWorkflowScriptFields)

	// dag_definition 不再是数据库字段，导出时从工作流目录的 dag_definition.json 读取。
	dagBytes, err := s.workflowDagDefinitionFile(ctx, workflow)
	if err != nil {
		return nil, err
	}
	var dagDefinition map[string]any
	if len(dagBytes) > 0 {
		if !json.Valid(dagBytes) {
			return nil, interfaces.ErrInvalidDagDefinitionJSON
		}
		if err := json.Unmarshal(dagBytes, &dagDefinition); err != nil {
			return nil, err
		}
		workflowMap["dag_definition"] = dagDefinition
	}

	nodeItems, _ := dagDefinition["nodes"].([]any)
	scriptIDs := make([]string, 0, len(nodeItems))
	seenScriptIDs := make(map[string]struct{})
	for _, nodeAny := range nodeItems {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		scriptID, _ := node["script_id"].(string)
		if scriptID == "" {
			continue
		}
		if _, exists := seenScriptIDs[scriptID]; exists {
			continue
		}
		seenScriptIDs[scriptID] = struct{}{}
		scriptIDs = append(scriptIDs, scriptID)
	}

	scripts := make([]map[string]any, 0, len(scriptIDs))
	containerAssets := types.NewContainerTemplateBundle()
	for _, scriptID := range scriptIDs {
		script, scriptErr := s.workflowRepo.GetScriptByScriptID(ctx, workflow.ProjectID, scriptID)
		if scriptErr != nil {
			// if stderrs.Is(scriptErr, gorm.ErrRecordNotFound) {
			// 	continue
			// }
			return nil, errors.NewInternalServerError(fmt.Sprintf("failed to get script by script_id: %s and project_id: %d", scriptID, workflow.ProjectID)).WithDetails(scriptErr.Error())
		}

		scriptMap, scriptMapErr := structToMap(script)
		if scriptMapErr != nil {
			return nil, scriptMapErr
		}
		omitExportFields(scriptMap, exportOmitWorkflowScriptFields)

		// 脚本只保存 container_template_id（绑定行主键），容器资产由绑定行反查；同名资产按主键去重。
		assets, assetErr := exportcodec.ExportContainerAssets(ctx, s.containerRepo, script.ContainerTemplateID)
		if assetErr != nil {
			return nil, assetErr
		}
		exportcodec.Merge(containerAssets, assets)

		scripts = append(scripts, scriptMap)
	}

	exportPayload := &types.WorkflowJSONExportResponse{
		WorkflowID:                   workflow.WorkflowID,
		Workflow:                     workflowMap,
		Scripts:                      scripts,
		ContainerTemplateSpecs:       containerAssets.ContainerTemplateSpecs,
		ContainerTemplateDefinitions: containerAssets.ContainerTemplateDefinitions,
	}

	exportDir := filepath.Join(storageBaseDir, "pipeline", "tools", workflow.WorkflowID)
	if err := os.MkdirAll(exportDir, 0o755); err != nil {
		return nil, err
	}

	// exportPath := filepath.Join(exportDir, "workflow.json")
	// exportBytes, err := json.MarshalIndent(exportPayload, "", "  ")
	// if err != nil {
	// 	return nil, err
	// }
	// if err := os.WriteFile(exportPath, exportBytes, 0o644); err != nil {
	// 	return nil, err
	// }

	// exportPayload.Path = exportPath
	return exportPayload, nil
}

func (s *workflowService) GenerateScriptJSONByScriptID(ctx context.Context, scriptID int64) (*types.ScriptJSONExportResponse, error) {
	script, err := s.workflowRepo.GetScriptByID(ctx, scriptID)
	if err != nil {
		return nil, err
	}

	scriptMap, err := structToMap(script)
	if err != nil {
		return nil, err
	}
	omitExportFields(scriptMap, exportOmitWorkflowScriptFields)

	containerAssets, err := exportcodec.ExportContainerAssets(ctx, s.containerRepo, script.ContainerTemplateID)
	if err != nil {
		return nil, err
	}

	payload := &types.ScriptJSONExportResponse{
		ScriptID:                     script.ScriptID,
		Script:                       scriptMap,
		ContainerTemplateSpecs:       containerAssets.ContainerTemplateSpecs,
		ContainerTemplateDefinitions: containerAssets.ContainerTemplateDefinitions,
	}
	return payload, nil
}

func (s *workflowService) CreateWorkflow(ctx context.Context, workflow *types.Workflow) error {
	return s.workflowRepo.CreateWorkflow(ctx, workflow)
}

func (s *workflowService) UpdateWorkflow(ctx context.Context, workflow *types.Workflow) error {
	return s.workflowRepo.UpdateWorkflow(ctx, workflow)
}

// UpdateWorkflowDagDefinition 仅更新 workflow 的 dag_definition。
// dag_definition 不再是数据库字段，这里把它格式化后写入工作流目录的 dag_definition.json
// （内容为空时不落盘，保留磁盘上已有 DAG，避免画布局部保存把定义清空）。
func (s *workflowService) UpdateWorkflowDagDefinition(ctx context.Context, workflowID int64, dagDefinition string) error {
	if workflowID <= 0 {
		return fmt.Errorf("invalid workflow id: %d", workflowID)
	}
	workflow, err := s.workflowRepo.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		return err
	}
	if workflow == nil {
		return fmt.Errorf("workflow not found: %d", workflowID)
	}
	return utils.WriteWorkflowDagDefinition(s.cfg.Storage.BaseDir, workflow.ProjectID, workflow.WorkflowID, dagDefinition)
}

func (s *workflowService) DeleteWorkflow(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("invalid workflow id: %d", id)
	}

	workflow, err := s.workflowRepo.GetWorkflowByID(ctx, id)
	if err != nil {
		return err
	}

	analyses, err := s.analysisRepo.ListAnalysisByWorkflowID(ctx, workflow.ID)
	if err != nil {
		return fmt.Errorf("failed to check existing analyses: %w", err)
	}
	if len(analyses) > 0 {
		return fmt.Errorf("cannot delete workflow: %d associated analysis record(s) exist, delete them first", len(analyses))
	}

	return s.workflowRepo.DeleteWorkflowByID(ctx, id)
}

func (s *workflowService) CreateScript(ctx context.Context, script *types.Script) error {
	return s.workflowRepo.CreateScript(ctx, script)
}

func (s *workflowService) UpdateScript(ctx context.Context, script *types.Script) error {
	return s.workflowRepo.UpdateScript(ctx, script)
}

func (s *workflowService) DeleteScript(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("invalid script id: %d", id)
	}

	script, err := s.workflowRepo.GetScriptByID(ctx, id)
	if err != nil {
		return err
	}

	// 1. Check: no AnalysisNodes reference this script
	nodes, err := s.analysisRepo.ListAnalysisNodesByProjectIDAndScriptID(ctx, script.ProjectID, script.ID)
	if err != nil {
		return fmt.Errorf("failed to check existing analysis nodes: %w", err)
	}
	if len(nodes) > 0 {
		return fmt.Errorf("cannot delete script: %d associated analysis node(s) exist, delete them first", len(nodes))
	}

	// 2. Check: script is not referenced in any Workflow's DagDefinition
	workflows, err := s.workflowRepo.ListWorkflowsByProjectID(ctx, script.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to list workflows for project: %w", err)
	}
	for _, wf := range workflows {
		dagBytes, dagErr := s.workflowDagDefinitionFile(ctx, wf)
		if dagErr != nil || len(dagBytes) == 0 {
			continue
		}
		var dag map[string]any
		if err := json.Unmarshal(dagBytes, &dag); err != nil {
			continue
		}
		nodesAny, _ := dag["nodes"].([]any)
		for _, n := range nodesAny {
			node, ok := n.(map[string]any)
			if !ok {
				continue
			}
			nodeScriptID := fmt.Sprintf("%v", node["script_id"])
			if nodeScriptID == script.ScriptID {
				return fmt.Errorf("cannot delete script: it is referenced in workflow \"%s\" (id=%d), remove it from the dag_definition first", wf.Name, wf.ID)
			}
		}
	}

	// 3. Delete the script's file directory on disk
	project, err := s.projectRepo.GetProjectByID(ctx, script.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}
	scriptDir := utils.GetScriptFileDir(s.cfg.Storage.BaseDir, project.ID, script.ScriptID)
	projectDataPrefix := filepath.Join(s.cfg.Storage.BaseDir, "data", strconv.FormatInt(project.ID, 10))
	if strings.HasPrefix(scriptDir, projectDataPrefix) {
		if err := os.RemoveAll(scriptDir); err != nil {
			return fmt.Errorf("failed to remove script directory %s: %w", scriptDir, err)
		}
	}

	return s.workflowRepo.DeleteScriptByID(ctx, id)
}

func (s *workflowService) GetScriptFormJSONByID(ctx context.Context, scriptID int64) ([]any, map[string]any, error) {
	script, err := s.workflowRepo.GetScriptByID(ctx, scriptID)
	if err != nil {
		return nil, nil, err
	}
	return s.GetScriptFormJSONByScript(ctx, script)
}

// GetScriptFormJSONByScript 与 GetScriptFormJSONByID 同实现，只是接收已加载的脚本对象，
// 避免调用方手上已有 *types.Script 时再按 ID 查一次库。
func (s *workflowService) GetScriptFormJSONByScript(ctx context.Context, script *types.Script) ([]any, map[string]any, error) {
	if script == nil || script.ID <= 0 {
		return nil, nil, fmt.Errorf("script is required")
	}

	formJSONWrap := make([]interface{}, 0)

	// io_schema 不再是 script 的数据库字段，统一从脚本目录的 io_schema.json 读取。
	ioSchema, err := utils.ReadScriptIOSchema(s.cfg.Storage.BaseDir, script.ProjectID, script.ScriptID)
	if err != nil {
		return nil, nil, err
	}
	if inputs, ok := ioSchema["inputs"].([]interface{}); ok {
		formJSONWrap = append(formJSONWrap, inputs...)
	}
	// if params, ok := ioSchema["params"].([]interface{}); ok {
	// 	formJSONWrap = append(formJSONWrap, params...)
	// }

	// if script.Content != "" {
	// 	content := make(map[string]interface{})
	// 	if err := json.Unmarshal([]byte(script.Content), &content); err != nil {
	// 		return nil, err
	// 	}
	// 	if contentFormJSON, ok := content["formJson"].([]interface{}); ok {
	// 		formJSONWrap = append(formJSONWrap, contentFormJSON...)
	// 	}
	// }
	return formJSONWrap, ioSchema, nil
}

func (s *workflowService) GetFormJSONByWorkflowID(ctx context.Context, workflowID int64) ([]any, error) {
	findWorkflow, err := s.workflowRepo.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		return nil, err
	}

	formJSONWrap := make([]any, 0)
	dagBytes, err := s.workflowDagDefinitionFile(ctx, findWorkflow)
	if err != nil || len(dagBytes) == 0 {
		return formJSONWrap, err
	}

	var dagDefinition map[string]any
	if err := json.Unmarshal(dagBytes, &dagDefinition); err != nil {
		return formJSONWrap, nil
	}

	// 工作流级 inputs 统一声明在 dag_definition.inputs 中（不再有独立的 io_schema.json）。
	// 它们是运行工作流时的外部参数：先并入表单；脚本自身 inputs 中同名的列
	// （含工作流表单项声明的 columns）由工作流级声明接管，不再重复出表单。
	workflowInputs, workflowOwnedNames := workflowFormInputs(dagDefinition)
	formJSONWrap = append(formJSONWrap, workflowInputs...)

	nodesRaw, ok := dagDefinition["nodes"].([]any)
	if !ok {
		return formJSONWrap, nil
	}

	nodesMap := make(map[string]map[string]any)
	inputScriptIDs := make(map[string]struct{})
	nodeIncomingHandles := make(map[string]map[string]struct{})
	nodeIDsByModuleID := make(map[string][]string)

	edgesRaw, _ := dagDefinition["edges"].([]any)
	for _, edgeAny := range edgesRaw {
		edge, ok := edgeAny.(map[string]any)
		if !ok {
			continue
		}
		targetNodeID, _ := edge["target"].(string)
		targetHandle, _ := edge["targetHandle"].(string)
		if targetNodeID == "" || targetHandle == "" {
			continue
		}
		if _, exists := nodeIncomingHandles[targetNodeID]; !exists {
			nodeIncomingHandles[targetNodeID] = make(map[string]struct{})
		}
		nodeIncomingHandles[targetNodeID][targetHandle] = struct{}{}
	}

	moduleIDs := make([]string, 0)
	for _, nodeAny := range nodesRaw {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		moduleID, _ := node["script_id"].(string)
		if moduleID == "" {
			continue
		}
		nodeID, _ := node["node_id"].(string)

		nodesMap[moduleID] = node
		moduleIDs = append(moduleIDs, moduleID)
		if nodeID != "" {
			nodeIDsByModuleID[moduleID] = append(nodeIDsByModuleID[moduleID], nodeID)
		}
	}

	if len(moduleIDs) == 0 {
		return formJSONWrap, nil
	}

	scripts, err := s.workflowRepo.FindScriptsByScriptIDs(ctx, findWorkflow.ProjectID, moduleIDs)
	if err != nil {
		return nil, err
	}

	// io_schema 以脚本目录下的 io_schema.json 为准，直接使用项目主键。
	for _, script := range scripts {
		scriptID := script.ScriptID
		ioSchema, _ := utils.ReadScriptIOSchema(s.cfg.Storage.BaseDir, findWorkflow.ProjectID, script.ScriptID)

		inputNames := getInputNames(ioSchema)
		nodeIDs := nodeIDsByModuleID[scriptID]
		missingInputNames := make(map[string]struct{})
		for _, nodeID := range nodeIDs {
			incomingHandles := nodeIncomingHandles[nodeID]
			for inputName := range inputNames {
				if _, ok := incomingHandles[inputName]; !ok {
					missingInputNames[inputName] = struct{}{}
				}
			}
		}
		if len(missingInputNames) > 0 {
			inputScriptIDs[scriptID] = struct{}{}
		}

		if _, isInputScript := inputScriptIDs[scriptID]; isInputScript && len(ioSchema) > 0 {
			merged := make(map[string]any, len(ioSchema)+4)
			for k, v := range ioSchema {
				merged[k] = v
			}
			if node, exists := nodesMap[scriptID]; exists {
				for k, v := range node {
					merged[k] = v
				}
			}
			buildInputScriptFormJSON(merged, &formJSONWrap, missingInputNames, workflowOwnedNames)
		}

		// if script.Content != "" {
		// 	var content map[string]any
		// 	if err := json.Unmarshal([]byte(script.Content), &content); err == nil {
		// 		if contentFormJSON, ok := content["formJson"].([]any); ok {
		// 			formJSONWrap = append(formJSONWrap, contentFormJSON...)
		// 		}
		// 	}
		// }
	}

	return formJSONWrap, nil
}

func getInputNames(ioSchema map[string]any) map[string]struct{} {
	result := make(map[string]struct{})
	inputs, ok := ioSchema["inputs"].([]any)
	if !ok {
		return result
	}

	for _, itemAny := range inputs {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		if name == "" {
			continue
		}
		result[name] = struct{}{}
	}

	return result
}

func structToMap(value any) (map[string]any, error) {
	content, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}

	result := make(map[string]any)
	if err := json.Unmarshal(content, &result); err != nil {
		return nil, err
	}

	return result, nil
}

// exportOmitFields 是导出 JSON（script.json / workflow.json）时需要剔除的字段。
// updated_at 由数据库自动维护，每次保存都会变化，保留它会产生无意义的 git diff；
// 后续如需剔除其他字段，直接追加到该列表即可。
//
// 注意：该列表同时作用于容器资产（运行配置 / 绑定行）。这些资产的 id 是
// 实体之间的引用键（绑定行主键被脚本 container_template_id 引用，spec_id 反过来
// 引用运行配置），安装侧按主键 upsert 才能保持引用链，因此不能把 id 放进来。
var exportOmitFields = []string{"updated_at"}

// exportOmitWorkflowScriptFields 是导出 workflow / script 对象时需要剔除的字段。
// 相比 exportOmitFields 多剔除 id / project_id / store_id / created_at：
// 这四项是数据库内部的定位与审计信息（主键、归属、创建时间），每个环境各自生成，
// 对导入方没有意义，导出后只会在不同环境间产生无意义的差异。
// 顶层 workflow_id / script_id（字符串业务主键）才是导入方的标识，保留。
// 容器资产不走这个列表，否则会断开 id 引用链。
var exportOmitWorkflowScriptFields = append(append([]string{}, exportOmitFields...),
	"id", "project_id", "store_id", "created_at")

// omitExportFields 从导出 JSON 的顶层 map 中剔除指定字段（keys 为 nil 时不做任何处理）。
func omitExportFields(m map[string]any, keys []string) {
	for _, k := range keys {
		delete(m, k)
	}
}

// filterInputs 按需保留表单条目：
//   - inputNames 非 nil 时只保留 name 命中它的项（edges 未连接、需要用户填写的输入）；
//   - skipNames 中的 name 一律丢弃（已由工作流级 dag_definition.inputs 声明接管）。
func filterInputs(items []any, inputNames, skipNames map[string]struct{}) []any {
	filtered := make([]any, 0, len(items))
	for _, itemAny := range items {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		if name == "" {
			continue
		}
		if _, skip := skipNames[name]; skip {
			continue
		}
		if inputNames != nil {
			if _, exists := inputNames[name]; !exists {
				continue
			}
		}
		filtered = append(filtered, itemAny)
	}

	return filtered
}

// buildInputScriptFormJSON 追加一个「输入脚本」（存在未连接 input 的节点）的表单字段。
//
// 表单字段统一取自脚本 io_schema 的 inputs（params 已废弃不再导出）：
//   - 只保留 edges 未连接的 inputs（inputNames）；
//   - 工作流级 dag_definition.inputs 已声明的 name / columns 不再重复出表单（skipNames）；
//   - scatter.mode=each 时剔除 scatter.names（散列维度由工作流级 inputs 提供）。
func buildInputScriptFormJSON(scriptIOSchema map[string]any, formJSONWrap *[]any, inputNames, skipNames map[string]struct{}) {
	inputs, _ := scriptIOSchema["inputs"].([]any)
	if scatter, ok := scriptIOSchema["scatter"].(map[string]any); ok {
		if mode, _ := scatter["mode"].(string); mode == "each" {
			inputs = excludeInputNames(inputs, scatter["names"])
		}
	}
	*formJSONWrap = append(*formJSONWrap, filterInputs(inputs, inputNames, skipNames)...)
}

// workflowFormInputs 取出 dag_definition.inputs 声明的工作流级表单项，
// 并收集这些表单项接管的名字（自身的 name 与 columns 列表）。
// 脚本 io_schema.inputs 中同名的条目不再重复出表单，params 键统一由工作流级声明提供。
func workflowFormInputs(dagDefinition map[string]any) ([]any, map[string]struct{}) {
	rawInputs, _ := dagDefinition["inputs"].([]any)
	inputs := make([]any, 0, len(rawInputs))
	ownedNames := make(map[string]struct{})
	for _, itemAny := range rawInputs {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		if strings.TrimSpace(name) == "" {
			continue
		}
		inputs = append(inputs, itemAny)
		ownedNames[name] = struct{}{}
		if columns, ok := item["columns"].([]any); ok {
			for _, column := range columns {
				if columnName := strings.TrimSpace(fmt.Sprintf("%v", column)); columnName != "" {
					ownedNames[columnName] = struct{}{}
				}
			}
		}
	}
	return inputs, ownedNames
}

// excludeInputNames 过滤掉 name 命中 names（即 scatter.names）的 input 项。
// names 为空或类型不符时原样返回。
func excludeInputNames(items []any, names any) []any {
	namesList, ok := names.([]any)
	if !ok || len(namesList) == 0 {
		return items
	}

	excluded := make(map[string]struct{}, len(namesList))
	for _, n := range namesList {
		excluded[fmt.Sprintf("%v", n)] = struct{}{}
	}

	filtered := make([]any, 0, len(items))
	for _, itemAny := range items {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		if _, hit := excluded[fmt.Sprintf("%v", item["name"])]; hit {
			continue
		}
		filtered = append(filtered, itemAny)
	}

	return filtered
}

func buildScriptVisItem(baseDir string, projectID int64, script *types.Script) map[string]any {
	node := map[string]any{
		"name":         script.Name,
		"id":           script.ScriptID,
		"script_id":    script.ScriptID,
		"node_id":      script.ScriptID + "_1",
		"script_db_id": fmt.Sprintf("%d", script.ID),
		"inputs":       map[string]any{},
		"outputs":      map[string]any{},
	}

	// io_schema 以脚本目录下的 io_schema.json 为准，读取/解析失败时退化为空节点。
	ioSchema, err := utils.ReadScriptIOSchema(baseDir, projectID, script.ScriptID)
	if err != nil || len(ioSchema) == 0 {
		return node
	}

	node["inputs"] = utils.FormatIOSchemaItems(ioSchema["inputs"])
	node["outputs"] = utils.FormatIOSchemaItems(ioSchema["outputs"])

	if scatter, ok := ioSchema["scatter"]; ok {
		node["scatter"] = scatter
	}
	if gather, ok := ioSchema["gather"]; ok {
		node["gather"] = gather
	}
	if ui, ok := ioSchema["ui"].(map[string]any); ok {
		if color, exists := ui["color"]; exists {
			node["color"] = color
		}
		if icon, exists := ui["icon"]; exists {
			node["icon"] = icon
		}
	}

	return node
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
