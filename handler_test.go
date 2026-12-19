package k8s_gateway

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/coredns/coredns/plugin"
	"github.com/coredns/coredns/plugin/file"
	"github.com/coredns/coredns/plugin/pkg/dnstest"
	"github.com/coredns/coredns/plugin/test"
	"github.com/miekg/dns"
)

const zoneData = `$ORIGIN example.org.
@ 3600 IN SOA ns.example.org. hostmaster.example.org. 2026121901 3600 600 86400 60
@ 3600 IN NS ns.example.org.
ns 60 IN A 192.0.2.53
static 60 IN A 192.0.2.10
alias 60 IN CNAME static.example.org.
broken-alias 60 IN CNAME missing.example.org.
text 60 IN TXT "file wins"
delegated 60 IN NS ns.child.example.org.
`

func fileHandler(t *testing.T) *file.File {
	t.Helper()
	z, err := file.Parse(strings.NewReader(zoneData), "example.org.", "test-zone", -1)
	if err != nil {
		t.Fatal(err)
	}
	return &file.File{Zones: file.Zones{Names: []string{"example.org."}, Z: map[string]*file.Zone{"example.org.": z}}}
}

func query(t *testing.T, h plugin.Handler, name string, typ uint16) *dns.Msg {
	t.Helper()
	r := new(dns.Msg)
	r.SetQuestion(name, typ)
	w := dnstest.NewRecorder(&test.ResponseWriter{})
	_, err := h.ServeDNS(context.Background(), w, r)
	if err != nil {
		t.Fatal(err)
	}
	if w.Msg == nil {
		t.Fatal("no DNS response written")
	}
	return w.Msg
}

func TestFileFallback(t *testing.T) {
	s, _ := fakeSource(t,
		ingressObject("ingress", []string{"app.example.org", "static.example.org", "alias.example.org", "broken-alias.example.org", "text.example.org", "delegated.example.org", "v4.example.org", "app.other.org"}, []string{"192.0.2.20"}),
		gatewayObject("gateway", []string{"app.example.org"}, []string{"192.0.2.20", "192.0.2.21", "2001:db8::20"}),
	)
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	g := &gateway{zones: plugin.Zones{"example.org."}, ttl: 42, mname: "ns.example.org.", rname: "hostmaster.example.org.", source: s}
	f := fileHandler(t)
	f.Next = g
	f.Fall.SetZonesFromArgs(nil)
	baseline := fileHandler(t)
	for _, tc := range []struct {
		name string
		typ  uint16
		want []string
	}{
		{"app.example.org.", dns.TypeA, []string{"app.example.org.\t42\tIN\tA\t192.0.2.20", "app.example.org.\t42\tIN\tA\t192.0.2.21"}},
		{"APP.EXAMPLE.ORG.", dns.TypeAAAA, []string{"APP.EXAMPLE.ORG.\t42\tIN\tAAAA\t2001:db8::20"}},
	} {
		t.Run(tc.name+dns.TypeToString[tc.typ], func(t *testing.T) {
			m := query(t, f, tc.name, tc.typ)
			var got []string
			for _, rr := range m.Answer {
				got = append(got, rr.String())
			}
			if m.Rcode != dns.RcodeSuccess || !m.Authoritative || m.AuthenticatedData || len(m.Ns) != 0 || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("unexpected response: %s", m)
			}
		})
	}
	for _, tc := range []struct {
		name string
		typ  uint16
	}{
		{"static.example.org.", dns.TypeA},
		{"static.example.org.", dns.TypeAAAA},
		{"alias.example.org.", dns.TypeA},
		{"broken-alias.example.org.", dns.TypeA},
		{"text.example.org.", dns.TypeA},
		{"delegated.example.org.", dns.TypeA},
		{"example.org.", dns.TypeSOA},
		{"example.org.", dns.TypeNS},
	} {
		t.Run("preserve/"+tc.name+dns.TypeToString[tc.typ], func(t *testing.T) {
			want := query(t, baseline, tc.name, tc.typ)
			got := query(t, f, tc.name, tc.typ)
			got.Id, want.Id = 0, 0
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("response changed\ngot: %s\nwant: %s", got, want)
			}
		})
	}
	m := query(t, f, "missing.example.org.", dns.TypeA)
	soa, ok := m.Ns[0].(*dns.SOA)
	if m.Rcode != dns.RcodeNameError || !ok || soa.Ns != g.mname || soa.Mbox != g.rname || soa.Serial != 1 {
		t.Fatalf("unexpected synthetic SOA: %s", m)
	}
}

