package podman

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"strings"
)

// Podman's default subnet pool (10.89.0.0/16) is refused when it overlaps a
// host route, as on networks that hand out 10.0.0.0/8. In that case camp
// picks a /24 from its own fallback pool that overlaps neither host routes
// nor existing Podman networks.
var fallbackPool = netip.MustParsePrefix("172.30.0.0/16")

// hostRoutes reads IPv4 routes from /proc/net/route (default route skipped).
func hostRoutes() ([]netip.Prefix, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []netip.Prefix
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 8 {
			continue
		}
		dst, err1 := hex.DecodeString(fl[1])
		mask, err2 := hex.DecodeString(fl[7])
		if err1 != nil || err2 != nil || len(dst) != 4 || len(mask) != 4 {
			continue
		}
		bits := 0
		for m := binary.LittleEndian.Uint32(mask); m != 0; m >>= 1 {
			bits += int(m & 1)
		}
		if bits == 0 {
			continue
		}
		addr := netip.AddrFrom4([4]byte{dst[0], dst[1], dst[2], dst[3]})
		out = append(out, netip.PrefixFrom(addr, bits).Masked())
	}
	return out, sc.Err()
}

func podmanSubnets(ctx context.Context) ([]netip.Prefix, error) {
	out, err := Run(ctx, "network", "ls", "--format", "{{range .Subnets}}{{.Subnet}} {{end}}")
	if err != nil {
		return nil, err
	}
	var ps []netip.Prefix
	for _, f := range strings.Fields(out) {
		if p, err := netip.ParsePrefix(f); err == nil {
			ps = append(ps, p)
		}
	}
	return ps, nil
}

// pickSubnet returns the first /24 in the pool that overlaps nothing in used.
func pickSubnet(pool netip.Prefix, used []netip.Prefix) (netip.Prefix, error) {
	base := pool.Addr().As4()
	for i := 0; i < 1<<(24-pool.Bits()); i++ {
		c := netip.PrefixFrom(netip.AddrFrom4([4]byte{base[0], base[1] + byte(i>>8), base[2] + byte(i), 0}), 24)
		free := true
		for _, u := range used {
			if u.Overlaps(c) {
				free = false
				break
			}
		}
		if free {
			return c, nil
		}
	}
	return netip.Prefix{}, fmt.Errorf("no free /24 in %s", pool)
}

func fallbackSubnet(ctx context.Context) (string, error) {
	routes, err := hostRoutes()
	if err != nil {
		return "", err
	}
	nets, err := podmanSubnets(ctx)
	if err != nil {
		return "", err
	}
	p, err := pickSubnet(fallbackPool, append(routes, nets...))
	if err != nil {
		return "", err
	}
	return p.String(), nil
}
