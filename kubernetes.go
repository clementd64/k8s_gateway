package k8s_gateway

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	clog "github.com/coredns/coredns/plugin/pkg/log"
	"github.com/miekg/dns"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayclient "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"
	gatewayinformers "sigs.k8s.io/gateway-api/pkg/client/informers/externalversions"
)

var log = clog.NewWithPlugin("k8s_gateway")

type informerFactory interface {
	StartWithContext(context.Context)
	WaitForCacheSyncWithContext(context.Context) cache.SyncResult
	Shutdown()
}

type source struct {
	factories []informerFactory
	informers map[string]cache.SharedIndexInformer
	cancel    context.CancelFunc
}

func newSource(kube kubernetes.Interface, gateways gatewayclient.Interface, kinds []string) (*source, error) {
	kubeFactory := informers.NewSharedInformerFactory(kube, 0)
	gatewayFactory := gatewayinformers.NewSharedInformerFactory(gateways, 0)
	s := &source{
		factories: []informerFactory{kubeFactory, gatewayFactory},
		informers: make(map[string]cache.SharedIndexInformer),
	}
	indexers := cache.Indexers{"hostname": func(obj interface{}) ([]string, error) {
		return hostnames(obj), nil
	}}
	for _, kind := range kinds {
		switch kind {
		case "Ingress":
			s.informers[kind] = kubeFactory.Networking().V1().Ingresses().Informer()
		case "Gateway":
			s.informers[kind] = gatewayFactory.Gateway().V1().Gateways().Informer()
		}
		if err := s.informers[kind].AddIndexers(indexers); err != nil {
			return nil, fmt.Errorf("index %s hostnames: %w", kind, err)
		}
	}
	return s, nil
}

func (s *source) start(timeout time.Duration) error {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	for _, factory := range s.factories {
		factory.StartWithContext(ctx)
	}
	syncCtx, syncCancel := context.WithTimeout(ctx, timeout)
	defer syncCancel()
	for _, factory := range s.factories {
		if err := factory.WaitForCacheSyncWithContext(syncCtx).AsError(); err != nil {
			log.Warningf("Initial Kubernetes cache sync failed; continuing startup and retrying in the background: %v", err)
			return nil
		}
	}
	return nil
}

func (s *source) hasSynced() bool {
	for _, informer := range s.informers {
		if !informer.HasSynced() {
			return false
		}
	}
	return true
}

func (s *source) stop() error {
	if s.cancel != nil {
		s.cancel()
	}
	for _, factory := range s.factories {
		factory.Shutdown()
	}
	return nil
}

func (s *source) lookup(name string) ([]netip.Addr, string) {
	unique := map[netip.Addr]struct{}{}
	var cname string
	for _, informer := range s.informers {
		objects, _ := informer.GetIndexer().ByIndex("hostname", name)
		for _, obj := range objects {
			ips, targets := addresses(obj)
			for _, ip := range ips {
				unique[ip] = struct{}{}
			}
			for _, target := range targets {
				if target != name && (cname == "" || target < cname) {
					cname = target
				}
			}
		}
	}
	ips := make([]netip.Addr, 0, len(unique))
	for ip := range unique {
		ips = append(ips, ip)
	}
	slices.SortFunc(ips, netip.Addr.Compare)
	// A name cannot have both address records and a CNAME, or multiple CNAMEs.
	if len(ips) != 0 {
		cname = ""
	}
	return ips, cname
}

func hostnames(obj interface{}) []string {
	var names []string
	switch obj := obj.(type) {
	case *networkingv1.Ingress:
		for _, rule := range obj.Spec.Rules {
			names = append(names, rule.Host)
		}
	case *gatewayv1.Gateway:
		for _, listener := range obj.Spec.Listeners {
			if listener.Hostname != nil {
				names = append(names, string(*listener.Hostname))
			}
		}
	}
	valid := names[:0]
	for _, name := range names {
		if name == "" || strings.Contains(name, "*") {
			continue
		}
		name = strings.ToLower(dns.Fqdn(name))
		if _, ok := dns.IsDomainName(name); ok {
			valid = append(valid, name)
		}
	}
	return valid
}

func addresses(obj interface{}) ([]netip.Addr, []string) {
	var ips []netip.Addr
	var targets []string
	add := func(value string) {
		if ip, err := netip.ParseAddr(value); err == nil && ip.Zone() == "" {
			ips = append(ips, ip.Unmap())
		}
	}
	addHostname := func(value string) {
		if value == "" || strings.Contains(value, "*") {
			return
		}
		name := strings.ToLower(dns.Fqdn(value))
		if _, ok := dns.IsDomainName(name); ok {
			targets = append(targets, name)
		}
	}
	switch obj := obj.(type) {
	case *networkingv1.Ingress:
		for _, address := range obj.Status.LoadBalancer.Ingress {
			add(address.IP)
			addHostname(address.Hostname)
		}
	case *gatewayv1.Gateway:
		for _, address := range obj.Status.Addresses {
			if address.Type == nil || *address.Type == gatewayv1.IPAddressType {
				add(address.Value)
			} else if *address.Type == gatewayv1.HostnameAddressType {
				addHostname(address.Value)
			}
		}
	}
	return ips, targets
}