func TestNegativeReplies(t *testing.T) {
	s, _ := fakeSource(t, ingressObject("app", []string{"app.example.org"}, []string{"192.0.2.20"}))
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	for _, authoritative := range []bool{false, true} {
		g := &gateway{source: s, ttl: 42, zones: plugin.Zones{"example.org.", "sub.example.org."}}
		if authoritative {
			g.mname, g.rname = "ns.example.net.", "hostmaster.example.net."
		}
		for _, tc := range []struct {
			name    string
			typ     uint16
			rcode   int
			answers int
			zone    string
		}{
			{"app.example.org.", dns.TypeA, dns.RcodeSuccess, 1, "example.org."},
			{"app.example.org.", dns.TypeAAAA, dns.RcodeSuccess, 0, "example.org."},
			{"app.example.org.", dns.TypeTXT, dns.RcodeSuccess, 0, "example.org."},
			{"app.example.org.", dns.TypeNS, dns.RcodeSuccess, 0, "example.org."},
			{"missing.example.org.", dns.TypeA, dns.RcodeNameError, 0, "example.org."},
			{"missing.example.org.", dns.TypeTXT, dns.RcodeNameError, 0, "example.org."},
			{"missing.sub.example.org.", dns.TypeA, dns.RcodeNameError, 0, "sub.example.org."},
		} {
			m := query(t, g, tc.name, tc.typ)
			if m.Authoritative != authoritative || m.Rcode != tc.rcode || len(m.Answer) != tc.answers {
				t.Fatalf("unexpected response (authoritative=%v): %s", authoritative, m)
			}
			if !authoritative || tc.answers != 0 {
				if len(m.Ns) != 0 {
					t.Fatalf("unexpected authority records: %s", m)
				}
				continue
			}
			if len(m.Ns) != 1 {
				t.Fatalf("missing negative SOA: %s", m)
			}
			soa, ok := m.Ns[0].(*dns.SOA)
			if !ok || soa.Hdr.Name != tc.zone || soa.Ns != g.mname || soa.Mbox != g.rname || soa.Hdr.Ttl != 42 || soa.Minttl != 42 || soa.Serial != 1 || soa.Refresh != 3600 || soa.Retry != 600 || soa.Expire != 86400 {
				t.Fatalf("unexpected negative SOA: %s", m)
			}
		}
	}
}

func TestCNAMEReplies(t *testing.T) {
	s, _ := fakeSource(t,
		ingressHostnameObject("ingress", []string{"ingress.example.org", "static.example.org", "alias.example.org"}, []string{"Z.LB.Example.NET", "a.lb.example.net.", "A.LB.EXAMPLE.NET"}),
		gatewayHostnameObject("gateway", []string{"gateway.example.org", "mixed.example.org"}, []string{"LB.Example.NET"}),
		ingressObject("mixed", []string{"mixed.example.org"}, []string{"2001:db8::1"}),
		ingressHostnameObject("invalid", []string{"invalid.example.org"}, []string{"", "*.example.net", "bad..example.net"}),
		gatewayHostnameObject("self", []string{"self.example.org"}, []string{"self.example.org"}),
	)
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	for _, authoritative := range []bool{false, true} {
		g := &gateway{source: s, ttl: 42, zones: plugin.Zones{"example.org."}}
		if authoritative {
			g.mname, g.rname = "ns.example.org.", "hostmaster.example.org."
		}
		f := fileHandler(t)
		f.Next = g
		f.Fall.SetZonesFromArgs(nil)
		for _, tc := range []struct {
			name   string
			target string
		}{
			{"INGRESS.EXAMPLE.ORG.", "a.lb.example.net."},
			{"gateway.example.org.", "lb.example.net."},
		} {
			for _, typ := range []uint16{dns.TypeA, dns.TypeAAAA, dns.TypeCNAME} {
				m := query(t, f, tc.name, typ)
				if m.Rcode != dns.RcodeSuccess || m.Authoritative != authoritative || len(m.Answer) != 1 || len(m.Ns) != 0 {
					t.Fatalf("unexpected CNAME reply: %s", m)
				}
				cname, ok := m.Answer[0].(*dns.CNAME)
				if !ok || cname.Target != tc.target || cname.Hdr.Name != tc.name || cname.Hdr.Ttl != 42 {
					t.Fatalf("unexpected CNAME: %s", m)
				}
			}
		}
		for _, typ := range []uint16{dns.TypeA, dns.TypeCNAME} {
			m := query(t, f, "mixed.example.org.", typ)
			if m.Rcode != dns.RcodeSuccess || len(m.Answer) != 0 {
				t.Fatalf("expected NODATA when literal IPs take precedence: %s", m)
			}
		}
		m := query(t, f, "mixed.example.org.", dns.TypeAAAA)
		if len(m.Answer) != 1 || m.Answer[0].Header().Rrtype != dns.TypeAAAA {
			t.Fatalf("expected literal IPv6 answer: %s", m)
		}
		m = query(t, f, "gateway.example.org.", dns.TypeTXT)
		if m.Rcode != dns.RcodeSuccess || len(m.Answer) != 0 || m.Authoritative != authoritative {
			t.Fatalf("expected NODATA for unsupported type at known hostname: %s", m)
		}
		for _, name := range []string{"invalid.example.org.", "self.example.org."} {
			m := query(t, f, name, dns.TypeA)
			if m.Rcode != dns.RcodeNameError || len(m.Answer) != 0 {
				t.Fatalf("unexpected reply for invalid CNAME target: %s", m)
			}
		}
		baseline := fileHandler(t)
		for _, name := range []string{"static.example.org.", "alias.example.org."} {
			got, want := query(t, f, name, dns.TypeA), query(t, baseline, name, dns.TypeA)
			got.Id, want.Id = 0, 0
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("CNAME status overrode file reply\ngot: %s\nwant: %s", got, want)
			}
		}
	}
}

