package k8s_gateway

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coredns/coredns/plugin"
	"github.com/coredns/coredns/plugin/pkg/dnstest"
	"github.com/coredns/coredns/plugin/test"
	"github.com/miekg/dns"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayfake "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned/fake"
)

const testTimeout = 5 * time.Second

func ingressObject(name string, hosts, ips []string) *networkingv1.Ingress {
	obj := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
	for _, host := range hosts {
		obj.Spec.Rules = append(obj.Spec.Rules, networkingv1.IngressRule{Host: host})
	}
	for _, ip := range ips {
		obj.Status.LoadBalancer.Ingress = append(obj.Status.LoadBalancer.Ingress, networkingv1.IngressLoadBalancerIngress{IP: ip})
	}
	return obj
}

func gatewayObject(name string, hosts, ips []string) *gatewayv1.Gateway {
	obj := &gatewayv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
	for _, host := range hosts {
		obj.Spec.Listeners = append(obj.Spec.Listeners, gatewayv1.Listener{Hostname: ptr.To(gatewayv1.Hostname(host))})
	}
	for _, ip := range ips {
		obj.Status.Addresses = append(obj.Status.Addresses, gatewayv1.GatewayStatusAddress{Value: ip})
	}
	return obj
}

func ingressHostnameObject(name string, hosts, targets []string) *networkingv1.Ingress {
	obj := ingressObject(name, hosts, nil)
	for _, target := range targets {
		obj.Status.LoadBalancer.Ingress = append(obj.Status.LoadBalancer.Ingress, networkingv1.IngressLoadBalancerIngress{Hostname: target})
	}
	return obj
}

func gatewayHostnameObject(name string, hosts, targets []string) *gatewayv1.Gateway {
	obj := gatewayObject(name, hosts, nil)
	for _, target := range targets {
		obj.Status.Addresses = append(obj.Status.Addresses, gatewayv1.GatewayStatusAddress{Type: ptr.To(gatewayv1.HostnameAddressType), Value: target})
	}
	return obj
}

type fakeClients struct {
	kube     *kubefake.Clientset
	gateways *gatewayfake.Clientset
}

func fakeSource(t *testing.T, objects ...runtime.Object) (*source, fakeClients) {
	t.Helper()
	clients := fakeClients{kube: kubefake.NewSimpleClientset(), gateways: gatewayfake.NewSimpleClientset()}
	for _, obj := range objects {
		switch obj := obj.(type) {
		case *networkingv1.Ingress:
			if _, err := clients.kube.NetworkingV1().Ingresses(obj.Namespace).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		case *gatewayv1.Gateway:
			if _, err := clients.gateways.GatewayV1().Gateways(obj.Namespace).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("unsupported fixture type %T", obj)
		}
	}
	s, err := newSource(clients.kube, clients.gateways, []string{"Ingress", "Gateway"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.stop() })
	return s, clients
}

func lookupStrings(s *source, name string) []string {
	var result []string
	ips, _ := s.lookup(name)
	for _, ip := range ips {
		result = append(result, ip.String())
	}
	return result
}

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for informer update")
}

func TestIngressWatchLifecycle(t *testing.T) {
	s, clients := fakeSource(t)
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	api := clients.kube.NetworkingV1().Ingresses("other-namespace")
	obj := ingressObject("app", []string{"APP.EXAMPLE.ORG"}, []string{"192.0.2.1", "192.0.2.1", "2001:db8::1", "invalid"})
	obj.Namespace = "other-namespace"
	obj, err := api.Create(context.Background(), obj, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return reflect.DeepEqual(lookupStrings(s, "app.example.org."), []string{"192.0.2.1", "2001:db8::1"})
	})
	obj.Spec.Rules = []networkingv1.IngressRule{{Host: "new.example.org."}}
	obj, err = api.Update(context.Background(), obj, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return len(lookupStrings(s, "app.example.org.")) == 0 && len(lookupStrings(s, "new.example.org.")) == 2
	})
	obj.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{IP: "192.0.2.3"}}
	if _, err := api.UpdateStatus(context.Background(), obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return reflect.DeepEqual(lookupStrings(s, "new.example.org."), []string{"192.0.2.3"})
	})
	obj.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{Hostname: "LB.Example.NET"}}
	if _, err := api.UpdateStatus(context.Background(), obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		ips, cname := s.lookup("new.example.org.")
		return len(ips) == 0 && cname == "lb.example.net."
	})
	if err := api.Delete(context.Background(), "app", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		ips, cname := s.lookup("new.example.org.")
		return len(ips) == 0 && cname == ""
	})
}

func TestGatewayWatchLifecycle(t *testing.T) {
	s, clients := fakeSource(t)
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	api := clients.gateways.GatewayV1().Gateways("other-namespace")
	obj := gatewayObject("app", []string{"APP.EXAMPLE.ORG"}, []string{"192.0.2.1", "192.0.2.1", "2001:db8::1", "invalid"})
	obj.Namespace = "other-namespace"
	obj, err := api.Create(context.Background(), obj, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return reflect.DeepEqual(lookupStrings(s, "app.example.org."), []string{"192.0.2.1", "2001:db8::1"})
	})
	obj.Spec.Listeners = []gatewayv1.Listener{{Hostname: ptr.To(gatewayv1.Hostname("new.example.org."))}}
	obj, err = api.Update(context.Background(), obj, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return len(lookupStrings(s, "app.example.org.")) == 0 && len(lookupStrings(s, "new.example.org.")) == 2
	})
	obj.Status.Addresses = []gatewayv1.GatewayStatusAddress{{Value: "192.0.2.3"}}
	if _, err := api.UpdateStatus(context.Background(), obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return reflect.DeepEqual(lookupStrings(s, "new.example.org."), []string{"192.0.2.3"})
	})
	obj.Status.Addresses = []gatewayv1.GatewayStatusAddress{{Type: ptr.To(gatewayv1.HostnameAddressType), Value: "LB.Example.NET"}}
	if _, err := api.UpdateStatus(context.Background(), obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		ips, cname := s.lookup("new.example.org.")
		return len(ips) == 0 && cname == "lb.example.net."
	})
	if err := api.Delete(context.Background(), "app", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		ips, cname := s.lookup("new.example.org.")
		return len(ips) == 0 && cname == ""
	})
}

