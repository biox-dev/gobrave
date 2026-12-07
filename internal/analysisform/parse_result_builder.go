package analysisform

import (
	"context"
	stderrs "errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// BuildParseAnalysisResult 把 request_param 依据表单定义解析成结构化配方。
//
// nodeName 是本次分析 / 节点的名称（nextflow.analysis_name、analysis_nodes.node_name），
// 直接写入结果的 analysis_name；结果中的 analysis_name 只来自该参数，不再从
// request_param 读取（request_param 只承载分析参数）。
func BuildParseAnalysisResult(
	ctx context.Context,
	dataService interfaces.DataService,
	requestParam map[string]interface{},
	formJSONWrap []interface{},
	nodeName string,
) (map[string]interface{}, error) {
	queryNameDict := getQueryDBField(formJSONWrap)
	queryNames := make([]string, 0, len(queryNameDict))
	for _, item := range formJSONWrap {
		formItem, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := formItem["name"].(string)
		if name == "" {
			continue
		}
		if _, ok := queryNameDict[name]; ok {
			queryNames = append(queryNames, name)
		}
	}

	analysisDict, err := buildAnalysisDictFromDB(ctx, dataService, requestParam, queryNames, queryNameDict)
	if err != nil {
		return nil, err
	}

	groupsName := make(map[string]interface{})
	reGroupsName := make(map[string]interface{})
	colors := make(map[string]interface{})
	// groupKeys 是脚本实际遍历的 inputs：普通表单项就是自身的 name，
	// 而 DatasetSelect 是「一个表单项展开成多列」（name=reads，columns=["reads1","reads2"]），
	// 因此要按列展开，groups / groups_name / colors 才与脚本读取的键一致。
	groupKeys := make([]string, 0, len(queryNames))
	for _, key := range queryNames {
		value, exists := requestParam[key]
		formItem := queryNameDict[key]
		if anyToString(formItem["type"]) == DatasetSelect {
			if !exists {
				continue
			}
			for _, column := range datasetSelectColumns(formItem, value) {
				groupKeys = append(groupKeys, column)
				groupsName[column] = "-"
				reGroupsName[column] = "-"
				colors[column] = "-"
			}
			continue
		}
		if !exists {
			continue
		}
		groupKeys = append(groupKeys, key)
		groupsName[key] = getGroupName(value)
		reGroupsName[key] = getReGroupName(value)
		colors[key] = getColor(value)
	}

	formNames := make(map[string]struct{})
	for _, item := range formJSONWrap {
		formItem, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if itemType, _ := formItem["type"].(string); itemType == "Divider" {
			continue
		}
		name, _ := formItem["name"].(string)
		if name == "" {
			continue
		}
		formNames[name] = struct{}{}
	}

	extraDict := make(map[string]interface{})
	for key, value := range requestParam {
		if _, ok := formNames[key]; ok {
			extraDict[key] = value
			continue
		}
		if strings.HasPrefix(key, "__") {
			extraDict[key] = value
		}
	}

	result := make(map[string]interface{}, len(extraDict)+len(analysisDict)+6)
	for k, v := range extraDict {
		result[k] = v
	}
	for k, v := range analysisDict {
		result[k] = v
	}
	result["analysis_name"] = strings.TrimSpace(nodeName)
	result["colors"] = colors
	result["groups_name"] = groupsName
	result["re_groups_name"] = reGroupsName
	result["groups"] = groupKeys
	result["pipeline_dir"] = strings.TrimSpace(os.Getenv("PIPELINE_DIR"))

	return result, nil
}

func buildAnalysisDictFromDB(
	ctx context.Context,
	dataService interfaces.DataService,
	requestParam map[string]interface{},
	queryNames []string,
	queryNameDict map[string]map[string]interface{},
) (map[string]interface{}, error) {
	result := make(map[string]interface{})

	for _, key := range queryNames {
		formItem := queryNameDict[key]

		// DatasetSelect：一个表单项（name=reads）用通配模式从所选数据集里挑出
		// 成对文件（reads1 / reads2 ...），按样本展开成数组，每行一个样本。
		// 它不依赖 input_type=file，因此在类型判断前先处理。
		if anyToString(formItem["type"]) == DatasetSelect {
			rawValue, exists := requestParam[key]
			if !exists {
				continue
			}
			resolved, err := resolveDatasetSelectValue(ctx, dataService, formItem, rawValue)
			if err != nil {
				return nil, fmt.Errorf("resolve dataset select %s failed: %w", key, err)
			}
			if resolved == nil {
				continue
			}
			result[key] = resolved
			continue
		}

		inputType := strings.TrimSpace(anyToString(formItem["input_type"]))
		if inputType == "assay" {
			rawValue, exists := requestParam[key]
			if !exists {
				continue
			}

			resolved, err := resolveAssayInputValue(ctx, dataService, formItem, rawValue)
			if err != nil {
				return nil, fmt.Errorf("resolve assay db fields for %s failed: %w", key, err)
			}
			if itemName, ok := formItem["item_name"].(string); ok && itemName != "" {
				result[key] = wrapResolvedItemsByItemName(itemName, resolved)
			} else {
				result[key] = resolved
			}
			continue
		}

		if inputType != "file" {
			continue
		}

		rawValue, exists := requestParam[key]
		if !exists {
			continue
		}

		formType := anyToString(formItem["type"])
		if formType == "NestSelectAssayV2" {
			resolved, err := resolveNestSelectAssayV2Value(ctx, dataService, formItem, rawValue)
			if err != nil {
				return nil, fmt.Errorf("resolve nest select db fields for %s failed: %w", key, err)
			}
			result[key] = resolved
			continue
		}

		// FileSelect：request_param 可以是单个对象（file），也可以是多选后的 id
		// 列表（file / files）或按文件排列的对象数组（io_schema 的 multiple: true）。
		// 统一解析成「每个文件一条」的文件记录：单文件仍输出对象，多文件输出数组，
		// 既有脚本按 params.<name>.path 的用法不受影响。
		if formType == FileSelect {
			resolved, err := resolveFileSelectValue(ctx, dataService, rawValue, toInterfaceSlice(formItem["columns"]))
			if err != nil {
				return nil, fmt.Errorf("resolve %s ids failed: %w", key, err)
			}
			if resolved == nil {
				continue
			}
			result[key] = resolved
			continue
		}

		ids, isSingle := extractIDs(rawValue)
		if len(ids) == 0 {
			continue
		}

		items, err := findCompatAnalysisResultByIDs(ctx, dataService, ids)
		if err != nil {
			return nil, fmt.Errorf("resolve %s ids failed: %w", key, err)
		}

		selectedGroupName := getGroupName(rawValue)
		reGroupName := getReGroupName(rawValue)
		extraByID := extractRequestExtrasByID(rawValue)

		if formType == "CollectedGroupSelectAssayButton" {
			analysisResult := copyAnyMap(items[0])
			columns := toInterfaceSlice(formItem["columns"])
			analysisResult["form_type"] = formType
			analysisResult["groups"] = columns

			requestMap, _ := rawValue.(map[string]interface{})
			selectedGroupMap, _ := selectedGroupName.(map[string]string)
			reGroupMap, _ := reGroupName.(map[string]interface{})

			for _, groupAny := range columns {
				groupName := anyToString(groupAny)
				if groupName == "" {
					continue
				}

				groupValue := requestMap[groupName]
				switch v := groupValue.(type) {
				case []interface{}:
					groupItems := make([]interface{}, 0, len(v))
					for _, col := range v {
						built := buildCollectedAnalysisResult(col, analysisResult)
						built["selcted_group_name"] = selectedGroupMap[groupName]
						built["re_groups_name"] = reGroupMap[groupName]
						groupItems = append(groupItems, built)
					}
					analysisResult[groupName] = groupItems
				default:
					analysisResult[groupName] = buildCollectedAnalysisResult(v, analysisResult)
				}
			}

			result[key] = analysisResult
			continue
		}

		if formType == "NestCollectedAssaySelect" {
			itemByID := make(map[string]map[string]interface{}, len(items))
			for _, item := range items {
				itemByID[anyToString(item["id"])] = item
			}

			requestList, _ := rawValue.([]interface{})
			mergedList := make([]interface{}, 0, len(requestList))
			for _, one := range requestList {
				requestOne, ok := one.(map[string]interface{})
				if !ok {
					continue
				}
				merged := copyAnyMap(requestOne)
				fileID := anyToString(requestOne["file"])
				if dbItem, ok := itemByID[fileID]; ok {
					for dk, dv := range dbItem {
						merged[dk] = dv
					}
				}
				mergedList = append(mergedList, merged)
			}
			result[key] = mergedList
			continue
		}

		if isSingle {
			one := copyAnyMap(items[0])
			mergeMissingMapFields(one, extraByID[anyToString(one["id"])])
			one["form_type"] = formType
			one["selcted_group_name"] = selectedGroupName
			one["re_groups_name"] = reGroupName
			result[key] = one
			continue
		}

		list := make([]interface{}, 0, len(items))
		itemByID := make(map[string]map[string]interface{}, len(items))
		for _, item := range items {
			itemByID[anyToString(item["id"])] = item
		}
		if rawList, ok := rawValue.([]interface{}); ok {
			list = make([]interface{}, 0, len(rawList))
			for _, one := range rawList {
				id, extras := extractOneIDAndExtras(one)
				if id == "" {
					continue
				}
				item, ok := itemByID[id]
				if !ok {
					continue
				}
				e := copyAnyMap(item)
				mergeMissingMapFields(e, extras)
				e["form_type"] = formType
				e["selcted_group_name"] = selectedGroupName
				e["re_groups_name"] = reGroupName
				list = append(list, e)
			}
		} else {
			list = make([]interface{}, 0, len(ids))
			for _, id := range ids {
				item, ok := itemByID[anyToString(id)]
				if !ok {
					continue
				}
				e := copyAnyMap(item)
				mergeMissingMapFields(e, extraByID[anyToString(id)])
				e["form_type"] = formType
				e["selcted_group_name"] = selectedGroupName
				e["re_groups_name"] = reGroupName
				list = append(list, e)
			}
		}
		result[key] = list
	}

	return result, nil
}

// resolveFileSelectValue 把 FileSelect 的 request_param 值解析成「每个文件一条」
// 的 params 记录：以 go_file 记录为底，再覆盖请求对象里的键（列别名 / sheet /
// node_name / append 子字段）。
//
// 支持的值形态（见 brave-ui FileSelect 的 multiple 开关）：
//   - 单选对象：{"file": "1", ...}
//   - 多选对象：{"file": ["1","2"], ...} 或 {"files": ["1","2"], ...}
//   - 对象数组：[{"file": "1", ...}, {"file": "2", ...}]
//
// 单文件返回对象、多文件返回数组，保证既有脚本按 params.<name>.path 的访问方式
// 不受影响。
func resolveFileSelectValue(
	ctx context.Context,
	dataService interfaces.DataService,
	rawValue interface{},
	groups []interface{},
) (interface{}, error) {
	rows := fileSelectRequestRows(rawValue)
	entries := make([]map[string]interface{}, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))

	for _, row := range rows {
		id := extractPrimaryID(row)
		if id == "" {
			continue
		}
		// 多选列表里同一个 id 重复出现时只保留第一次（与 findCompatAnalysisResultByIDs 一致）。
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}

		file, err := findFileByID(ctx, dataService, id)
		if err != nil {
			return nil, err
		}
		if file == nil {
			return nil, fmt.Errorf("data inconsistency: file id %s not found", id)
		}

		merged := buildCompatAnalysisResultItem(file)
		for rk, rv := range row {
			merged[rk] = rv
		}
		merged["form_type"] = FileSelect
		merged["groups"] = groups
		entries = append(entries, merged)
	}

	switch len(entries) {
	case 0:
		return nil, nil
	case 1:
		return entries[0], nil
	}

	list := make([]interface{}, 0, len(entries))
	for _, entry := range entries {
		list = append(list, entry)
	}
	return list, nil
}

