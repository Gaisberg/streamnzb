package api

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Listener settings (the NNTP proxy and the NFS export) used to be saved
// unchecked: a typo in the bind host or a port already taken was accepted,
// and the only sign was "enabled but not listening" after the reload. These
// checks refuse such a save with the reason instead.

const bindHostLookupTimeout = 2 * time.Second

// validatePort checks a TCP port is in range. It returns the complaint, or "".
func validatePort(port int) string {
	if port < 1 || port > 65535 {
		return "Port must be between 1 and 65535"
	}
	return ""
}

// lookupBindHost resolves a bind host's name. A variable so tests don't depend
// on the DNS of the machine running them.
var lookupBindHost = net.DefaultResolver.LookupIPAddr

// validateBindHost checks a listener's bind host is something this machine can
// bind: empty or an unspecified address (every interface), a loopback, or an
// address — literal or resolved from a name — assigned to a local interface.
func validateBindHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), bindHostLookupTimeout)
		defer cancel()
		addrs, err := lookupBindHost(ctx, host)
		if err != nil || len(addrs) == 0 {
			return fmt.Sprintf("%q is not an IP address or a name this machine can resolve. Use 0.0.0.0 to listen on every interface", host)
		}
		for _, addr := range addrs {
			ips = append(ips, addr.IP)
		}
	}
	local := localAddresses()
	for _, ip := range ips {
		if ip.IsUnspecified() || ip.IsLoopback() || local[ip.String()] {
			return ""
		}
	}
	return fmt.Sprintf("%q is not an address of this machine, so nothing can listen on it. Use 0.0.0.0 to listen on every interface", host)
}

func localAddresses() map[string]bool {
	out := map[string]bool{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok {
			out[ipNet.IP.String()] = true
		}
	}
	return out
}

// probeListen binds host:port and lets go at once, to learn whether the real
// listener will be able to. It surfaces "address already in use" and
// "permission denied" (a port below 1024 without root) at save time.
func probeListen(host string, port int) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(strings.TrimSpace(host), strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return ln.Close()
}

// listenerCheck validates one listener's host and port, reporting through
// setErr under the given keys (setErr is the validator's locked writer: other
// checks run concurrently). A disabled listener is not checked: nothing binds it, and its
// leftovers must not refuse unrelated saves — switching it on checks it. probe
// says whether to try binding: only when the listener will run on a port it
// does not already hold, since a running listener would otherwise refuse its
// own unchanged port.
func listenerCheck(setErr func(key, msg string), hostKey, portKey, host string, port int, enabled, probe bool) {
	if !enabled {
		return
	}
	if msg := validatePort(port); msg != "" {
		setErr(portKey, msg)
		return
	}
	if msg := validateBindHost(host); msg != "" {
		setErr(hostKey, msg)
		return
	}
	if probe {
		if err := probeListen(host, port); err != nil {
			setErr(portKey, fmt.Sprintf("Cannot listen on port %d: %v", port, err))
		}
	}
}