func TestLookupUsesCache(t *testing.T) {
	s, clients := fakeSource(t)
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	clients.kube.ClearActions()
	clients.gateways.ClearActions()
	s.lookup("missing.example.org.")
	if len(clients.kube.Actions()) != 0 || len(clients.gateways.Actions()) != 0 {
		t.Fatal("lookup called Kubernetes")
	}
}

func TestResourceExtraction(t *testing.T) {
	hosts := []string{"", "*.example.org", "App.Example.org", "app2.example.org."}
	ips := []string{"not-an-ip", "2001:db8::1", "::ffff:192.0.2.1", "fe80::1%eth0", "192.0.2.0/24"}
	for _, obj := range []runtime.Object{ingressObject("test", hosts, ips), gatewayObject("test", hosts, ips)} {
		t.Run(fmt.Sprintf("%T", obj), func(t *testing.T) {
			if got := hostnames(obj); !reflect.DeepEqual(got, []string{"app.example.org.", "app2.example.org."}) {
				t.Fatalf("unexpected hostnames: %v", got)
			}
			ips, _ := addresses(obj)
			if len(ips) != 2 || ips[0].String() != "2001:db8::1" || ips[1].String() != "192.0.2.1" {
				t.Fatalf("unexpected IPs: %v", ips)
			}
		})
	}
	obj := gatewayObject("test", nil, nil)
	obj.Spec.Listeners = []gatewayv1.Listener{{}} // An omitted hostname produces no record.
	obj.Status.Addresses = []gatewayv1.GatewayStatusAddress{
		{Type: ptr.To(gatewayv1.HostnameAddressType), Value: "lb.example.org"},
		{Type: ptr.To(gatewayv1.NamedAddressType), Value: "192.0.2.1"},
		{Type: ptr.To(gatewayv1.IPAddressType), Value: "192.0.2.2"},
		{Value: "192.0.2.3"},
	}
	if got := hostnames(obj); len(got) != 0 {
		t.Fatalf("unexpected Gateway hostnames: %v", got)
	}
	if got, targets := addresses(obj); len(got) != 2 || got[0].String() != "192.0.2.2" || got[1].String() != "192.0.2.3" || !reflect.DeepEqual(targets, []string{"lb.example.org."}) {
		t.Fatalf("unexpected Gateway status addresses: %v, %v", got, targets)
	}
	ingress := ingressObject("test", nil, nil)
	ingress.Status.LoadBalancer.Ingress = []networkingv1.IngressLoadBalancerIngress{{Hostname: "lb.example.org"}}
	if got, targets := addresses(ingress); len(got) != 0 || !reflect.DeepEqual(targets, []string{"lb.example.org."}) {
		t.Fatalf("unexpected Ingress status addresses: %v, %v", got, targets)
	}
}

func TestInitialSyncRecovery(t *testing.T) {
	s, clients := fakeSource(t,
		ingressObject("app", []string{"app.example.org"}, []string{"192.0.2.1"}),
		gatewayObject("gateway", []string{"gateway.example.org"}, []string{"192.0.2.2"}),
	)
	var available atomic.Bool
	unavailable := func(clienttesting.Action) (bool, runtime.Object, error) {
		if !available.Load() {
			return true, nil, fmt.Errorf("API unavailable")
		}
		return false, nil, nil
	}
	clients.kube.PrependReactor("list", "*", unavailable)
	clients.gateways.PrependReactor("list", "*", unavailable)
	if err := s.start(50 * time.Millisecond); err != nil {
		t.Fatalf("API outage prevented startup: %v", err)
	}
	if s.hasSynced() {
		t.Fatal("cache reported synchronized while API was unavailable")
	}
	g := &gateway{source: s, ttl: 60, zones: plugin.Zones{"example.org."}}
	r := new(dns.Msg)
	r.SetQuestion("app.example.org.", dns.TypeA)
	w := dnstest.NewRecorder(&test.ResponseWriter{})
	if code, err := g.ServeDNS(context.Background(), w, r); err != nil || code != dns.RcodeServerFailure || w.Msg != nil {
		t.Fatalf("expected SERVFAIL until initial sync; got code=%d, err=%v, reply=%v", code, err, w.Msg)
	}
	available.Store(true)
	eventually(t, s.hasSynced)
	for _, name := range []string{"app.example.org.", "gateway.example.org."} {
		m := query(t, g, name, dns.TypeA)
		if m.Rcode != dns.RcodeSuccess || len(m.Answer) != 1 {
			t.Fatalf("cache did not recover without restarting: %s", m)
		}
	}
}

func TestSelectedResources(t *testing.T) {
	for _, kind := range []string{"Ingress", "Gateway"} {
		t.Run(kind, func(t *testing.T) {
			_, clients := fakeSource(t)
			s, err := newSource(clients.kube, clients.gateways, []string{kind})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.stop() })
			if err := s.start(testTimeout); err != nil {
				t.Fatal(err)
			}
			if kind == "Ingress" && len(clients.gateways.Actions()) != 0 {
				t.Fatal("watched disabled Gateway resource")
			}
			if kind == "Gateway" && len(clients.kube.Actions()) != 0 {
				t.Fatal("watched disabled Ingress resource")
			}
		})
	}
}
