package k8s_gateway

import (
	"reflect"
	"testing"

	"github.com/coredns/caddy"
	"github.com/coredns/coredns/plugin"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  config
	}{
		{"k8s_gateway Example.ORG", config{zones: plugin.Zones{"example.org."}, ttl: 60, kinds: []string{"Ingress", "Gateway"}}},
		{"k8s_gateway example.org example.net {\n ttl 0\n resources Gateway\n kubeconfig /tmp/config\n}", config{zones: plugin.Zones{"example.org.", "example.net."}, ttl: 0, kinds: []string{"Gateway"}, kubeconfig: "/tmp/config"}},
		{"k8s_gateway . {\n ttl 4294967295\n resources Ingress\n}", config{zones: plugin.Zones{"."}, ttl: 4294967295, kinds: []string{"Ingress"}}},
		{"k8s_gateway example.org {\n mname NS.Example.NET\n rname Hostmaster.Example.NET.\n}", config{zones: plugin.Zones{"example.org."}, ttl: 60, kinds: []string{"Ingress", "Gateway"}, mname: "ns.example.net.", rname: "hostmaster.example.net."}},
	} {
		got, err := parse(caddy.NewTestController("dns", tc.input))
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("parse %q: got %#v, %v; want %#v", tc.input, got, err, tc.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, input := range []string{
		"k8s_gateway",
		"k8s_gateway *.example.org",
		"k8s_gateway bad..example.org",
		"k8s_gateway example.org\nk8s_gateway example.net",
		"k8s_gateway example.org {\n ttl\n}",
		"k8s_gateway example.org {\n ttl -1\n}",
		"k8s_gateway example.org {\n ttl 4294967296\n}",
		"k8s_gateway example.org {\n ttl 60\n ttl 30\n}",
		"k8s_gateway example.org {\n resources\n}",
		"k8s_gateway example.org {\n resources Service\n}",
		"k8s_gateway example.org {\n resources HTTPRoute\n}",
		"k8s_gateway example.org {\n resources Ingress Ingress\n}",
		"k8s_gateway example.org {\n kubeconfig\n}",
		"k8s_gateway example.org {\n kubeconfig a b\n}",
		"k8s_gateway example.org {\n fallthrough\n}",
		"k8s_gateway example.org {\n mname ns.example.org\n}",
		"k8s_gateway example.org {\n rname hostmaster.example.org\n}",
		"k8s_gateway example.org {\n mname\n}",
		"k8s_gateway example.org {\n rname a b\n}",
		"k8s_gateway example.org {\n mname bad..example.org\n rname hostmaster.example.org\n}",
		"k8s_gateway example.org {\n mname ns.example.org\n rname *.example.org\n}",
		"k8s_gateway example.org {\n mname ns.example.org\n mname other.example.org\n rname hostmaster.example.org\n}",
	} {
		t.Run(input, func(t *testing.T) {
			if _, err := parse(caddy.NewTestController("dns", input)); err == nil {
				t.Fatal("expected configuration error")
			}
		})
	}
}
