package hub

import (
	"errors"
	"fmt"
	"net/netip"
)

func ValidateNetworkSpec(n NetworkRecord) error {
	if n.Name == "" {
		return errors.New("network name is required")
	}
	switch n.Driver {
	case "bridge", "macvlan", "ipvlan":
	default:
		return fmt.Errorf("unsupported driver %q (expected bridge, macvlan, or ipvlan)", n.Driver)
	}
	subnet, err := netip.ParsePrefix(n.Subnet)
	if err != nil || !subnet.Addr().Is4() {
		return fmt.Errorf("invalid IPv4 subnet CIDR %q", n.Subnet)
	}
	if n.Gateway != "" {
		gw, err := netip.ParseAddr(n.Gateway)
		if err != nil || !gw.Is4() || !subnet.Contains(gw) {
			return fmt.Errorf("gateway %q must be an IPv4 address inside subnet %s", n.Gateway, subnet)
		}
	}
	if n.IPRange != "" {
		pool, err := netip.ParsePrefix(n.IPRange)
		if err != nil || !pool.Addr().Is4() || !subnet.Overlaps(pool) || pool.Bits() < subnet.Bits() {
			return fmt.Errorf("ip_range %q must be an IPv4 CIDR inside subnet %s", n.IPRange, subnet)
		}
	}
	return nil
}

func ValidateIPInPool(n NetworkRecord, ipStr string) (netip.Addr, error) {
	ip, err := netip.ParseAddr(ipStr)
	if err != nil || !ip.Is4() {
		return netip.Addr{}, fmt.Errorf("invalid IPv4 address %q", ipStr)
	}
	subnet, err := netip.ParsePrefix(n.Subnet)
	if err != nil {
		return netip.Addr{}, err
	}
	if !subnet.Contains(ip) {
		return netip.Addr{}, fmt.Errorf("IP %s is outside subnet %s", ip, subnet)
	}
	if isNetworkOrBroadcast(subnet, ip) {
		return netip.Addr{}, fmt.Errorf("IP %s is network or broadcast address of %s", ip, subnet)
	}
	if n.Gateway != "" && ipStr == n.Gateway {
		return netip.Addr{}, fmt.Errorf("IP %s conflicts with network gateway", ipStr)
	}
	if n.IPRange != "" {
		pool, err := netip.ParsePrefix(n.IPRange)
		if err == nil && !pool.Contains(ip) {
			return netip.Addr{}, fmt.Errorf("IP %s is outside configured ip_range %s", ip, pool)
		}
	}
	return ip, nil
}

func NextFreeIP(n NetworkRecord, existing []IPAllocationRecord) (string, error) {
	subnet, err := netip.ParsePrefix(n.Subnet)
	if err != nil {
		return "", err
	}
	pool := subnet
	if n.IPRange != "" {
		p, err := netip.ParsePrefix(n.IPRange)
		if err != nil {
			return "", err
		}
		pool = p
	}

	used := make(map[string]struct{}, len(existing)+1)
	for _, e := range existing {
		used[e.IPv4Address] = struct{}{}
	}
	if n.Gateway != "" {
		used[n.Gateway] = struct{}{}
	}

	pool = pool.Masked()
	for addr := pool.Addr(); pool.Contains(addr); addr = addr.Next() {
		if isNetworkOrBroadcast(subnet, addr) {
			continue
		}
		s := addr.String()
		if _, taken := used[s]; !taken {
			return s, nil
		}
	}
	return "", fmt.Errorf("no free IPv4 addresses available in %s", pool)
}

func isNetworkOrBroadcast(prefix netip.Prefix, addr netip.Addr) bool {
	if prefix.Bits() >= 31 {
		return false
	}
	masked := prefix.Masked()
	if addr == masked.Addr() {
		return true
	}
	b := addr.As4()
	hostMask := uint32(1)<<(32-prefix.Bits()) - 1
	ipVal := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	return (ipVal & hostMask) == hostMask
}
