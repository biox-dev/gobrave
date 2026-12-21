package fsm

import (
	"errors"

	"github.com/biox-dev/gobrave/internal/types"
)

// ContainerStatus 没有 *_pending 中转态（见 types.ContainerStatus）：入队时就把
// 实例置为目标进行态，因此这里的边直接描述「进行态 → 结果态」的关系。
type FSM struct{}

func (f *FSM) Transition(
	from types.ContainerStatus,
	to types.ContainerStatus,
) error {

	switch from {
	case types.ContainerReCreating:
		// 重建流程：删除旧运行时资源后由事件驱动进入 creating；
		// 期间也允许失败收敛或直接删除。
		if to == types.ContainerCreating || to == types.ContainerFailed || to == types.ContainerDeleting || to == types.ContainerDeleted {
			return nil
		}

	// 如果容器运行太快，ContainerStarted与 ContainerExited可能会竞争
	case types.ContainerCreating:
		if to == types.ContainerRunning || to == types.ContainerFailed || to == types.ContainerStopped || to == types.ContainerDeleting || to == types.ContainerDeleted {
			return nil
		}

	case types.ContainerRunning:
		if to == types.ContainerStopped ||
			to == types.ContainerStopping ||
			to == types.ContainerStarting ||
			to == types.ContainerDeleting ||
			to == types.ContainerReCreating ||
			to == types.ContainerPaused ||
			to == types.ContainerDeleted ||
			to == types.ContainerFailed {
			return nil
		}

	case types.ContainerPaused:
		if to == types.ContainerRunning || to == types.ContainerStopped || to == types.ContainerStopping || to == types.ContainerStarting || to == types.ContainerDeleting || to == types.ContainerFailed || to == types.ContainerReCreating {
			return nil
		}

	case types.ContainerStopping:
		if to == types.ContainerStopped || to == types.ContainerDeleting || to == types.ContainerFailed || to == types.ContainerDeleted {
			return nil
		}

	case types.ContainerStopped:
		if to == types.ContainerRunning || to == types.ContainerStarting || to == types.ContainerDeleting || to == types.ContainerReCreating {
			return nil
		}

	case types.ContainerStarting:
		if to == types.ContainerRunning || to == types.ContainerFailed || to == types.ContainerDeleting || to == types.ContainerStopping {
			return nil
		}

	case types.ContainerDeleting:
		if to == types.ContainerStopped || to == types.ContainerFailed || to == types.ContainerDeleted {
			return nil
		}

	case types.ContainerFailed:
		// failed 允许被重新拉起：
		//   - creating 走「创建请求重试」链路；
		//   - starting 走「重新 start 已有运行时资源」链路；
		//   - recreating 走「销毁后按模板重建」链路；
		//   - running 用于运行时事件补偿（创建阶段直接收到 Started）。
		// 这些在 failed 上都有意义（例如容器因启动命令失败进入 failed，用户修好后直接 Start）。
		if to == types.ContainerCreating || to == types.ContainerDeleting || to == types.ContainerRunning || to == types.ContainerStopped || to == types.ContainerStarting || to == types.ContainerReCreating || to == types.ContainerDeleted {
			return nil
		}

	// ContainerDeleted 是终态汇点：运行时的删除事件可以从任意活动状态直接到达
	// （例如容器被外部 kubectl/docker 删掉时，实例可能还处于 running）。
	// 它没有任何出口，行删除由删除命令的消费方（executeDelete）负责。
	case types.ContainerDeleted:
		return errors.New("invalid transition: deleted is a terminal state")
	}

	return errors.New("invalid transition")
}
