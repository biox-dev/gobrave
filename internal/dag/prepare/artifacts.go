package prepare

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// ArtifactDigests 是节点运行期产物的摘要，每个字段只对应一个文件：
//   - ScriptMD5    = 脚本主文件（MainFile，命令节点为 main.sh）内容
//   - ParamsMD5    = params.json 内容
//   - IOSchemaMD5  = io_schema.json 内容（不存在时为空串）
type ArtifactDigests struct {
	ScriptMD5   string
	ParamsMD5   string
	IOSchemaMD5 string
}

// Artifacts 是节点运行期准备产物的内存表示。
//
// Render 只生成这些内容而不落盘；Prepare 在渲染后把它们写入节点工作目录。
// 指纹直接基于同一份内存内容计算，避免“先写盘再读回”以及探测污染工作目录。
type Artifacts struct {
	ParamsJSON []byte
	EnvFile    []byte
	RunScript  []byte

	// MainFile 是脚本主文件（命令节点为 node.ScriptFile()），参与 script_md5。
	MainFile string
	// IOSchemaFile 是脚本 io_schema.json 的路径，存在时参与 io_schema_md5。
	IOSchemaFile string

	// 需要保留的软链（为空表示不需要创建）。
	ScriptLinkPath     string
	ScriptLinkTarget   string
	IOSchemaLinkPath   string
	IOSchemaLinkTarget string

	// CleanPrefix 是执行前清理输出目录时允许的前缀（项目 data 目录）。
	CleanPrefix string
}

// Digests 基于内存渲染产物计算 script_md5 / params_md5 / io_schema_md5。
//
// 口径：每个摘要只计算一个文件；MainFile 必须存在且可读，
// IOSchemaFile 为空或不存在时 io_schema_md5 为空串，其它读取错误直接返回错误。
func (a *Artifacts) Digests() (ArtifactDigests, error) {
	if a == nil {
		return ArtifactDigests{}, fmt.Errorf("artifacts is nil")
	}

	scriptMD5, err := hashFileMD5(a.MainFile, true)
	if err != nil {
		return ArtifactDigests{}, fmt.Errorf("hash script file failed: %w", err)
	}
	ioSchemaMD5, err := hashFileMD5(a.IOSchemaFile, false)
	if err != nil {
		return ArtifactDigests{}, fmt.Errorf("hash io_schema file failed: %w", err)
	}

	return ArtifactDigests{
		ScriptMD5:   scriptMD5,
		ParamsMD5:   hashBytesMD5(a.ParamsJSON),
		IOSchemaMD5: ioSchemaMD5,
	}, nil
}

func hashBytesMD5(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

// hashFileMD5 计算单个文件的 MD5。required=false 时，路径为空或文件不存在返回空串。
func hashFileMD5(path string, required bool) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		if required {
			return "", fmt.Errorf("file path is empty")
		}
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !required && os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return hashBytesMD5(data), nil
}