// fileSelectRequestRows 把 FileSelect 的原始值归一化成「每个文件一行」的请求对象。
// 多选对象里 file/files 以外的键（列别名 / sheet / node_name / append）会复制到
// 每一行，让每个文件的记录都带上同样的附加参数。
func fileSelectRequestRows(rawValue interface{}) []map[string]interface{} {
	switch v := rawValue.(type) {
	case map[string]interface{}:
		if fileIDS, ok := v["files"]; ok {
			if rows := expandFileSelectRows(v, fileIDS); len(rows) > 0 {
				return rows
			}
		}
		if fileID, ok := v["file"]; ok {
			switch fileID.(type) {
			case []interface{}, []string:
				if rows := expandFileSelectRows(v, fileID); len(rows) > 0 {
					return rows
				}
			}
		}
		return []map[string]interface{}{v}
	case []interface{}:
		rows := make([]map[string]interface{}, 0, len(v))
		for _, one := range v {
			rows = append(rows, fileSelectRequestRows(one)...)
		}
		return rows
	default:
		id := strings.TrimSpace(anyToString(rawValue))
		if id == "" {
			return nil
		}
		return []map[string]interface{}{{"file": id}}
	}
}

// expandFileSelectRows 按 id 列表把同一份请求对象复制成多行，每行指向自己的文件。
func expandFileSelectRows(base map[string]interface{}, fileIDS interface{}) []map[string]interface{} {
	ids := extractIDList(fileIDS)
	rows := make([]map[string]interface{}, 0, len(ids))
	for _, id := range ids {
		row := copyAnyMap(base)
		delete(row, "files")
		row["file"] = id
		rows = append(rows, row)
	}
	return rows
}

