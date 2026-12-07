package utils

import (
	"regexp"
	"strings"
)

// WildcardMatcher 是 DatasetSelect 用于在数据集文件名上做通配匹配的编译结果。
//
// 支持的语法只有两种，足够表达 reads1 / reads2 这类成对文件：
//   - `*` 匹配任意长度的文本（捕获为一行样本键）
//   - `?` 匹配单个字符
//
// 其余字符按字面量匹配，因此 `.` / `-` / `_` 不需要转义。匹配到的每个 `*`
// 与 `?` 都会成为捕获组，调用方用它们拼出「同一样本」的键。例如
// `*_R1.fq.gz` 匹配 `CF1_clean_R1.fq.gz` 时捕获 `CF1_clean`。
type WildcardMatcher struct {
	re *regexp.Regexp
}

// CompileWildcard 把通配模式编译成锚定的正则（^...$）。
func CompileWildcard(pattern string) (*WildcardMatcher, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, nil
	}

	var b strings.Builder
	b.WriteString("^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString("(.*)")
		case '?':
			b.WriteString("(.)")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")

	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, err
	}
	return &WildcardMatcher{re: re}, nil
}

// Match 判断 name 是否匹配模式，并返回各个通配符捕获到的文本。
func (m *WildcardMatcher) Match(name string) ([]string, bool) {
	if m == nil || m.re == nil {
		return nil, false
	}
	sub := m.re.FindStringSubmatch(name)
	if sub == nil {
		return nil, false
	}
	return sub[1:], true
}

// FileMatchName 返回文件用于通配匹配的名字：优先取 path 的 basename，
// path 为空时退回 fileName。数据集里 file_name 可能带有描述性前后缀，
// 直接匹配 path 才可靠。
func FileMatchName(filePath, fileName string) string {
	candidate := strings.TrimSpace(filePath)
	if candidate != "" {
		candidate = strings.ReplaceAll(candidate, "\\", "/")
		if idx := strings.LastIndex(candidate, "/"); idx >= 0 {
			candidate = candidate[idx+1:]
		}
		if candidate != "" && candidate != "." && candidate != "/" {
			return candidate
		}
	}
	return strings.TrimSpace(fileName)
}

// MatchDatasetPatterns 依据每列的通配模式把候选文件名分组成「每行一个样本」。
//
// columns 是列顺序（如 ["reads1","reads2"]），patterns 是 column → 模式列表
// （同一列可写多个候选模式，任一命中即可）。每个文件名按各列的模式匹配，
// 命中后把捕获组拼成样本键；同一个键在各列命中的文件归入同一行。
//
// 只有所有「声明了非空模式」的列都命中时才会输出该行，避免生成缺 R1/R2
// 的半成品样本。行顺序按样本键第一次出现的顺序确定，结果稳定可复现。
func MatchDatasetPatterns(columns []string, patterns map[string][]string, names []string) []map[string]string {
	perColumn := make([]map[string]string, len(columns))
	keyOrder := make([]string, 0)
	seenKey := make(map[string]struct{})

	for i, column := range columns {
		matchers := make([]*WildcardMatcher, 0, len(patterns[column]))
		for _, pattern := range patterns[column] {
			matcher, err := CompileWildcard(pattern)
			if err != nil || matcher == nil {
				continue
			}
			matchers = append(matchers, matcher)
		}
		if len(matchers) == 0 {
			continue
		}

		bucket := make(map[string]string, len(names))
		for _, name := range names {
			for _, matcher := range matchers {
				captures, ok := matcher.Match(name)
				if !ok {
					continue
				}
				key := strings.Join(captures, "|")
				if _, exists := bucket[key]; !exists {
					bucket[key] = name
				}
				if _, exists := seenKey[key]; !exists {
					seenKey[key] = struct{}{}
					keyOrder = append(keyOrder, key)
				}
				break
			}
		}
		perColumn[i] = bucket
	}

	rows := make([]map[string]string, 0, len(keyOrder))
	for _, key := range keyOrder {
		row := make(map[string]string, len(columns))
		complete := true
		for i, column := range columns {
			if perColumn[i] == nil {
				continue
			}
			name, ok := perColumn[i][key]
			if !ok {
				complete = false
				break
			}
			row[column] = name
		}
		if complete && len(row) > 0 {
			rows = append(rows, row)
		}
	}
	return rows
}
