package handler

import (
	"encoding/json"
	"time"

	containerruntime "github.com/biox-dev/gobrave/internal/container_runtime"
	"github.com/biox-dev/gobrave/internal/manager"
	"github.com/gorilla/websocket"
)

const terminalIdleTimeout = 5 * time.Minute

// bridgeTerminalWebSocket copies bytes between a browser WebSocket and a runtime
// terminal until either side closes. It is the only writer to conn.
//
// Browser -> backend: binary/text frames are key input; a text frame
// {"type":"resize","rows":..,"cols":..} is a terminal size control frame.
// Backend -> browser: binary output bytes.
//
// 连接在以下情况关闭：
//   - 浏览器侧断开；
//   - session.Read 返回（容器退出 / PTY 关闭）；
//   - 用户超过 terminalIdleTimeout（5 分钟）没有任何输入。
func bridgeTerminalWebSocket(conn *websocket.Conn, session containerruntime.TerminalSession) {
	// 用读超时实现空闲回收：只统计用户输入（下行 PTY 输出不刷新超时）。
	_ = conn.SetReadDeadline(time.Now().Add(terminalIdleTimeout))

	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, readErr := session.Read(buf)
			if n > 0 {
				if writeErr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); writeErr != nil {
					return
				}
			}
			if readErr != nil {
				// 容器退出 / PTY 关闭：主动关闭 WebSocket，解除主循环的 ReadMessage 阻塞。
				_ = conn.Close()
				return
			}
		}
	}()

	// 主循环退出时关闭 PTY，让上面的读协程尽快返回。
	defer session.Close()

	for {
		messageType, data, readErr := conn.ReadMessage()
		if readErr != nil {
			return
		}
		// 收到用户输入后重置空闲超时。
		_ = conn.SetReadDeadline(time.Now().Add(terminalIdleTimeout))
		if messageType == websocket.TextMessage {
			var control struct {
				Type string `json:"type"`
				Rows uint16 `json:"rows"`
				Cols uint16 `json:"cols"`
			}
			if json.Unmarshal(data, &control) == nil && control.Type == "resize" {
				_ = session.Resize(control.Rows, control.Cols)
				continue
			}
		}
		if _, writeErr := session.Write(data); writeErr != nil {
			return
		}
	}
}

// bridgeManagedTerminalWebSocket 把浏览器 WebSocket 接到会话注册表里的持久 PTY。
//
// 与 bridgeTerminalWebSocket 的区别：
//   - 输出来自订阅者通道（支持多订阅者 / 断线重放）；
//   - 除二进制输出外，还会把 session / exec / exit 等 JSON 控制事件以文本帧下发，
//     前端据此打印「[agent] $ cmd」之类的提示。
func bridgeManagedTerminalWebSocket(conn *websocket.Conn, session *manager.ManagedTerminalSession, sub *manager.TerminalSubscriber) {
	// 唯一的写协程：二进制 = PTY 输出，文本 = JSON 控制事件。
	go func() {
		for {
			select {
			case chunk := <-sub.Data:
				// 打印chunk的内容
				// fmt.Printf("Sending chunk to websocket: %s\n", string(chunk))
				if err := conn.WriteMessage(websocket.BinaryMessage, chunk); err != nil {
					return
				}
			case event := <-sub.Events:
				if err := conn.WriteMessage(websocket.TextMessage, event); err != nil {
					return
				}
			case <-sub.Done():
				return
			}
		}
	}()

	for {
		messageType, data, readErr := conn.ReadMessage()
		if readErr != nil {
			return
		}
		if messageType == websocket.TextMessage {
			var control struct {
				Type string `json:"type"`
				Rows uint16 `json:"rows"`
				Cols uint16 `json:"cols"`
			}
			if json.Unmarshal(data, &control) == nil && control.Type == "resize" {
				_ = session.Resize(control.Rows, control.Cols)
				continue
			}
		}
		if _, writeErr := session.WriteInput(data); writeErr != nil {
			return
		}
	}
}