func findCompatAnalysisResultByIDs(ctx context.Context, dataService interfaces.DataService, ids []string) ([]map[string]interface{}, error) {
	result := make([]map[string]interface{}, 0, len(ids))
	seen := make(map[string]struct{})

	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}

		file, err := findFileByID(ctx, dataService, id)
		if err != nil {
			return nil, err
		}
		if file == nil {
			return nil, fmt.Errorf("data inconsistency: file id %s not found", id)
		}

		result = append(result, buildCompatAnalysisResultItem(file))
	}

	if len(result) != len(seen) {
		return nil, fmt.Errorf("data inconsistency: expected %d files, got %d", len(seen), len(result))
	}

	return result, nil
}

func findFileByID(ctx context.Context, dataService interfaces.DataService, rawID string) (*types.File, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil {
		return nil, nil
	}
	file, err := dataService.GetFileByID(ctx, n)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return file, nil
}

func buildCompatAnalysisResultItem(file *types.File) map[string]interface{} {
	id := strconv.FormatInt(file.ID, 10)
	return map[string]interface{}{
		"id":                 id,
		"analysis_result_id": id,
		"assay_id":           "",
		"file_name":          file.FileName,
		"component_id":       "",
		"file_type":          file.Format,
		"path":               file.Path,
		"format":             file.Format,
		"size":               file.Size,
		"md5":                file.MD5,
		"storage":            file.Storage,
		"description":        file.Description,
	}
}

