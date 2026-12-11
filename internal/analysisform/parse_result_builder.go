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
		if inputType != "file" {
			continue
		}

		rawValue, exists := requestParam[key]
		if !exists {
			continue
		}

		formType := anyToString(formItem["type"])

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
			result[key] = wrapFileSelectPort(formItem, resolved)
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

// wrapFileSelectPort 按 input.port_name 把 FileSelect 记录包成「端口键的 map」，
// 让所有输入解析后统一成 row[port] 形态：
//   - multiple=true  -> [{ "<port>": record }, ...]
//   - multiple=false -> { "<port>": record }
//
// 未声明 port_name 时保持原状（例如脚本内部复用、非 workflow 级输入）。
// 这样编译器对任何输入都只做 row[sourceHandle]，不再区分 list item。
func wrapFileSelectPort(formItem map[string]interface{}, resolved interface{}) interface{} {
	port := strings.TrimSpace(anyToString(formItem["port_name"]))
	if port == "" {
		return resolved
	}
	if anyToBool(formItem["multiple"]) {
		var items []interface{}
		switch v := resolved.(type) {
		case []interface{}:
			items = v
		case nil:
			return nil
		default:
			items = []interface{}{v}
		}
		wrapped := make([]interface{}, 0, len(items))
		for _, item := range items {
			wrapped = append(wrapped, map[string]interface{}{port: item})
		}
		return wrapped
	}
	switch v := resolved.(type) {
	case []interface{}:
		if len(v) == 0 {
			return nil
		}
		return map[string]interface{}{port: v[0]}
	case nil:
		return nil
	default:
		return map[string]interface{}{port: v}
	}
}

func anyToBool(v interface{}) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	default:
		return false
	}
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
	item := map[string]interface{}{
		"id":                 id,
		"analysis_result_id": id,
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
	// Prefix 为空时不输出 prefix / prefix_path，脚本按 path 使用即可。
	if file.Prefix != "" {
		item["prefix"] = file.Prefix
		item["prefix_path"] = file.PrefixPath()
	}
	return item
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
//	reads: [{"node_name": "S1", "reads1": {...}, "reads2": {...}}, ...]
//
// 每个模式捕获到的通配文本作为样本键，把同一键在各列命中的文件配成一行。
// 每行还带一个 node_name：该行各列文件名的公共部分（见 datasetRowNodeName），
// 供 scatter 展开时生成样本 label / 节点名称。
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
		entry := make(map[string]interface{}, len(row)+1)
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
		// node_name 是这一行各列文件名的公共部分（SP1_R1 / SP1_R2 → SP1），
		// 与 FileSelect 的 node_name 同义，供下游按样本名引用。
		if nodeName := datasetRowNodeName(row, columns); nodeName != "" {
			entry["node_name"] = nodeName
		}
		rows = append(rows, entry)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, nil
}

// datasetRowNodeName 从一行样本命中的文件名里推导 node_name。
//
// 「公共部分」取该行各列文件名的最长公共前缀：成对文件
// （SP1_R1.1000.fq.gz / SP1_R2.1000.fq.gz）的公共前缀是 SP1_R，再回退到最后一个
// 分隔符（_ - . 空格）之前，得到样本名 SP1。只有一列（单端数据）时先去掉数据
// 文件扩展名，按同样规则回退，并去掉结尾的 R1 / R2 这类 mate 标记。
func datasetRowNodeName(row map[string]string, columns []string) string {
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		if name := strings.TrimSpace(row[column]); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}

	prefix := names[0]
	for _, name := range names[1:] {
		prefix = commonNamePrefix(prefix, name)
		if prefix == "" {
			return ""
		}
	}
	return trimToSampleName(prefix, len(names) == 1)
}

// commonNamePrefix 返回两个文件名的公共前缀（按 rune 比较，避免截断多字节字符）。
func commonNamePrefix(a, b string) string {
	ar := []rune(a)
	br := []rune(b)
	limit := len(ar)
	if len(br) < limit {
		limit = len(br)
	}
	i := 0
	for i < limit && ar[i] == br[i] {
		i++
	}
	return string(ar[:i])
}

// dataFileExtensions 是推导样本名时需要去掉的数据文件扩展名（可叠加，如 .fq.gz）。
var dataFileExtensions = []string{
	".gz", ".bz2", ".xz", ".zst",
	".fastq", ".fq", ".fasta", ".fa", ".fna",
	".bam", ".sam", ".cram", ".vcf", ".bcf",
	".txt", ".tsv", ".csv",
}

// trimToSampleName 把公共前缀收敛成短样本名：去掉（可选的）数据文件扩展名，
// 回退到最后一个分隔符之前；单列场景再去掉结尾的 R1 / R2 / 1 / 2 标记。
func trimToSampleName(raw string, single bool) string {
	name := strings.TrimSpace(raw)
	if single {
		name = stripDataFileExtension(name)
	}
	name = strings.TrimRight(name, "_- .")
	if idx := strings.LastIndexAny(name, "_- ."); idx > 0 {
		name = name[:idx]
	}
	name = strings.TrimRight(name, "_- .")
	if single {
		name = trimMateSuffix(name)
	}
	return strings.TrimSpace(name)
}

// stripDataFileExtension 反复去掉已知的数据文件扩展名（.fq.gz → .fq → 空）。
func stripDataFileExtension(name string) string {
	for {
		lower := strings.ToLower(name)
		trimmed := ""
		for _, ext := range dataFileExtensions {
			if strings.HasSuffix(lower, ext) {
				trimmed = name[:len(name)-len(ext)]
				break
			}
		}
		if trimmed == "" {
			return name
		}
		name = trimmed
	}
}

// trimMateSuffix 去掉结尾的 mate 标记（_R1 / .R2 / _1 / _2 等）。
func trimMateSuffix(name string) string {
	idx := strings.LastIndexAny(name, "_- .")
	if idx <= 0 {
		return name
	}
	switch strings.ToLower(strings.TrimSpace(name[idx+1:])) {
	case "1", "2", "r1", "r2":
		return strings.TrimRight(name[:idx], "_- .")
	}
	return name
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

func toInterfaceSlice(v interface{}) []interface{} {
	if items, ok := v.([]interface{}); ok {
		return items
	}
	return []interface{}{}
}

func getQueryDBField(formJSONWrap []interface{}) map[string]map[string]interface{} {
	items := copyFormItems(formJSONWrap)
	result := make(map[string]map[string]interface{})
	for _, item := range items {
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

// copyFormItems deep-copies the form-json item maps so callers can mutate their
// own snapshot without touching the request payload.
func copyFormItems(formJSONWrap []interface{}) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(formJSONWrap))
	for _, item := range formJSONWrap {
		formItem, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		result = append(result, copyAnyMap(formItem))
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
		id = strings.TrimSpace(anyToString(raw["value"]))
	}
	if id == "" {
		return "", nil
	}

	extras := copyAnyMap(raw)
	delete(extras, "file")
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
