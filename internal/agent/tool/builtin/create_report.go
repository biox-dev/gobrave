package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/tool/coder/diff"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// CreateReportToolName 是「创建项目报告」工具名。
const CreateReportToolName = "create_report"

// CreateReportInput 是 create_report 工具的入参。
//
// 目标项目不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目）。
type CreateReportInput struct {
	Title   string `json:"title"`
	Content string `json:"content,omitempty"`
}

// ReportWriteOutput 是 create_report / update_report 工具返回给模型的结果。
type ReportWriteOutput struct {
	ReportID  int64  `json:"report_id,string,omitempty"`
	ProjectID int64  `json:"project_id,string,omitempty"`
	Title     string `json:"title,omitempty"`
	// FilePath 是报告正文文件的绝对路径（报告目录下的 output.md）。
	FilePath string `json:"file_path,omitempty"`
	Error    string `json:"error,omitempty"`
}

// CreateReport 返回「创建项目报告」工具。
//
// 与 skill.CreateSkill 同构：先在当前项目下新建报告记录（title），再把 body 写入该报告
// 工作目录下的 output.md（utils.GetProjectReportOutputFile）。写入会改变项目数据并落盘，
// 因此先请求写授权并附带 unified diff，批准后才真正写库 / 写文件。
func CreateReport(writer runtimecontext.ProjectReportWriter, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateReportToolName,
		"Create a project report in the CURRENT project: inserts a report record (title) and writes the report body to its markdown file (output.md). This tool ONLY writes report content; reports are not bound to any plan. When the user says which plans the report should be based on, use get_plan with the plan_id the user provides to read them yourself, then pass the full markdown body in `content`; when omitted a `# <title>` heading is written. A diff is shown for approval before writing.",
		tool.Schema("创建项目报告的入参", map[string]any{
			"title":   tool.StringProperty("报告标题（必填）。"),
			"content": tool.StringProperty("报告正文（markdown，写入 output.md）。留空时写入 \"# <title>\"。"),
		}, "title"),
		func(ctx context.Context, in CreateReportInput) (ReportWriteOutput, error) {
			if writer == nil {
				return ReportWriteOutput{}, fmt.Errorf("%s: project report writer is not available in this runtime", CreateReportToolName)
			}
			projectID, err := requireProjectID(ctx, CreateReportToolName)
			if err != nil {
				return ReportWriteOutput{}, err
			}
			userID := tool.UserIDFrom(ctx)
			if userID <= 0 {
				return ReportWriteOutput{}, fmt.Errorf("%s: user_id is required in this runtime", CreateReportToolName)
			}

			// 先算计划：校验入参并生成待写入正文（不写库 / 不落盘），供授权前展示 diff。
			plan, err := writer.PlanCreate(ctx, runtimecontext.ProjectReportCreateInput{
				UserID:    userID,
				ProjectID: projectID,
				Title:     in.Title,
				Content:   in.Content,
			})
			if err != nil {
				return ReportWriteOutput{Title: strings.TrimSpace(in.Title), Error: err.Error()}, nil
			}

			if err := tool.RequirePermission(ctx, tool.PermissionRequest{
				ToolName:    CreateReportToolName,
				Action:      "write",
				Description: fmt.Sprintf("Create report %s", plan.Title),
				Params:      reportDiffPreview(plan),
			}); err != nil {
				return ReportWriteOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeProjectReport)

			info, err := writer.Apply(ctx, plan)
			if err != nil {
				return ReportWriteOutput{Title: plan.Title, Error: err.Error()}, nil
			}
			return newReportWriteOutput(info), nil
		},
	)
}

// newReportWriteOutput 把报告写入结果映射为工具结果。
func newReportWriteOutput(info runtimecontext.ProjectReportWriteInfo) ReportWriteOutput {
	return ReportWriteOutput{
		ReportID:  info.ReportID,
		ProjectID: info.ProjectID,
		Title:     info.Title,
		FilePath:  info.FilePath,
	}
}

// reportDiffPreview 把写入计划转为授权预览：file_path / diff 与 coder edit / write 的
// 授权参数同键（tool.PermissionPreview），上层会放进 Operation.Metadata 供前端渲染 diff。
func reportDiffPreview(plan runtimecontext.ProjectReportWritePlan) tool.PermissionPreview {
	text, _, _ := diff.GenerateDiff(plan.Before, plan.After, plan.FilePath)
	return tool.PermissionPreview{FilePath: plan.FilePath, Diff: text}
}

// parseReportID 解析必填的报告 ID：容错剥离用户 / 模型可能带上的 "@report:" 前缀。
func parseReportID(raw string) (int64, error) {
	idStr := strings.TrimSpace(raw)
	if idx := strings.Index(idStr, "@report:"); idx >= 0 {
		idStr = strings.TrimSpace(idStr[idx+len("@report:"):])
	}
	return parsePositiveID(idStr, "report_id")
}