// datasetSelectColumns 返回 DatasetSelect 需要解析的列（reads1 / reads2 ...）。
// 优先使用 io_schema 声明的 columns（顺序即 form 渲染顺序）；未声明时退回
// request_param 里的模式键，保证旧数据也能解析。
func datasetSelectColumns(formItem map[string]interface{}, rawValue interface{}) []string {
	columns := make([]string, 0, 8)
	seen := make(map[string]struct{})
	for _, column := range toInterfaceSlice(formItem["columns"]) {
		name := strings.TrimSpace(anyToString(column))
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		columns = append(columns, name)
	}
	if len(columns) > 0 {
		return columns
	}

	raw, ok := rawValue.(map[string]interface{})
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(raw))
	for key, value := range raw {
		switch key {
		case "dataset", "dataset_id", "dataset_name":
			continue
		}
		if len(datasetColumnPatterns(value)) == 0 {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// datasetColumnPatterns 归一化一个列的通配模式：支持单个字符串或字符串数组。
func datasetColumnPatterns(value interface{}) []string {
	switch v := value.(type) {
	case string:
		if pattern := strings.TrimSpace(v); pattern != "" {
			return []string{pattern}
		}
	case []string:
		patterns := make([]string, 0, len(v))
		for _, item := range v {
			if pattern := strings.TrimSpace(item); pattern != "" {
				patterns = append(patterns, pattern)
			}
		}
		return patterns
	case []interface{}:
		patterns := make([]string, 0, len(v))
		for _, item := range v {
			if pattern := strings.TrimSpace(anyToString(item)); pattern != "" {
				patterns = append(patterns, pattern)
			}
		}
		return patterns
	}
	return nil
}

// resolveDatasetSelectValue 把 DatasetSelect 的值
// （{"dataset": "<id>", "reads1": "*_R1.fq.gz", "reads2": "*_R2.fq.gz"}）
// 解析成「每个样本一条」的数组：
//
//	reads: [{"reads1": {...}, "reads2": {...}}, ...]
//
// 每个模式捕获到的通配文本作为样本键，把同一键在各列命中的文件配成一行。
func resolveDatasetSelectValue(
	ctx context.Context,
	dataService interfaces.DataService,
	formItem map[string]interface{},
	rawValue interface{},
) (interface{}, error) {
	request, ok := rawValue.(map[string]interface{})
	if !ok {
		return nil, nil
	}

	datasetID := int64(0)
	for _, key := range []string{"dataset", "dataset_id"} {
		raw := strings.TrimSpace(anyToString(request[key]))
		if raw == "" {
			continue
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			continue
		}
		datasetID = parsed
		break
	}
	if datasetID <= 0 {
		return nil, nil
	}

	columns := datasetSelectColumns(formItem, rawValue)
	if len(columns) == 0 {
		return nil, nil
	}

	patterns := make(map[string][]string, len(columns))
	for _, column := range columns {
		patterns[column] = datasetColumnPatterns(request[column])
	}

	files, err := dataService.ListDatasetFiles(ctx, datasetID, nil)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(files))
	byName := make(map[string]*types.FileWithDatasetInfo, len(files))
	for _, file := range files {
		if file == nil || file.IsDir {
			continue
		}
		name := utils.FileMatchName(file.Path, file.FileName)
		if name == "" {
			continue
		}
		if _, exists := byName[name]; exists {
			continue
		}
		byName[name] = file
		names = append(names, name)
	}

	matched := utils.MatchDatasetPatterns(columns, patterns, names)
	rows := make([]interface{}, 0, len(matched))
	for _, row := range matched {
		entry := make(map[string]interface{}, len(row))
		for _, column := range columns {
			name, ok := row[column]
			if !ok {
				continue
			}
			entry[column] = buildCompatDatasetFileItem(byName[name])
		}
		if len(entry) == 0 {
			continue
		}
		rows = append(rows, entry)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, nil
}

// buildCompatDatasetFileItem 把数据集文件转换成与 FileSelect 相同的记录形态，
// 让脚本仍按 params.reads[i].reads1.path 访问。
func buildCompatDatasetFileItem(file *types.FileWithDatasetInfo) map[string]interface{} {
	if file == nil {
		return map[string]interface{}{}
	}
	id := strconv.FormatInt(file.ID, 10)
	return map[string]interface{}{
		"id":                 id,
		"analysis_result_id": id,
		"file":               id,
		"assay_id":           "",
		"file_name":          file.FileName,
		"component_id":       "",
		"file_type":          file.Format,
		"path":               file.Path,
		"format":             file.Format,
		"size":               file.Size,
		"md5":                file.MD5,
		"storage":            file.Storage,
		"description":        file.Description,
		"form_type":          FileSelect,
		"groups":             []interface{}{},
	}
}

// buildCollectedAnalysisResult 把 `CollectedGroupSelectAssayButton` 的一列名包成结果行。
// assay 名称不再回查数据库（loadAssaysByName 已删除），所以这里只输出列名本身。
func buildCollectedAnalysisResult(column interface{}, analysisResult map[string]interface{}) map[string]interface{} {
	columnName := anyToString(column)
	return map[string]interface{}{
		"id":                 analysisResult["id"],
		"assay_name":         columnName,
		"analysis_result_id": analysisResult["analysis_result_id"],
		"columns_name":       columnName,
	}
}

func toInterfaceSlice(v interface{}) []interface{} {
	if items, ok := v.([]interface{}); ok {
		return items
	}
	return []interface{}{}
}

func getQueryDBField(formJSONWrap []interface{}) map[string]map[string]interface{} {
	merged := mergeColumnsByName(formJSONWrap)
	result := make(map[string]map[string]interface{})
	for _, item := range merged {
		name, _ := item["name"].(string)
		if name == "" {
			continue
		}
		dbFlag := false
		if dbRaw, exists := item["db"]; exists {
			dbFlag, _ = dbRaw.(bool)
		}
		// DatasetSelect 一定来自数据库（所选数据集的文件），因此即使 io_schema
		// 没有显式 db:true 也按 DB 输入处理。
		if !dbFlag && anyToString(item["type"]) != DatasetSelect {
			continue
		}
		result[name] = item
	}
	return result
}

func mergeColumnsByName(formJSONWrap []interface{}) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(formJSONWrap))
	assayMap := make(map[string]map[string]interface{})
	columnsMap := make(map[string][][]interface{})

	for _, item := range formJSONWrap {
		formItem, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		copied := copyAnyMap(formItem)
		result = append(result, copied)
		name, _ := copied["name"].(string)
		itemType, _ := copied["type"].(string)

		switch itemType {
		case FileSelect:
			if name != "" {
				assayMap[name] = copied
			}
		case "CollectedColumnsSelect":
			if name == "" {
				continue
			}
			if cols, ok := copied["columns"].([]interface{}); ok {
				columnsMap[name] = append(columnsMap[name], cols)
			}
		}
	}

	for name, assay := range assayMap {
		current, _ := assay["columns"].([]interface{})
		merged := make([]interface{}, 0, len(current)+8)
		merged = append(merged, current...)
		for _, cols := range columnsMap[name] {
			merged = append(merged, cols...)
		}
		assay["columns"] = merged
	}

	return result
}

