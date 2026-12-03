package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	"github.com/osrg/gobgp/v4/pkg/server"

	_ "github.com/joho/godotenv/autoload"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", slog.String("Error", err.Error()))
		os.Exit(1)
	}
}

func run() error {
	log := slog.Default()
	lvl := &slog.LevelVar{}
	lvl.Set(slog.LevelInfo)

	cfg, err := env.ParseAsWithOptions[config](env.Options{Prefix: "BPD_"})
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	token := cmp.Or(cfg.RoutesToken, strings.TrimSpace(cfg.RoutesTokenFile))
	if token == "" {
		return errors.New("BPD_ROUTES_TOKEN or BPD_ROUTES_TOKEN_FILE must be set")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	s := server.NewBgpServer(server.LoggerOption(log, lvl))
	go s.Serve()
	defer func() {
		if err := s.StopBgp(context.Background(), &api.StopBgpRequest{AllowGracefulRestart: true}); err != nil {
			log.Error("failed to stop BGP", slog.String("Error", err.Error()))
		}
	}()

	if err := s.StartBgp(ctx, &api.StartBgpRequest{
		Global: &api.Global{
			Asn:        cfg.ASN,
			RouterId:   cfg.RouterID.String(),
			ListenPort: cfg.BGPPort,
		},
	}); err != nil {
		return fmt.Errorf("start BGP: %w", err)
	}

	if err := s.WatchEvent(ctx, server.WatchEventMessageCallbacks{
		OnPeerUpdate: func(peer *apiutil.WatchEventMessage_PeerEvent, _ time.Time) {
			if peer.Type == apiutil.PEER_EVENT_STATE {
				log.Info("peer state changed", slog.Any("Peer", peer.Peer))
			}
		}}, server.WatchPeer()); err != nil {
		return fmt.Errorf("watch events: %w", err)
	}

	syncer := newRouteSyncer(s, log, cfg.RoutesURL, token)
	syncer.initialSync(ctx)
	if ctx.Err() != nil {
		return nil
	}

	var transport *api.Transport
	if cfg.LocalAddress.IsValid() {
		transport = &api.Transport{LocalAddress: cfg.LocalAddress.String()}
	}

	for _, n := range cfg.Neighbors {
		if err := s.AddPeer(ctx, &api.AddPeerRequest{
			Peer: &api.Peer{
				Transport: transport,
				Conf: &api.PeerConf{
					NeighborAddress: n.Address.String(),
					PeerAsn:         n.ASN,
				},
				ApplyPolicy: &api.ApplyPolicy{
					ImportPolicy: &api.PolicyAssignment{
						DefaultAction: api.RouteAction_ROUTE_ACTION_REJECT,
					},
				},
				GracefulRestart: &api.GracefulRestart{
					Enabled:         true,
					RestartTime:     uint32(cfg.GracefulRestartTime.Seconds()),
					LocalRestarting: true,
				},
				AfiSafis: []*api.AfiSafi{{
					Config: &api.AfiSafiConfig{
						Family:  &api.Family{Afi: api.Family_AFI_IP6, Safi: api.Family_SAFI_UNICAST},
						Enabled: true,
					},
					MpGracefulRestart: &api.MpGracefulRestart{
						Config: &api.MpGracefulRestartConfig{Enabled: true},
					},
				}},
			},
		}); err != nil {
			return fmt.Errorf("add peer %s: %w", n.Address, err)
		}
		log.Info("added peer",
			slog.String("neighbor", n.Address.String()),
			slog.Uint64("asn", uint64(n.ASN)))
	}

	syncer.run(ctx, cfg.RoutesInterval)
	return nil
}