func TestRequestPassThrough(t *testing.T) {
	s, _ := fakeSource(t, gatewayObject("gateway", []string{"app.example.org", "app.other.org", "app.notexample.org"}, []string{"192.0.2.20"}))
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		modify func(*dns.Msg, *dns.Msg)
	}{
		{"outside-zone", func(r *dns.Msg, _ *dns.Msg) { r.Question[0].Name = "app.other.org." }},
		{"zone-boundary", func(r *dns.Msg, _ *dns.Msg) { r.Question[0].Name = "app.notexample.org." }},
		{"other-class", func(r *dns.Msg, _ *dns.Msg) { r.Question[0].Qclass = dns.ClassCHAOS }},
		{"other-opcode", func(r *dns.Msg, _ *dns.Msg) { r.Opcode = dns.OpcodeNotify }},
		{"no-question", func(r *dns.Msg, _ *dns.Msg) { r.Question = nil }},
		{"multiple-questions", func(r *dns.Msg, _ *dns.Msg) { r.Question = append(r.Question, r.Question[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := new(dns.Msg)
			r.SetQuestion("app.example.org.", dns.TypeA)
			m := new(dns.Msg)
			m.SetReply(r)
			m.Rcode, m.Authoritative = dns.RcodeNameError, true
			tc.modify(r, m)
			g := &gateway{source: s, ttl: 60, zones: plugin.Zones{"example.org."}, Next: plugin.HandlerFunc(func(_ context.Context, w dns.ResponseWriter, _ *dns.Msg) (int, error) {
				return dns.RcodeSuccess, w.WriteMsg(m)
			})}
			w := dnstest.NewRecorder(&test.ResponseWriter{})
			if _, err := g.ServeDNS(context.Background(), w, r); err != nil {
				t.Fatal(err)
			}
			if w.Msg != m {
				t.Fatalf("response was replaced: %s", w.Msg)
			}
		})
	}
}

type failingWriter struct{ test.ResponseWriter }

func (*failingWriter) WriteMsg(*dns.Msg) error { return errors.New("write failed") }

func TestWriteError(t *testing.T) {
	s, _ := fakeSource(t, ingressObject("app", []string{"app.example.org"}, []string{"192.0.2.20"}))
	if err := s.start(testTimeout); err != nil {
		t.Fatal(err)
	}
	g := &gateway{source: s, ttl: 60, zones: plugin.Zones{"example.org."}}
	r := new(dns.Msg)
	r.SetQuestion("app.example.org.", dns.TypeA)
	if _, err := g.ServeDNS(context.Background(), &failingWriter{}, r); err == nil {
		t.Fatal("lost response write error")
	}
}