func getGroupName(value interface{}) interface{} {
	m, ok := value.(map[string]interface{})
	if !ok {
		return "-"
	}

	group, exists := m["group"]
	if !exists {
		return "-"
	}

	if groupDict, ok := group.(map[string]interface{}); ok {
		result := make(map[string]string)
		for k, v := range groupDict {
			items := toStringSlice(v)
			if len(items) == 0 {
				continue
			}
			result[k] = strings.Join(items, "-")
		}
		return result
	}

	items := toStringSlice(group)
	if len(items) == 0 {
		return "-"
	}
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items, "-")
}

func getReGroupName(value interface{}) interface{} {
	m, ok := value.(map[string]interface{})
	if !ok {
		return "-"
	}
	groupName, exists := m["group_name"]
	if !exists {
		return "-"
	}
	if groupMap, ok := groupName.(map[string]interface{}); ok {
		result := make(map[string]interface{})
		for k, v := range groupMap {
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				continue
			}
			result[k] = s
		}
		return result
	}
	return groupName
}

func getColor(value interface{}) interface{} {
	m, ok := value.(map[string]interface{})
	if !ok {
		return "-"
	}
	if color, ok := m["color"]; ok {
		return color
	}
	return "-"
}

func toStringSlice(value interface{}) []string {
	switch v := value.(type) {
	case []string:
		return v
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				continue
			}
			result = append(result, s)
		}
		return result
	default:
		return nil
	}
}

