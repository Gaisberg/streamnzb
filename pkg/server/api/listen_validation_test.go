package api

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"

	"streamnzb/pkg/core/config"
)

// unbindableHost is reserved for documentation (RFC 5737), so no machine has it.
const unbindableHost = "192.0.2.77"

func TestValidateBindHost(t *testing.T) {
	// Real DNS can resolve any name, even a made-up one, to this machine.
	names := map[string]string{"this-machine": "127.0.0.1", "other-machine": unbindableHost}
	realLookup := lookupBindHost
	t.Cleanup(func() { lookupBindHost = realLookup })
	lookupBindHost = func(_ context.Context, host string) ([]net.IPAddr, error) {
		if ip, ok := names[host]; ok {
			return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}

	for _, host := range []string{"", "0.0.0.0", "127.0.0.1", "::", "this-machine"} {
		if msg := validateBindHost(host); msg != "" {
			t.Errorf("%q should be accepted, got %q", host, msg)
		}
	}
	// "a" is what got saved in the field: a name that is no address of this
	// machine, so the proxy could never bind it.
	for _, host := range []string{"a", unbindableHost, "other-machine", "not a host"} {
		if msg := validateBindHost(host); msg == "" {
			t.Errorf("%q should be refused", host)
		}
	}
}

func TestValidatePort(t *testing.T) {
	for _, port := range []int{1, 1119, 65535} {
		if msg := validatePort(port); msg != "" {
			t.Errorf("%d should be accepted, got %q", port, msg)
		}
	}
	for _, port := range []int{0, -1, 65536} {
		if msg := validatePort(port); msg == "" {
			t.Errorf("%d should be refused", port)
		}
	}
}

// Saving the proxy onto a port something else holds used to succeed and leave
// "enabled but not listening"; the save is refused with the bind error now.
func TestValidateConfigRefusesProxyPortInUse(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port

	s := &Server{}
	current := &config.Config{ProxyEnabled: true, ProxyHost: "127.0.0.1", ProxyPort: 1119}
	next := &config.Config{ProxyEnabled: true, ProxyHost: "127.0.0.1", ProxyPort: port}
	body, _ := json.Marshal(map[string]interface{}{"proxy_port": port})
	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if !strings.Contains(errs["proxy_port"], "Cannot listen") {
		t.Fatalf("expected a bind refusal, got %v", errs)
	}

	// The same patch with the proxy off saves: nothing will bind it.
	current.ProxyEnabled, next.ProxyEnabled = false, false
	if errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next)); len(errs) != 0 {
		t.Fatalf("disabled proxy must not be probed, got %v", errs)
	}
}

func TestValidateConfigRefusesUnbindableProxyHost(t *testing.T) {
	s := &Server{}
	current := &config.Config{ProxyEnabled: true, ProxyHost: "0.0.0.0", ProxyPort: 1119}
	next := &config.Config{ProxyEnabled: true, ProxyHost: unbindableHost, ProxyPort: 1119}
	body, _ := json.Marshal(map[string]interface{}{"proxy_host": unbindableHost})
	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if errs["proxy_host"] == "" {
		t.Fatalf("expected proxy_host to be refused, got %v", errs)
	}

	// A disabled proxy's host is not checked until it is switched on.
	current.ProxyEnabled, next.ProxyEnabled = false, false
	if errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next)); len(errs) != 0 {
		t.Fatalf("disabled proxy must not be validated, got %v", errs)
	}
	enabling := *next
	enabling.ProxyEnabled = true
	body, _ = json.Marshal(map[string]interface{}{"proxy_enabled": true})
	if errs := s.validateConfigWithPlan(&enabling, validationPlanFromPatch(body, next, &enabling)); errs["proxy_host"] == "" {
		t.Fatalf("switching the proxy on must check its host, got %v", errs)
	}
}

