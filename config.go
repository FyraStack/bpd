package main

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

type config struct {
	ASN                 uint32        `env:"ASN,required"`
	RouterID            netip.Addr    `env:"ROUTER_ID,required"`
	BGPPort             int32         `env:"BGP_PORT" envDefault:"179"`
	Neighbors           []neighbor    `env:"NEIGHBORS,required" envSeparator:","`
	LocalAddress        netip.Addr    `env:"LOCAL_ADDRESS"`
	GracefulRestartTime time.Duration `env:"GRACEFUL_RESTART_TIME" envDefault:"2m"`

	RoutesURL       string        `env:"ROUTES_URL,required"`
	RoutesToken     string        `env:"ROUTES_TOKEN,unset"`
	RoutesTokenFile string        `env:"ROUTES_TOKEN_FILE,file"`
	RoutesInterval  time.Duration `env:"ROUTES_INTERVAL" envDefault:"1m"`
}

// neighbor is a BGP peer, written as "address@asn",
// e.g. "2001:db8::2@65002" or "172.17.0.2@65002".
type neighbor struct {
	Address netip.Addr
	ASN     uint32
}

func (n *neighbor) UnmarshalText(text []byte) error {
	addr, asn, ok := strings.Cut(strings.TrimSpace(string(text)), "@")
	if !ok {
		return fmt.Errorf("neighbor %q: expected address@asn", text)
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return err
	}
	v, err := strconv.ParseUint(asn, 10, 32)
	if err != nil {
		return err
	}
	n.Address, n.ASN = a, uint32(v)
	return nil
}
