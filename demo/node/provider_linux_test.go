// SPDX-License-Identifier: Apache-2.0
package node

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	pb "github.com/MikeZappa87/sandbox-networking/api"
)

func TestDecode(t *testing.T) {
	const raw = `{"io.kubernetes.cri.container-type":"sandbox","io.kubernetes.cri.sandbox-id":"id","io.kubernetes.cri.sandbox-namespace":"ns","io.kubernetes.cri.sandbox-name":"agent","io.kubernetes.cri.sandbox-uid":"pod-1","networking.sandbox.io/profile":"lab"}`
	for _, tt := range []struct{ from, to string }{
		{"", ""}, {"pod-1", ""}, {`"sandbox"`, `"container"`}, {`"id"`, `"wrong"`}, {"lab", "../other"}, {"sandbox-namespace", "missing"},
	} {
		q := &pb.NodeRequest{SandboxId: "id", NetnsPath: "/run/netns/pin"}
		err := decode(strings.NewReader(strings.Replace(raw, tt.from, tt.to, 1)), q)
		if (err == nil) != (tt.from == "") {
			t.Fatalf("change %s to %s: %v", tt.from, tt.to, err)
		}
	}
}

func TestResolve(t *testing.T) {
	const pod = `{"metadata":{"name":"agent","namespace":"ns","uid":"pod-1","annotations":{"networking.sandbox.io/profile":"lab"}},"spec":{"podNetwork":"Isolated","runtimeClassName":"sandboxnet"}}`
	const profile = `{"metadata":{"name":"lab","namespace":"ns"},"spec":{"attachments":[{"name":"build"},{"name":"data","provider":"second"}]}}`
	for _, tt := range []struct{ from, to string }{
		{"", ""}, {"Isolated", "Default"}, {"pod-1", "stale"}, {"runtimeClassName", "missing"}, {`"data"`, `"build"`}, {"second", "unregistered"},
	} {
		p := provider{config: config{Profiles: []string{"ns/lab"}, RuntimeClasses: []string{"sandboxnet"}, Providers: map[string]string{"first": "/one", "second": "/two"}, DefaultProvider: "first"}, lookup: func(_ context.Context, path string, dst any) error {
			var value string
			switch path {
			case "/api/v1/namespaces/ns/pods/agent":
				value = pod
			case "/apis/networking.sandbox.io/v1alpha1/namespaces/ns/networkprofiles/lab":
				value = profile
			default:
				t.Fatalf("unexpected request %q", path)
			}
			return json.Unmarshal([]byte(strings.Replace(value, tt.from, tt.to, 1)), dst)
		}}
		names, err := p.resolve(t.Context(), &pb.NodeRequest{Namespace: "ns", Pod: "agent", Uid: "pod-1", Profile: "lab"})
		if (err == nil) != (tt.from == "") || err == nil && (len(names) != 2 || names[0].Socket != "/one" || names[1].Socket != "/two" || names[0].Networks[0] != "build" || names[1].Networks[0] != "data") {
			t.Fatalf("change %s: %v %v", tt.from, names, err)
		}
	}
}

func TestRouterConfig(t *testing.T) {
	p := provider{config: config{Profiles: []string{"namespace/profile"}, RuntimeClasses: []string{"test"}, Socket: "/run/router.sock", StateDir: "/run/state", RollbackTimeout: "1s", Providers: map[string]string{"test": "/run/test.sock"}}}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{p.Socket, "relative", "/run/../test"} {
		p.Providers["test"] = bad
		if p.validate() == nil {
			t.Fatal("accepted endpoint", bad)
		}
	}
}