func copyAnyMap(in map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func extractIDs(value interface{}) ([]string, bool) {
	switch v := value.(type) {
	case map[string]interface{}:
		if fileID, ok := v["file"]; ok {
			// file 也可能是 id 数组（多选文件）。
			ids := extractIDList(fileID)
			if len(ids) == 0 {
				return nil, true
			}
			return ids, len(ids) == 1
		}
		// go-brave-ui/src/components/form-components/components/assay/group-select-assay-button.tsx
		// <Form.Item label={label} name={[name, "files"]} rules={rules}>
		if assay, ok := v["assay"]; ok {
			ids := extractIDList(assay)
			if len(ids) == 1 {
				return ids, true
			}
			return ids, false
		}
		if val, ok := v["value"]; ok {
			id := strings.TrimSpace(anyToString(val))
			if id == "" {
				return nil, true
			}
			return []string{id}, true
		}
		if fileIDS, ok := v["files"]; ok {
			// id := strings.TrimSpace(anyToString(fileID))
			// if id == "" {
			// 	return nil, true
			// }
			ids := extractIDList(fileIDS)
			return ids, false
		}
		return nil, false
	case []interface{}:
		ids := make([]string, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]interface{})
			if !ok {
				// 纯 id 数组（多选文件直接存 id 列表）。
				if id := strings.TrimSpace(anyToString(item)); id != "" {
					ids = append(ids, id)
				}
				continue
			}
			if fileID, ok := m["file"]; ok {
				id := strings.TrimSpace(anyToString(fileID))
				if id != "" {
					ids = append(ids, id)
				}
				continue
			}
			if assay, ok := m["assay"]; ok {
				ids = append(ids, extractIDList(assay)...)
				continue
			}
			if val, ok := m["value"]; ok {
				id := strings.TrimSpace(anyToString(val))
				if id != "" {
					ids = append(ids, id)
				}
			}
		}
		return ids, false
	default:
		id := strings.TrimSpace(anyToString(value))
		if id == "" {
			return nil, true
		}
		return []string{id}, true
	}
}

func extractRequestExtrasByID(value interface{}) map[string]map[string]interface{} {
	result := make(map[string]map[string]interface{})

	appendOne := func(raw map[string]interface{}) {
		if raw == nil {
			return
		}
		id := extractPrimaryID(raw)
		if id == "" {
			return
		}
		extras := copyAnyMap(raw)
		delete(extras, "file")
		delete(extras, "assay")
		delete(extras, "value")
		result[id] = extras
	}

	switch v := value.(type) {
	case map[string]interface{}:
		appendOne(v)
	case []interface{}:
		for _, one := range v {
			raw, ok := one.(map[string]interface{})
			if !ok {
				continue
			}
			appendOne(raw)
		}
	}

	return result
}

func extractPrimaryID(raw map[string]interface{}) string {
	id := strings.TrimSpace(anyToString(raw["file"]))
	if id != "" {
		return id
	}
	id = strings.TrimSpace(anyToString(raw["assay"]))
	if id != "" {
		return id
	}
	id = strings.TrimSpace(anyToString(raw["value"]))
	if id != "" {
		return id
	}
	return ""
}

func extractOneIDAndExtras(value interface{}) (string, map[string]interface{}) {
	raw, ok := value.(map[string]interface{})
	if !ok {
		id := strings.TrimSpace(anyToString(value))
		if id == "" {
			return "", nil
		}
		return id, nil
	}

	id := strings.TrimSpace(anyToString(raw["file"]))
	if id == "" {
		ids := extractIDList(raw["assay"])
		if len(ids) > 0 {
			id = strings.TrimSpace(ids[0])
		}
	}
	if id == "" {
		id = strings.TrimSpace(anyToString(raw["value"]))
	}
	if id == "" {
		return "", nil
	}

	extras := copyAnyMap(raw)
	delete(extras, "file")
	delete(extras, "assay")
	delete(extras, "value")
	return id, extras
}

func mergeMissingMapFields(dst map[string]interface{}, src map[string]interface{}) {
	if dst == nil || src == nil {
		return
	}
	for k, v := range src {
		if _, exists := dst[k]; exists {
			continue
		}
		dst[k] = v
	}
}

func extractIDList(value interface{}) []string {
	switch v := value.(type) {
	case []string:
		result := make([]string, 0, len(v))
		for _, item := range v {
			id := strings.TrimSpace(item)
			if id == "" {
				continue
			}
			result = append(result, id)
		}
		return result
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			id := strings.TrimSpace(anyToString(item))
			if id == "" {
				continue
			}
			result = append(result, id)
		}
		return result
	default:
		id := strings.TrimSpace(anyToString(v))
		if id == "" {
			return nil
		}
		return []string{id}
	}
}

func anyToString(v interface{}) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		if v == nil {
			return ""
		}
		return fmt.Sprint(v)
	}
}

