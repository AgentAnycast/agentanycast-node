package privatehttp

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/agentanycast/agentanycast-node/internal/config"
	"github.com/libp2p/go-libp2p/core/peer"
)

// Grant is local owner policy. It is never a bearer credential or sent to a peer.
type Grant struct {
	Owner    string    `json:"owner"`
	Caller   string    `json:"caller"`
	Path     string    `json:"path"`
	Upstream string    `json:"upstream"`
	Expires  time.Time `json:"expires"`
	State    string    `json:"state"`
}

func validateExport(cfg config.HTTPExport) (*url.URL, error) {
	target, err := url.Parse(cfg.Upstream)
	if !validPath(cfg.Path) || err != nil || target.Scheme != "http" || target.User != nil || target.Fragment != "" ||
		target.RawQuery != "" || target.ForceQuery || target.Port() == "" ||
		!net.ParseIP(target.Hostname()).IsLoopback() || !validPath(target.EscapedPath()) {
		return nil, fmt.Errorf("route %q requires an explicit loopback HTTP upstream URL", cfg.Path)
	}
	if cfg.GrantDir == "" {
		if len(cfg.AllowedPeers) == 0 {
			return nil, errors.New("set grant_dir or provide at least one allowed peer")
		}
	} else if len(cfg.AllowedPeers) > 0 || !filepath.IsAbs(cfg.GrantDir) {
		return nil, errors.New("grant_dir must be absolute and cannot be combined with allowed_peers")
	}
	return target, nil
}

// Exclude the upstream from the file name so a replacement can revoke an
// earlier grant. Check the exact upstream inside the record on every read.
func grantPath(cfg config.HTTPExport, owner, caller peer.ID) (string, error) {
	if cfg.GrantDir == "" || owner == "" || caller == "" || owner == caller {
		return "", errors.New("require a managed route and two distinct peer IDs")
	}
	if _, err := validateExport(cfg); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(owner.String() + "\x00" + caller.String() + "\x00" + cfg.Path))
	return filepath.Join(cfg.GrantDir, fmt.Sprintf("%x.json", sum)), nil
}

func privateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("grant_dir must be a private directory (0700)")
	}
	return nil
}

func ReadGrant(cfg config.HTTPExport, owner, caller peer.ID) (Grant, error) {
	path, err := grantPath(cfg, owner, caller)
	if err != nil {
		return Grant{}, err
	}
	result := Grant{Owner: owner.String(), Caller: caller.String(), Path: cfg.Path, Upstream: cfg.Upstream, State: "absent"}
	if err = privateDir(cfg.GrantDir); errors.Is(err, os.ErrNotExist) {
		return result, nil
	} else if err != nil {
		return Grant{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return Grant{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 16384 {
		return Grant{}, errors.New("invalid grant file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Grant{}, err
	}
	var stored Grant
	if json.Unmarshal(raw, &stored) != nil || stored.Owner != result.Owner || stored.Caller != result.Caller || stored.Path != result.Path || stored.Expires.IsZero() {
		return Grant{}, errors.New("malformed or mismatched grant")
	}
	result.Expires = stored.Expires
	switch {
	case stored.Upstream != cfg.Upstream:
		result.State = "upstream_changed"
	case !time.Now().Before(stored.Expires):
		result.State = "expired"
	default:
		result.State = "active"
	}
	return result, nil
}

// UpdateGrant atomically replaces one peer's grant. A zero TTL revokes it.
func UpdateGrant(cfg config.HTTPExport, owner, caller peer.ID, ttl time.Duration) (Grant, error) {
	path, err := grantPath(cfg, owner, caller)
	if err != nil {
		return Grant{}, err
	}
	if ttl < 0 {
		return Grant{}, errors.New("negative grant lifetime")
	}
	if ttl == 0 {
		if err = privateDir(cfg.GrantDir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Grant{}, err
		}
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Grant{}, err
		}
		return ReadGrant(cfg, owner, caller)
	}
	if err = os.MkdirAll(cfg.GrantDir, 0700); err != nil {
		return Grant{}, err
	}
	if err = privateDir(cfg.GrantDir); err != nil {
		return Grant{}, err
	}
	grant := Grant{Owner: owner.String(), Caller: caller.String(), Path: cfg.Path, Upstream: cfg.Upstream, Expires: time.Now().UTC().Add(ttl)}
	raw, err := json.Marshal(grant)
	if err != nil || len(raw) > 16384 {
		return Grant{}, errors.New("cannot encode grant within size limit")
	}
	f, err := os.CreateTemp(cfg.GrantDir, ".grant-*")
	if err != nil {
		return Grant{}, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return Grant{}, err
	}
	if closeErr != nil {
		return Grant{}, closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return Grant{}, err
	}
	return ReadGrant(cfg, owner, caller)
}
