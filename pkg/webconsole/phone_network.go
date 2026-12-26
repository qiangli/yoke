// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type phoneNetwork struct{ ip, name, id string }

var errHomeNetwork = errors.New("Cannot identify this home network. Connect to your home Wi-Fi and try again.")

// The source address alone can recur on unrelated networks. Use the
// connected subnet and the hardware address of its default gateway.
// Read the OS neighbor cache only. Missing or ambiguous evidence fails closed.
func currentPhoneNetwork() (phoneNetwork, error) {
	ip := net.ParseIP(lanAddrFn()).To4()
	if ip == nil || !ip.IsPrivate() {
		return phoneNetwork{}, errHomeNetwork
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return phoneNetwork{}, errHomeNetwork
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			addr, ok := a.(*net.IPNet)
			if !ok || !ip.Equal(addr.IP) {
				continue
			}
			subnet := net.IPNet{IP: ip.Mask(addr.Mask), Mask: addr.Mask}
			gateway, mac := phoneGateway(iface.Name)
			if gateway == nil || !subnet.Contains(gateway) || !gateway.IsPrivate() {
				return phoneNetwork{}, errHomeNetwork
			}
			hw, err := net.ParseMAC(mac)
			if err != nil || len(hw) != 6 || hw[0]&1 != 0 || hw.String() == "00:00:00:00:00:00" {
				return phoneNetwork{}, errHomeNetwork
			}
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(subnet.String()+" "+hw.String())))
			name := strings.ToLower(mdnsHostFn())
			if !strings.HasSuffix(name, ".local") {
				name = ""
			}
			return phoneNetwork{ip: ip.String(), name: name, id: id}, nil
		}
	}
	return phoneNetwork{}, errHomeNetwork
}

func phoneGateway(iface string) (net.IP, string) {
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		raw, err := exec.CommandContext(ctx, "/sbin/route", "-n", "get", "default").Output()
		if err != nil {
			break
		}
		fields := strings.Fields(string(raw))
		var gateway net.IP
		var device string
		for i := 0; i+1 < len(fields); i++ {
			switch fields[i] {
			case "gateway:":
				gateway = net.ParseIP(fields[i+1]).To4()
			case "interface:":
				device = fields[i+1]
			}
		}
		if gateway == nil || device != iface {
			break
		}
		raw, err = exec.CommandContext(ctx, "/usr/sbin/arp", "-n", gateway.String()).Output()
		if err != nil {
			break
		}
		fields = strings.Fields(string(raw))
		// macOS omits the leading zero of individual bytes.
		for i := 0; i+3 < len(fields); i++ {
			if fields[i] == "at" && fields[i+2] == "on" && fields[i+3] == iface {
				parts := strings.Split(fields[i+1], ":")
				for j, v := range parts {
					if len(v) == 1 {
						parts[j] = "0" + v
					}
				}
				return gateway, strings.Join(parts, ":")
			}
		}
	case "linux":
		routes, _ := os.ReadFile("/proc/net/route")
		neighbors, _ := os.ReadFile("/proc/net/arp")
		for _, row := range strings.Split(string(routes), "\n") {
			f := strings.Fields(row)
			if len(f) < 4 || f[0] != iface || f[1] != "00000000" {
				continue
			}
			b, err := hex.DecodeString(f[2])
			if err != nil || len(b) != 4 {
				continue
			}
			gw := net.IPv4(b[3], b[2], b[1], b[0])
			for _, line := range strings.Split(string(neighbors), "\n") {
				n := strings.Fields(line)
				if len(n) >= 6 && n[0] == gw.String() && n[5] == iface && n[2] == "0x2" {
					return gw, n[3]
				}
			}
		}
	}
	return nil, ""
}