func TestLeaseIdentity(t *testing.T) {
	p := provider{config: config{StateDir: t.TempDir()}}
	q := &pb.NodeRequest{SandboxId: "test", NetnsPath: "/run/netns/test"}
	r := lease{UID: "first", Path: q.NetnsPath, Groups: []group{{Socket: "/one", Networks: []string{"test"}}}}
	if err := p.claim(q, &r); err != nil {
		t.Fatal(err)
	}
	r.UID = "other"
	if p.claim(q, &r) == nil {
		t.Fatal("reused lease")
	}
	if err := p.release(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if err := p.release(t.Context(), q); err != nil {
		t.Fatal(err)
	}
}

func TestReferencedNetwork(t *testing.T) {
	p := provider{config: config{Profiles: []string{"ns/lab"}, RuntimeClasses: []string{"lab"}, Providers: map[string]string{"fabric": "/fabric"}, NetworkRefs: []string{"ns/storage"}}}
	q := &pb.NodeRequest{Namespace: "ns", Pod: "agent", Uid: "uid", Profile: "lab"}
	for _, tc := range []struct{ from, to string }{
		{"", ""}, {"secondary", "primary"}, {"net1", "eth0"}, {"storage", "../bad"}, {"fabric", "unknown"}, {"secondary", "bad"},
	} {
		p.lookup = func(_ context.Context, path string, dst any) error {
			var raw string
			switch path {
			case "/api/v1/namespaces/ns/pods/agent":
				raw = `{"metadata":{"name":"agent","namespace":"ns","uid":"uid","annotations":{"networking.sandbox.io/profile":"lab"}},"spec":{"podNetwork":"Isolated","runtimeClassName":"lab"}}`
			case "/apis/networking.sandbox.io/v1alpha1/namespaces/ns/networkprofiles/lab":
				raw = `{"metadata":{"name":"lab","namespace":"ns"},"spec":{"attachments":[{"name":"uplink","networkRef":"wan","interfaceName":"eth0","role":"primary"},{"name":"data","networkRef":"storage","interfaceName":"net1","role":"secondary"}]}}`
			case "/apis/networking.sandbox.io/v1alpha1/namespaces/ns/networks/wan", "/apis/networking.sandbox.io/v1alpha1/namespaces/ns/networks/storage":
				raw = `{"metadata":{"namespace":"ns","name":"` + path[strings.LastIndex(path, "/")+1:] + `"},"spec":{"provider":"fabric","config":{"vlanID":100}}}`
			default:
				t.Fatal(path)
			}
			return json.Unmarshal([]byte(strings.Replace(raw, tc.from, tc.to, 1)), dst)
		}
		groups, err := p.resolve(t.Context(), q)
		if tc.from != "" {
			if err == nil {
				t.Fatal(tc)
			}
			continue
		}
		if err != nil || len(groups) != 1 || len(groups[0].Attachments) != 2 {
			t.Fatal(groups, err)
		}
		a := groups[0].Attachments[1]
		if a.NetworkRef != "storage" || a.InterfaceName != "net1" || a.Role != "secondary" || string(a.ConfigJson) != `{"vlanID":100}` {
			t.Fatal(a)
		}
		sub := &pb.NodeRequest{Namespace: "ns", Attachments: []*pb.ResolvedAttachment{a}}
		if _, err = p.endpoints(sub); err == nil {
			t.Fatal("static backend accepted VLAN")
		}
		a.ConfigJson = []byte(`{"address":"192.0.2.2/30","gateway":"192.0.2.1/30"}`)
		if _, err = p.endpoints(sub); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOrphanRecovery(t *testing.T) {
	dir := t.TempDir()
	pins := t.TempDir()
	p := provider{config: config{StateDir: dir, Pins: map[string]string{"/host": pins}}, rollback: time.Second}
	r := lease{Path: "/host/live", BootID: "current", Groups: []group{{Socket: dir + "/offline"}}}
	ctx := t.Context()
	if err := os.WriteFile(pins+"/live", nil, 0600); err != nil {
		t.Fatal(err)
	}
	save := func() {
		t.Helper()
		if err := p.save("id", r); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(want bool) {
		t.Helper()
		_, err := os.Stat(p.leasePath("id"))
		if (err == nil) != want {
			t.Fatalf("want lease %v: %v", want, err)
		}
	}
	save()
	if err := p.sweep(ctx, "current"); err != nil {
		t.Fatal(err)
	}
	exists(true)
	if err := p.sweep(ctx, "new-boot"); err != nil {
		t.Fatal(err)
	}
	exists(false)
	r.Attempted = 1
	save()
	if err := os.Remove(pins + "/live"); err != nil {
		t.Fatal(err)
	}
	if err := p.sweep(ctx, "current"); err == nil {
		t.Fatal("offline provider did not block cleanup")
	}
	exists(true)
}

func TestPrimaryAddress(t *testing.T) {
	a := &pb.ResolvedAttachment{Role: "primary", ConfigJson: []byte(`{"address":"192.0.2.2/30"}`)}
	groups := []group{{Attachments: []*pb.ResolvedAttachment{{Role: "secondary", ConfigJson: []byte(`{"address":"198.51.100.2/30"}`)}, a}}}
	ip, err := primaryAddress(groups)
	if err != nil || ip != "192.0.2.2" {
		t.Fatalf("primary address %q: %v", ip, err)
	}
	a.ConfigJson = []byte(`{"address":"invalid"}`)
	if _, err := primaryAddress(groups); err == nil {
		t.Fatal("accepted malformed primary address")
	}
	a.Role = "secondary"
	if ip, err := primaryAddress(groups); ip != "" || err != nil {
		t.Fatalf("reported secondary address %q: %v", ip, err)
	}
}
