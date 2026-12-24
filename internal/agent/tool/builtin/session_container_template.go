package builtin

import "context"

// sessionContainerTemplateProvider 读取会话默认的容器模板 ID。
//
// 会话是默认容器模板的唯一真相（创建会话时取 container.bash_container_template_id，
// 之后可由 update_session 更新）；exec 与 create_analysis_node_job 固定使用该模板，
// 切换容器需先 update_session。由容器层把 SessionService 适配成该窄接口，避免把整张
// 会话表暴露给工具层。
type sessionContainerTemplateProvider interface {
	SessionContainerTemplateID(ctx context.Context, sessionID int64) (int64, error)
}
