package prepare

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// ArtifactDigests 是节点运行期产物的摘要：
//   - CommandMD5 = run.sh 内容 + 脚本主文件（MainFile）内容
//   - ParamsMD5  = params.json 内容 + io_schema.json 内容（不存在则跳过）
type ArtifactDigests struct {
	CommandMD5 string
	ParamsMD5  string
}

// Artifacts 是节点运行期准备产物的内存表示。
//
// Render 只生成这些内容而不落盘；Prepare 在渲染后把它们写入节点工作目录。
// 指纹直接基于同一份内存内容计算，避免“先写盘再读回”以及探测污染工作目录。
type Artifacts struct {
	ParamsJSON []byte
	EnvFile    []byte
	RunScript  []byte

	// MainFile 是脚本主文件（命令节点为 node.ScriptFile()），参与 command_md5。
	MainFile string
	// IOSchemaFile 是脚本 io_schema.json 的路径，存在时参与 params_md5。
	IOSchemaFile string

	// 需要保留的软链（为空表示不需要创建）。
	ScriptLinkPath     string
	ScriptLinkTarget   string
	IOSchemaLinkPath   string
	IOSchemaLinkTarget string

	// CleanPrefix 是执行前清理输出目录时允许的前缀（项目 data 目录）。
	CleanPrefix string
}

// Digests 基于内存渲染产物计算 command_md5 / params_md5。
//
// 口径：
//   - MainFile 必须存在且可读；
//   - IOSchemaFile 为空或不存在时跳过；
//   - 其它读取错误直接返回错误。
func (a *Artifacts) Digests() (ArtifactDigests, error) {
	if a == nil {
		return ArtifactDigests{}, fmt.Errorf("artifacts is nil")
	}

	commandHasher := md5.New()
	commandHasher.Write(a.RunScript)
	if err := hashRequiredFile(commandHasher, a.MainFile); err != nil {
		return ArtifactDigests{}, fmt.Errorf("hash command artifacts failed: %w", err)
	}

	paramsHasher := md5.New()
	paramsHasher.Write(a.ParamsJSON)
	if err := hashOptionalFile(paramsHasher, a.IOSchemaFile); err != nil {
		return ArtifactDigests{}, fmt.Errorf("hash params artifacts failed: %w", err)
	}

	return ArtifactDigests{
		CommandMD5: hex.EncodeToString(commandHasher.Sum(nil)),
		ParamsMD5:  hex.EncodeToString(paramsHasher.Sum(nil)),
	}, nil
}

func hashRequiredFile(hasher io.Writer, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("file path is empty")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(hasher, file)
	return err
}

func hashOptionalFile(hasher io.Writer, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer file.Close()
	_, err = io.Copy(hasher, file)
	return err
}