// A patch touching providers and the proxy at once runs the provider dials in
// goroutines while the listener checks report; both must go through the
// locked writer (go test -race in CI catches a regression).
func TestValidateConfigListenerAndProviderErrorsTogether(t *testing.T) {
	enabled := true
	s := &Server{}
	current := &config.Config{ProxyEnabled: true, ProxyHost: "0.0.0.0", ProxyPort: 1119}
	next := &config.Config{
		ProxyEnabled: true, ProxyHost: unbindableHost, ProxyPort: 1119,
		Providers: []config.Provider{{Enabled: &enabled, Name: "Broken"}},
	}
	body, _ := json.Marshal(map[string]interface{}{"proxy_host": unbindableHost, "providers": next.Providers})
	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if errs["proxy_host"] == "" || errs["providers.0.host"] == "" {
		t.Fatalf("expected both errors, got %v", errs)
	}
}

// A negative connection count passed the save (the dial uses its own
// one-connection pool) and then panicked the pool constructor on reload and
// on every restart after. It is refused with the field it belongs to.
func TestValidateConfigRefusesProviderConnectionsOutOfRange(t *testing.T) {
	disabled := false
	s := &Server{}
	for _, conns := range []int{-5, 0, 1001} {
		next := &config.Config{Providers: []config.Provider{{Enabled: &disabled, Name: "P", Host: "news.example", Connections: conns}}}
		body, _ := json.Marshal(map[string]interface{}{"providers": next.Providers})
		errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, &config.Config{}, next))
		if errs["providers.0.connections"] == "" {
			t.Errorf("connections %d should be refused, got %v", conns, errs)
		}
	}
}

// Admin status is a name comparison, so an admin renamed to an existing
// stream's name would hand that stream's token — often sitting in a device's
// addon URL — full admin rights.
func TestValidateConfigRefusesAdminNameOfAStream(t *testing.T) {
	s := &Server{}
	current := &config.Config{AdminUsername: "admin", Streams: map[string]*config.StreamEntry{"living-room": {}}}
	for _, name := range []string{"living-room", "Living-Room"} {
		next := *current
		next.AdminUsername = name
		body, _ := json.Marshal(map[string]interface{}{"admin_username": name})
		if errs := s.validateConfigWithPlan(&next, validationPlanFromPatch(body, current, &next)); errs["admin_username"] == "" {
			t.Errorf("admin name %q matches a stream and must be refused, got %v", name, errs)
		}
	}
	next := *current
	next.AdminUsername = "boss"
	body, _ := json.Marshal(map[string]interface{}{"admin_username": "boss"})
	if errs := s.validateConfigWithPlan(&next, validationPlanFromPatch(body, current, &next)); len(errs) != 0 {
		t.Fatalf("a free name must be accepted, got %v", errs)
	}
}

// A list that shrank used to skip validation entirely, so replacing [A,B]
// with a new [C] saved C unchecked. The new entry is checked; a pure delete
// still checks nothing (an old malformed date on a survivor cannot block it).
func TestValidateConfigShrinkingProviderListStillChecksNewEntries(t *testing.T) {
	enabled := true
	s := &Server{}
	a := config.Provider{Enabled: &enabled, Name: "A", Host: "a.example", Connections: 10, SubscriptionExpiresAt: "not-a-date"}
	b := config.Provider{Enabled: &enabled, Name: "B", Host: "b.example", Connections: 10}
	current := &config.Config{Providers: []config.Provider{a, b}}

	replaced := &config.Config{Providers: []config.Provider{{Enabled: &enabled, Name: "C", Connections: -1}}}
	body, _ := json.Marshal(map[string]interface{}{"providers": replaced.Providers})
	errs := s.validateConfigWithPlan(replaced, validationPlanFromPatch(body, current, replaced))
	if errs["providers.0.connections"] == "" || errs["providers.0.host"] == "" {
		t.Fatalf("the new entry must be validated, got %v", errs)
	}

	deleted := &config.Config{Providers: []config.Provider{a}}
	body, _ = json.Marshal(map[string]interface{}{"providers": deleted.Providers})
	if errs := s.validateConfigWithPlan(deleted, validationPlanFromPatch(body, current, deleted)); len(errs) != 0 {
		t.Fatalf("deleting B must not validate the untouched A, got %v", errs)
	}
}