func resolveNestSelectAssayV2Value(
	ctx context.Context,
	dataService interfaces.DataService,
	formItem map[string]interface{},
	rawValue interface{},
) (interface{}, error) {
	appendDBFields := getNestSelectAssayV2AppendDBFileFields(formItem)
	if len(appendDBFields) == 0 {
		return rawValue, nil
	}

	fileCache := make(map[string]map[string]interface{})
	convert := func(item interface{}) (interface{}, error) {
		row, ok := item.(map[string]interface{})
		if !ok {
			return item, nil
		}

		copied := copyAnyMap(row)
		for _, fieldName := range appendDBFields {
			resolvedField, err := resolveNestedDBFileValue(ctx, dataService, copied[fieldName], fileCache)
			if err != nil {
				return nil, err
			}
			copied[fieldName] = resolvedField
		}
		return copied, nil
	}

	switch value := rawValue.(type) {
	case []interface{}:
		result := make([]interface{}, 0, len(value))
		for _, one := range value {
			converted, err := convert(one)
			if err != nil {
				return nil, err
			}
			result = append(result, converted)
		}
		return result, nil
	default:
		return convert(value)
	}
}

func getNestSelectAssayV2AppendDBFileFields(formItem map[string]interface{}) []string {
	appendItems := toInterfaceSlice(formItem["append"])
	result := make([]string, 0, len(appendItems))

	for _, one := range appendItems {
		appendItem, ok := one.(map[string]interface{})
		if !ok {
			continue
		}
		if strings.TrimSpace(anyToString(appendItem["input_type"])) != "file" {
			continue
		}
		dbFlag, _ := appendItem["db"].(bool)
		if !dbFlag {
			continue
		}
		name := strings.TrimSpace(anyToString(appendItem["name"]))
		if name == "" {
			continue
		}
		result = append(result, name)
	}

	return result
}

func resolveNestedDBFileValue(
	ctx context.Context,
	dataService interfaces.DataService,
	value interface{},
	fileCache map[string]map[string]interface{},
) (interface{}, error) {
	switch v := value.(type) {
	case map[string]interface{}:
		copied := copyAnyMap(v)
		fileID := strings.TrimSpace(anyToString(copied["file"]))
		if fileID == "" {
			return copied, nil
		}
		fileObj, err := loadCompatFileObjectByID(ctx, dataService, fileID, fileCache)
		if err != nil {
			return nil, err
		}
		merged := copyAnyMap(fileObj)
		mergeMissingMapFields(merged, copied)
		return merged, nil
	default:
		fileID := strings.TrimSpace(anyToString(value))
		if fileID == "" {
			return value, nil
		}
		fileObj, err := loadCompatFileObjectByID(ctx, dataService, fileID, fileCache)
		if err != nil {
			return nil, err
		}
		merged := copyAnyMap(fileObj)
		merged["file"] = fileID
		return merged, nil
	}
}

func loadCompatFileObjectByID(
	ctx context.Context,
	dataService interfaces.DataService,
	fileID string,
	fileCache map[string]map[string]interface{},
) (map[string]interface{}, error) {
	if cached, ok := fileCache[fileID]; ok {
		return copyAnyMap(cached), nil
	}

	file, err := findFileByID(ctx, dataService, fileID)
	if err != nil {
		return nil, err
	}
	if file == nil {
		return nil, fmt.Errorf("data inconsistency: file id %s not found", fileID)
	}

	item := buildCompatAnalysisResultItem(file)
	fileCache[fileID] = item
	return copyAnyMap(item), nil
}

