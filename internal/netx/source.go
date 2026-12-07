// Local source-address selection and validation; no HTTP/public-IP discovery.
// MIT License; Copyright (c) 2026 Remnawave. See LICENSE.
package netx

import (
	"fmt"
	"net"
)

// DefaultSourceIP asks the kernel which local address it would use for a public
// destination in exactly the requested family (4 or 6). UDP connect selects a
// route locally: no Write, DNS lookup or probe packet is performed. Failure is
// returned as-is, never retried with the other family or another source address.
// This establishes a local source, not Internet reachability or a post-NAT IP.
func DefaultSourceIP(family int) (net.IP, error) {
	var network string
	var remote net.IP
	switch family {
	case 4:
		network, remote = "udp4", net.ParseIP("1.1.1.1")
	case 6:
		network, remote = "udp6", net.ParseIP("2606:4700:4700::1111")
	default:
		return nil, fmt.Errorf("source family must be 4 or 6")
	}
	conn, err := net.DialUDP(network, nil, &net.UDPAddr{IP: remote, Port: 53})
	if err != nil {
		return nil, fmt.Errorf("select IPv%d local source: %w", family, err)
	}
	ip := append(net.IP(nil), conn.LocalAddr().(*net.UDPAddr).IP...)
	conn.Close()
	if err := ValidateSourceIP(ip); err != nil {
		return nil, fmt.Errorf("selected IPv%d local source: %w", family, err)
	}
	if family == 4 {
		return append(net.IP(nil), ip.To4()...), nil
	}
	return ip, nil
}

// ValidateSourceIP accepts an assigned, bindable unicast source on an active
// non-loopback interface. Private IPv4, CGNAT and IPv6 ULA addresses are allowed:
// a local source can legitimately reach the Internet through NAT. Loopback,
// unspecified, multicast and link-local addresses cannot identify this public
// service-check path (net.IP also has no zone for scoped IPv6 addresses).
// Validation performs local enumeration/bind only, not a reachability probe.
func ValidateSourceIP(ip net.IP) error {
	if ip.To16() == nil || !ip.IsGlobalUnicast() {
		return fmt.Errorf("source IP must be a non-loopback, non-link-local unicast address")
	}
	network := "udp6"
	if v4 := ip.To4(); v4 != nil {
		ip, network = v4, "udp4"
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("enumerate local source interfaces: %w", err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			return fmt.Errorf("enumerate source addresses on %s: %w", iface.Name, err)
		}
		for _, address := range addresses {
			var local net.IP
			switch address := address.(type) {
			case *net.IPNet:
				local = address.IP
			case *net.IPAddr:
				local = address.IP
			}
			if !ip.Equal(local) {
				continue
			}
			// Binding also rejects addresses the OS cannot currently use (for
			// example an IPv6 address still undergoing duplicate detection).
			// There is no remote peer and no packet is written.
			socket, err := net.ListenUDP(network, &net.UDPAddr{IP: ip})
			if err != nil {
				return fmt.Errorf("source IP %s is not locally bindable: %w", ip, err)
			}
			socket.Close()
			return nil
		}
	}
	return fmt.Errorf("source IP %s is not assigned to an active non-loopback local interface", ip)
}
