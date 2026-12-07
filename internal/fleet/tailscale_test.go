package fleet

import (
	"strings"
	"testing"
)

const tailscaleFixture = `{
  "Self": {
    "HostName": "Ryzen9",
    "DNSName": "ryzen9.tail.ts.net.",
    "TailscaleIPs": ["100.105.249.52", "fd7a:115c:a1e0::8d3b:f935"]
  },
  "Peer": {
    "a": {"HostName": "hermes", "DNSName": "hermes.tail.ts.net.", "Online": true, "TailscaleIPs": ["fd7a:115c:a1e0::1", "100.117.227.41"]},
    "b": {"HostName": "asleep", "DNSName": "asleep.tail.ts.net.", "Online": false, "TailscaleIPs": ["100.0.0.2"]},
    "c": {"HostName": "", "DNSName": "nameless.tail.ts.net.", "Online": true, "TailscaleIPs": ["100.0.0.3"]},
    "d": {"HostName": "noip", "Online": true, "TailscaleIPs": []}
  }
}`

func TestParseTailnetStatus(t *testing.T) {
	tn, err := ParseTailnetStatus([]byte(tailscaleFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(tn.Self) != 2 {
		t.Fatalf("self addresses: %v", tn.Self)
	}
	byName := map[string]Candidate{}
	for _, p := range tn.Peers {
		byName[p.Name] = p
	}
	if _, ok := byName["asleep"]; ok {
		t.Fatal("an offline peer must not be a candidate")
	}
	if _, ok := byName["noip"]; ok {
		t.Fatal("a peer without an address must not be a candidate")
	}
	h, ok := byName["hermes"]
	if !ok {
		t.Fatalf("online peer missing: %+v", tn.Peers)
	}
	if h.Host != "100.117.227.41" {
		t.Fatalf("IPv4 must be preferred, got %s", h.Host)
	}
	if h.Port != DefaultPort {
		t.Fatalf("port: %d", h.Port)
	}
	if _, ok := byName["nameless"]; !ok {
		t.Fatalf("a peer with only a DNS name must keep a name: %+v", tn.Peers)
	}
}

func TestMergeCandidatesDedupesByNameAndHost(t *testing.T) {
	discovered := []Candidate{
		{Name: "hermes", Host: "100.117.227.41", Port: 47811, Source: SourceTailscale},
		{Name: "mignolo", Host: "100.86.255.15", Port: 47811, Source: SourceTailscale},
	}
	manual := []Candidate{
		{Name: "HERMES", Host: "hermes.lan", Port: 5000, Token: "tok", Source: SourceManual},
		{Name: "lab", Host: "100.86.255.15", Port: 47811, Token: "labtok", Source: SourceManual},
	}
	got := MergeCandidates(discovered, manual)
	if len(got) != 2 {
		t.Fatalf("want 2 peers after merge, got %+v", got)
	}
	byName := map[string]Candidate{}
	for _, c := range got {
		byName[strings.ToLower(c.Name)] = c
	}
	if p := byName["hermes"]; p.Token != "tok" || p.Source != SourceDiscovered || p.Name != "HERMES" {
		t.Fatalf("name match must merge the token and the manual name: %+v", p)
	}
	if p := byName["lab"]; p.Token != "labtok" || p.Source != SourceDiscovered {
		t.Fatalf("address match must merge the token and the manual name: %+v", p)
	}
}

func TestMergeSameHostDifferentPortStaysDistinct(t *testing.T) {
	discovered := []Candidate{{Name: "box", Host: "100.1.1.1", Port: 47811, Source: SourceTailscale}}
	manual := []Candidate{{Name: "other", Host: "100.1.1.1", Port: 5001, Token: "t", Source: SourceManual}}
	got := MergeCandidates(discovered, manual)
	if len(got) != 2 {
		t.Fatalf("two instances on one host are not one peer: %+v", got)
	}
}

func TestExcludeSelf(t *testing.T) {
	cs := []Candidate{
		{Name: "Ryzen9", Host: "100.1.1.1"},
		{Name: "hermes", Host: "100.2.2.2"},
	}
	got := ExcludeSelf(cs, []string{"100.1.1.1"}, "ryzen9")
	if len(got) != 1 || got[0].Name != "hermes" {
		t.Fatalf("self must be removed: %+v", got)
	}
}

func TestSplitAddress(t *testing.T) {
	cases := []struct {
		in   string
		def  int
		host string
		port int
	}{
		{"host", 1, "host", 1},
		{"host:2", 1, "host", 2},
		{"100.0.0.1", 3, "100.0.0.1", 3},
		{"[fd7a::1]", 4, "fd7a::1", 4},
		{"[fd7a::1]:5", 4, "fd7a::1", 5},
	}
	for _, c := range cases {
		h, p, err := SplitAddress(c.in, c.def)
		if err != nil || h != c.host || p != c.port {
			t.Errorf("SplitAddress(%q) = %q,%d,%v; want %q,%d", c.in, h, p, err, c.host, c.port)
		}
	}
	if _, _, err := SplitAddress("http://x", 1); err == nil {
		t.Fatal("a URL must be refused")
	}
}