// resolveAssayInputValue turns the selected assay ids of an `input_type=assay`
// item into one row per assay: `{ID, sample_name, assay_type, platform, role}`
// plus one entry per file_key of that assay's files, valued by the file's path
// (falling back to its primary key id). Files are assay-private
// (go_file.assay_id), so each assay is resolved on its own; an assay without
// files contributes an empty map.
//
// The item's `resolver.accept_formats` (read via utils.AcceptFormats) is matched
// against the assay's own role (`go_assay.role`, the same field
// resolveFormAnalysisResult used to build the item's options), which
// ListFileByAssayIDAndRole applies in SQL. An empty accept_formats adds no role
// condition at all — every selected assay contributes its files — matching
// ListAssayByProjectID's "empty roles means no condition" convention.
func resolveAssayInputValue(
	ctx context.Context,
	dataService interfaces.DataService,
	formItem map[string]interface{},
	rawValue interface{},
) (interface{}, error) {
	assayIDs := extractAssayIDsFromValue(rawValue)
	if len(assayIDs) == 0 {
		return []interface{}{}, nil
	}

	selected := make(map[int64]struct{}, len(assayIDs))
	for _, id := range assayIDs {
		if idNum, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64); err == nil {
			selected[idNum] = struct{}{}
		}
	}
	if len(selected) == 0 {
		return []interface{}{}, nil
	}

	// accept_formats 决定保留哪些 assay role；空表示不按 role 过滤。
	acceptFormats := types.NormalizeRoles(utils.AcceptFormats(formItem))
	assayRoleToPath := make(map[int64]map[string]string)

	// Files are assay-private (go_file.assay_id), so every selected assay is
	// resolved on its own; an assay without files contributes an empty map. The
	// assay's role has to be in accept_formats, which the repository applies
	// together with the assay id (go_assay.role IN roles).
	for assayID := range selected {
		files, err := dataService.ListFileByAssayIDAndRole(ctx, assayID, acceptFormats)
		if err != nil {
			return nil, err
		}

		roleToPath := make(map[string]string, len(files))
		for _, file := range files {
			if file == nil {
				continue
			}

			role := strings.TrimSpace(file.FileKey)
			if role == "" {
				continue
			}
			if existing := strings.TrimSpace(roleToPath[role]); existing != "" {
				continue
			}

			path := strings.TrimSpace(file.Path)
			if path == "" {
				path = strconv.FormatInt(file.ID, 10)
			}
			roleToPath[role] = path
		}

		assayRoleToPath[assayID] = roleToPath
	}

	result := make([]interface{}, 0, len(assayIDs))
	// assayCache 以 assayID 为键缓存 Assay 记录，避免同一 assay 在最终输出
	// 循环里重复查询，并据此补齐 sample_name / assay_type / platform / role。
	assayCache := make(map[int64]*types.Assay)
	for _, assayID := range assayIDs {
		assayIDNum, err := strconv.ParseInt(strings.TrimSpace(assayID), 10, 64)
		if err != nil {
			continue
		}

		assay, err := resolveAssayByID(ctx, dataService, assayIDNum, assayCache)
		if err != nil {
			return nil, err
		}

		row := map[string]interface{}{
			"file":        assayID,
			"ID":          assayID,
			"sample_name": "",
			"assay_type":  "",
			"platform":    "",
			"role":        "",
		}
		if assay != nil {
			row["sample_name"] = strings.TrimSpace(assay.SampleName)
			row["assay_type"] = strings.TrimSpace(assay.AssayType)
			row["platform"] = strings.TrimSpace(assay.Platform)
			row["role"] = string(assay.Role)
		}

		// Every kept file of the assay is added under its own file_key.
		roleMap := assayRoleToPath[assayIDNum]
		roleKeys := make([]string, 0, len(roleMap))
		for role := range roleMap {
			roleKeys = append(roleKeys, role)
		}
		sort.Strings(roleKeys)
		for _, role := range roleKeys {
			row[role] = roleMap[role]
		}

		result = append(result, row)
	}

	formType := anyToString(formItem["type"])

	if formType == "SelectAssay" {
		if len(result) > 0 {
			return result[0], nil
		}
	}

	return result, nil
}

// resolveAssayByID 加载 assay 自身记录，给 resolveAssayInputValue 的 assay 行
// 补上 sample_name / assay_type / platform / role（对应 go_assay 的同名列）。
// 记录缺失时返回 (nil, nil)，不影响其余字段；只有非 NotFound 的查询错误才向
// 上返回。cache 以 assayID 为键，避免同一 assay 被重复查询。
func resolveAssayByID(
	ctx context.Context,
	dataService interfaces.DataService,
	assayID int64,
	cache map[int64]*types.Assay,
) (*types.Assay, error) {
	if assay, ok := cache[assayID]; ok {
		return assay, nil
	}

	assay, err := dataService.GetAssayByID(ctx, assayID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			cache[assayID] = nil
			return nil, nil
		}
		return nil, err
	}
	if assay == nil {
		cache[assayID] = nil
		return nil, nil
	}

	cache[assayID] = assay
	return assay, nil
}

func extractAssayIDsFromValue(value interface{}) []string {
	switch v := value.(type) {
	case map[string]interface{}:
		if assay, ok := v["files"]; ok {
			return extractIDList(assay)
		}
		if assay, ok := v["file"]; ok {
			return extractIDList(assay)
		}
		return nil
	default:
		return extractIDList(v)
	}
}

// wrapResolvedItemsByItemName 把 assay 解析出的列表按 item_name 包装：每个元素
// 变成 {item_name: row}，即 `[{sample: row1}, {sample: row2}, ...]`。这样下游
// scatter(in each) 与按句柄取值时可以用 item_name 作为键拿到整行。
//
// 只有列表结果会被包装：SelectAssay 之类的单行结果（map）保持原样，避免把单行
// 也变成 list 而破坏既有调用方。
func wrapResolvedItemsByItemName(itemName string, resolved interface{}) interface{} {
	rows, ok := resolved.([]interface{})
	if !ok {
		return resolved
	}

	wrapped := make([]interface{}, 0, len(rows))
	for _, row := range rows {
		sample_name := row.(map[string]interface{})["sample_name"]
		wrapped = append(wrapped, map[string]interface{}{itemName: row, "node_name": sample_name})
	}
	return wrapped
}
