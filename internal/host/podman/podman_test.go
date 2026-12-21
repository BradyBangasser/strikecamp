package podman

import (
	"net/netip"
	"testing"
)

func TestPickSubnetAvoidsUsed(t *testing.T) {
	pool := netip.MustParsePrefix("172.30.0.0/16")
	used := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.30.0.0/23")}
	got, err := pickSubnet(pool, used)
	if err != nil || got.String() != "172.30.2.0/24" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := pickSubnet(pool, []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")}); err == nil {
		t.Fatal("expected exhaustion")
	}
}

func TestOwnedByRequiresLabels(t *testing.T) {
	t.Setenv("STRIKECAMP_TEST_ID", "")
	if OwnedBy(map[string]string{}, "a") || OwnedBy(map[string]string{LabelManaged: "1", LabelProject: "b"}, "a") {
		t.Fatal("accepted foreign resource")
	}
	if !OwnedBy(Labels("a", RoleWork), "a") {
		t.Fatal("rejected own resource")
	}
}
