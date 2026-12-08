package dispatch

import (
	"net/netip"
	"syscall"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/publicnetwork"
)

func isPublicIP(ip netip.Addr) bool { return publicnetwork.IsPublicIP(ip) }

func checkPublicSocket(network, address string, conn syscall.RawConn) error {
	if err := publicnetwork.CheckSocket(network, address, conn); err != nil {
		return badURL("租户下推地址须指向公网")
	}
	return nil
}
