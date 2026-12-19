// Package k8s_gateway adds Kubernetes address records behind CoreDNS's file plugin.
package k8s_gateway

import (
	"context"
	"strings"

	"github.com/coredns/coredns/plugin"
	"github.com/miekg/dns"
)

type gateway struct {
	Next   plugin.Handler
	zones  plugin.Zones
	ttl    uint32
	mname  string
	rname  string
	source *source
}

func (*gateway) Name() string { return "k8s_gateway" }

func (g *gateway) ServeDNS(ctx context.Context, w dns.ResponseWriter, r *dns.Msg) (int, error) {
	if r.Opcode != dns.OpcodeQuery || len(r.Question) != 1 || r.IsTsig() != nil {
		return plugin.NextOrFailure(g.Name(), g.Next, ctx, w, r)
	}

	q := r.Question[0]
	name := strings.ToLower(q.Name)
	zone := g.zones.Matches(name)
	if q.Qclass != dns.ClassINET || zone == "" {
		return plugin.NextOrFailure(g.Name(), g.Next, ctx, w, r)
	}
	if !g.source.hasSynced() {
		return dns.RcodeServerFailure, nil
	}

	reply := new(dns.Msg)
	reply.SetReply(r)
	reply.Authoritative = g.mname != "" && g.rname != ""

	ips, cname := g.source.lookup(name)
	if cname != "" && (q.Qtype == dns.TypeA || q.Qtype == dns.TypeAAAA || q.Qtype == dns.TypeCNAME) {
		reply.Answer = append(reply.Answer, &dns.CNAME{
			Hdr:    dns.RR_Header{Name: q.Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: g.ttl},
			Target: cname,
		})
	}
	for _, ip := range ips {
		hdr := dns.RR_Header{Name: q.Name, Rrtype: q.Qtype, Class: dns.ClassINET, Ttl: g.ttl}
		if q.Qtype == dns.TypeA && ip.Is4() {
			reply.Answer = append(reply.Answer, &dns.A{Hdr: hdr, A: ip.AsSlice()})
		} else if q.Qtype == dns.TypeAAAA && ip.Is6() {
			reply.Answer = append(reply.Answer, &dns.AAAA{Hdr: hdr, AAAA: ip.AsSlice()})
		}
	}

	if len(reply.Answer) == 0 {
		if len(ips) == 0 && cname == "" {
			reply.Rcode = dns.RcodeNameError
		}
		if reply.Authoritative {
			reply.Ns = []dns.RR{&dns.SOA{
				Hdr: dns.RR_Header{Name: zone, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: g.ttl},
				Ns:  g.mname, Mbox: g.rname,
				Serial: 1, Refresh: 3600, Retry: 600, Expire: 86400, Minttl: g.ttl,
			}}
		}
	}

	if err := w.WriteMsg(reply); err != nil {
		return dns.RcodeServerFailure, err
	}
	return dns.RcodeSuccess, nil
}
