package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/agentanycast/agentanycast-node/internal/config"
	"github.com/agentanycast/agentanycast-node/internal/privatehttp"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

func pair(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: agentanycastd pair identity|allow|status|revoke -config FILE [-path PATH -peer ID [-ttl 1h]]")
	}
	flags := flag.NewFlagSet("pair "+args[0], flag.ContinueOnError)
	file := flags.String("config", "", "daemon configuration with an existing key")
	path := flags.String("path", "", "exact export path")
	remote := flags.String("peer", "", "verified caller peer ID")
	ttl := flags.Duration("ttl", 0, "required positive duration for allow")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *file == "" || flags.NArg() != 0 {
		return errors.New("provide -config FILE and named options only")
	}
	if _, err := os.Stat(*file); err != nil {
		return err
	}
	cfg, err := config.LoadConfigFile(*file)
	if err != nil {
		return err
	}
	cfg.ApplyEnv()
	data, err := os.ReadFile(cfg.KeyPath)
	if err != nil {
		return fmt.Errorf("read existing daemon identity: %w", err)
	}
	key, err := crypto.UnmarshalEd25519PrivateKey(data)
	if err != nil {
		return err
	}
	owner, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	if args[0] == "identity" {
		if flags.NFlag() != 1 {
			return errors.New("identity accepts -config only")
		}
		return out.Encode(map[string]string{"peer": owner.String()})
	}
	caller, err := peer.Decode(*remote)
	if err != nil {
		return fmt.Errorf("invalid caller: %w", err)
	}
	var route *config.HTTPExport
	for i := range cfg.PrivateHTTP.Exports {
		candidate := &cfg.PrivateHTTP.Exports[i]
		if candidate.Path == *path {
			if route != nil {
				return errors.New("duplicate export path")
			}
			route = candidate
		}
	}
	if route == nil || route.GrantDir == "" {
		return errors.New("select an exact export path configured with grant_dir")
	}
	var result privatehttp.Grant
	if args[0] != "allow" && *ttl != 0 {
		return errors.New("-ttl is only for allow")
	}
	switch args[0] {
	case "allow":
		if *ttl <= 0 {
			return errors.New("allow requires a positive -ttl")
		}
		result, err = privatehttp.UpdateGrant(*route, owner, caller, *ttl)
	case "revoke":
		result, err = privatehttp.UpdateGrant(*route, owner, caller, 0)
	case "status":
		result, err = privatehttp.ReadGrant(*route, owner, caller)
	default:
		return errors.New("expected identity, allow, revoke or status")
	}
	if err != nil {
		return err
	}
	return out.Encode(result)
}
