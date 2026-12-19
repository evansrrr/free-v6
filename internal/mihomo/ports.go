package mihomo

import (
	"fmt"
	"net"

	"github.com/yourname/freev6/internal/usbshare"
)

type ListenPort struct {
	Network string
	Address string
	Name    string
}

// ControllerAddress 是渲染配置里 external-controller 的固定地址。启动时的
// 端口自检与停止时的 TUN 关闭都按它访问内核，两边必须是同一个值。
const ControllerAddress = "127.0.0.1:9090"

var requiredListenPorts = []ListenPort{
	{Network: "tcp", Address: "127.0.0.1:7890", Name: "mixed proxy"},
	{Network: "tcp", Address: ControllerAddress, Name: "controller"},
	{Network: "tcp", Address: "0.0.0.0:1053", Name: "DNS"},
	{Network: "udp", Address: "0.0.0.0:1053", Name: "DNS"},
}

// usbShareListenPort 是 USB 共享 VLESS 入站的固定监听地址（渲染与端口自检
// 共用 usbshare.Port 这一个来源）。
var usbShareListenPort = ListenPort{Network: "tcp", Address: fmt.Sprintf("127.0.0.1:%d", usbshare.Port), Name: "usb share"}

// CheckListenPorts 检查内核固定监听端口在启动前全部可用。
func CheckListenPorts() error {
	for _, port := range requiredListenPorts {
		listener, err := listenPort(port)
		if err != nil {
			return fmt.Errorf("mihomo %s port %s is unavailable: %w", port.Name, port.Address, err)
		}
		_ = listener.Close()
	}
	return nil
}

// CheckUSBSharePort 检查 USB 共享的 VLESS 入站端口在启动前可用。只在设置开启
// USB 共享时调用——没启用的人不该被 17891 占用拦下启动。
func CheckUSBSharePort() error {
	listener, err := listenPort(usbShareListenPort)
	if err != nil {
		return fmt.Errorf("mihomo %s port %s is unavailable: %w", usbShareListenPort.Name, usbShareListenPort.Address, err)
	}
	_ = listener.Close()
	return nil
}

type closableListener interface {
	Close() error
}

func listenPort(port ListenPort) (closableListener, error) {
	if port.Network == "udp" {
		return net.ListenPacket(port.Network, port.Address)
	}

	listener, err := net.Listen(port.Network, port.Address)
	if err != nil {
		return nil, err
	}
	return listener, nil
}
