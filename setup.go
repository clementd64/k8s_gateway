package k8s_gateway

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/coredns/caddy"
	"github.com/coredns/coredns/core/dnsserver"
	"github.com/coredns/coredns/plugin"
	"github.com/miekg/dns"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	gatewayclient "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"
)

func init() { plugin.Register("k8s_gateway", setup) }

type config struct {
	zones      plugin.Zones
	ttl        uint32
	kinds      []string
	kubeconfig string
	mname      string
	rname      string
}

func setup(c *caddy.Controller) error {
	cfg, err := parse(c)
	if err != nil {
		return plugin.Error("k8s_gateway", err)
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = cfg.kubeconfig
	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return plugin.Error("k8s_gateway", err)
	}
	kube, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return plugin.Error("k8s_gateway", err)
	}
	gateways, err := gatewayclient.NewForConfig(restConfig)
	if err != nil {
		return plugin.Error("k8s_gateway", err)
	}
	source, err := newSource(kube, gateways, cfg.kinds)
	if err != nil {
		return plugin.Error("k8s_gateway", err)
	}
	c.OnStartup(func() error { return source.start(30 * time.Second) })
	c.OnShutdown(source.stop)
	dnsserver.GetConfig(c).AddPlugin(func(next plugin.Handler) plugin.Handler {
		return &gateway{Next: next, zones: cfg.zones, ttl: cfg.ttl, mname: cfg.mname, rname: cfg.rname, source: source}
	})
	return nil
}

func parse(c *caddy.Controller) (config, error) {
	cfg := config{ttl: 60, kinds: []string{"Ingress", "Gateway"}}
	for c.Next() {
		if cfg.zones != nil {
			return cfg, plugin.ErrOnce
		}
		zones := c.RemainingArgs()
		if len(zones) == 0 {
			return cfg, c.ArgErr()
		}
		for _, zone := range zones {
			zone = strings.ToLower(dns.Fqdn(zone))
			if _, ok := dns.IsDomainName(zone); !ok || strings.Contains(zone, "*") {
				return cfg, fmt.Errorf("invalid zone %q", zone)
			}
			cfg.zones = append(cfg.zones, zone)
		}
		seen := map[string]bool{}
		for c.NextBlock() {
			option := c.Val()
			if seen[option] {
				return cfg, fmt.Errorf("duplicate option %q", option)
			}
			seen[option] = true
			args := c.RemainingArgs()
			switch option {
			case "mname", "rname":
				if len(args) != 1 {
					return cfg, c.ArgErr()
				}
				name := strings.ToLower(dns.Fqdn(args[0]))
				if _, ok := dns.IsDomainName(name); !ok || strings.Contains(name, "*") {
					return cfg, fmt.Errorf("invalid %s %q", option, args[0])
				}
				if option == "mname" {
					cfg.mname = name
				} else {
					cfg.rname = name
				}
			case "ttl":
				if len(args) != 1 {
					return cfg, c.ArgErr()
				}
				ttl, err := strconv.ParseUint(args[0], 10, 32)
				if err != nil {
					return cfg, fmt.Errorf("invalid TTL %q: %w", args[0], err)
				}
				cfg.ttl = uint32(ttl)
			case "resources":
				if len(args) == 0 {
					return cfg, c.ArgErr()
				}
				selected := map[string]bool{}
				for _, kind := range args {
					if (kind != "Ingress" && kind != "Gateway") || selected[kind] {
						return cfg, fmt.Errorf("invalid or duplicate resource %q; use Ingress and/or Gateway", kind)
					}
					selected[kind] = true
				}
				cfg.kinds = args
			case "kubeconfig":
				if len(args) != 1 {
					return cfg, c.ArgErr()
				}
				cfg.kubeconfig = args[0]
			default:
				return cfg, fmt.Errorf("unknown option %q", option)
			}
		}
	}
	if (cfg.mname == "") != (cfg.rname == "") {
		return cfg, fmt.Errorf("mname and rname must be provided together")
	}
	return cfg, nil
}
