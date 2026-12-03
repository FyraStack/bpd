package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/hashicorp/go-set/v3"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/osrg/gobgp/v4/pkg/server"
)

type routeSyncer struct {
	bgp    *server.BgpServer
	log    *slog.Logger
	client *http.Client
	url    string
	token  string

	installed *set.Set[entry]
}

type entry struct {
	Prefix netip.Prefix
	Via    netip.Addr
}

func newRouteSyncer(s *server.BgpServer, log *slog.Logger, url, token string) *routeSyncer {
	return &routeSyncer{
		bgp:       s,
		log:       log,
		client:    &http.Client{Timeout: 30 * time.Second},
		url:       url,
		token:     token,
		installed: set.New[entry](0),
	}
}

func (r *routeSyncer) initialSync(ctx context.Context) {
	for {
		err := r.sync(ctx)
		if err == nil {
			return
		}
		r.log.Error("initial route sync failed", slog.String("Error", err.Error()))
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (r *routeSyncer) run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := r.sync(ctx); err != nil {
			r.log.Error("route sync failed", slog.String("Error", err.Error()))
		}
	}
}

func (r *routeSyncer) sync(ctx context.Context) error {
	routes, err := r.fetch(ctx)
	if err != nil {
		return err
	}
	want := set.New[entry](len(routes))
	for prefix, rt := range routes {
		want.Insert(entry{prefix, rt.Via})
	}

	toAdd := want.Difference(r.installed)
	toDel := r.installed.Difference(want)
	// make sure we aren't deleting any routes that are being changed/replaced based on the current state
	toDel.RemoveFunc(func(e entry) bool {
		_, ok := routes[e.Prefix]
		return ok
	})

	adds, err := newPaths(toAdd)
	if err != nil {
		return err
	}
	dels, err := newPaths(toDel)
	if err != nil {
		return err
	}

	if len(adds) > 0 {
		if _, err := r.bgp.AddPath(apiutil.AddPathRequest{Paths: adds}); err != nil {
			return fmt.Errorf("announce routes: %w", err)
		}
	}
	if len(dels) > 0 {
		if err := r.bgp.DeletePath(apiutil.DeletePathRequest{Paths: dels}); err != nil {
			return fmt.Errorf("withdraw routes: %w", err)
		}
	}
	r.installed = want

	r.log.Info("route sync complete",
		slog.Int("total", r.installed.Size()),
		slog.Int("announced", len(adds)),
		slog.Int("withdrawn", len(dels)))
	return nil
}

type route struct {
	Via netip.Addr `json:"via"`
}

func (r *routeSyncer) fetch(ctx context.Context) (map[netip.Prefix]route, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch routes: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch routes: unexpected status %s", resp.Status)
	}

	var routes map[netip.Prefix]route
	if err := json.NewDecoder(resp.Body).Decode(&routes); err != nil {
		return nil, fmt.Errorf("decode routes: %w", err)
	}
	return routes, nil
}

func newPath(prefix netip.Prefix, nh netip.Addr) (*apiutil.Path, error) {
	nlri, err := bgp.NewIPAddrPrefix(prefix)
	if err != nil {
		return nil, err
	}
	mpReach, err := bgp.NewPathAttributeMpReachNLRI(bgp.RF_IPv6_UC, []bgp.PathNLRI{{NLRI: nlri}}, nh)
	if err != nil {
		return nil, err
	}
	return &apiutil.Path{
		Family: bgp.RF_IPv6_UC,
		Nlri:   nlri,
		Attrs: []bgp.PathAttributeInterface{
			bgp.NewPathAttributeOrigin(bgp.BGP_ORIGIN_ATTR_TYPE_IGP),
			mpReach,
		},
	}, nil
}

func newPaths(entries set.Collection[entry]) ([]*apiutil.Path, error) {
	paths := make([]*apiutil.Path, 0, entries.Size())
	for e := range entries.Items() {
		p, err := newPath(e.Prefix, e.Via)
		if err != nil {
			return nil, fmt.Errorf("build path %s: %w", e.Prefix, err)
		}
		paths = append(paths, p)
	}
	return paths, nil
}
